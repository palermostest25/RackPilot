// SPDX-License-Identifier: Apache-2.0

// Package secrets stores credentials encrypted at rest with AES-256-GCM using
// a master key that lives in a separate mode-0600 file (or a systemd
// credential). The database alone is not enough to decrypt secrets. An
// attacker with root on the controller can read both; that limit is
// documented in docs/SECURITY.md.
package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/store"
)

const KeyFile = "master.key"

// ErrWrongKey is returned when ciphertext fails authentication.
var ErrWrongKey = errors.New("secret could not be decrypted: wrong master key or tampered data")

// Vault encrypts and decrypts secrets.
type Vault struct {
	st   *store.Store
	aead cipher.AEAD
	// KeyID is a short fingerprint of the master key (not secret).
	KeyID string
}

// LoadOrCreateKey reads the master key. Lookup order: $CREDENTIALS_DIRECTORY/
// rackpilot-master-key (systemd LoadCredential), then <dataDir>/master.key.
// A key is only created when create is true (fresh init), never implicitly
// when an existing database is opened, so a lost key is detected.
func LoadOrCreateKey(dataDir string, create bool) ([]byte, error) {
	if cd := os.Getenv("CREDENTIALS_DIRECTORY"); cd != "" {
		if key, err := readKey(filepath.Join(cd, "rackpilot-master-key")); !errors.Is(err, os.ErrNotExist) {
			return key, err
		}
	}
	p := filepath.Join(dataDir, KeyFile)
	if key, err := readKey(p); !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	if !create {
		return nil, fmt.Errorf("master key %s is missing: secrets cannot be decrypted. Restore it from your key backup (see docs/SECURITY.md#lost-key)", p)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := store.CreateFileAtomic(p, []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func readKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 128 {
		return nil, fmt.Errorf("%s must be a private regular key file (0600)", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer clear(b)
	return decodeKey(b)
}

func decodeKey(b []byte) ([]byte, error) {
	s := strings.TrimSpace(string(b))
	k, err := hex.DecodeString(s)
	if err != nil || len(k) != 32 {
		return nil, errors.New("master key must be 64 hex characters (32 bytes)")
	}
	return k, nil
}

// New creates a vault.
func New(st *store.Store, key []byte) (*Vault, error) {
	if len(key) != 32 {
		return nil, errors.New("key must be 32 bytes")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte("rackpilot-key-id:"), key...))
	return &Vault{st: st, aead: aead, KeyID: hex.EncodeToString(sum[:4])}, nil
}

// Seal encrypts plaintext with the given additional data.
func (v *Vault) Seal(plain []byte, ad string) (nonce, ct []byte) {
	nonce = make([]byte, v.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return nonce, v.aead.Seal(nil, nonce, plain, []byte(ad))
}

// Open decrypts.
func (v *Vault) Open(nonce, ct []byte, ad string) ([]byte, error) {
	if len(nonce) != v.aead.NonceSize() {
		return nil, ErrWrongKey
	}
	p, err := v.aead.Open(nil, nonce, ct, []byte(ad))
	if err != nil {
		return nil, ErrWrongKey
	}
	return p, nil
}

// Put stores (or rotates) a secret under id.
func (v *Vault) Put(ctx context.Context, id, label string, plain string) error {
	if id == "" {
		return errors.New("secret id required")
	}
	nonce, ct := v.Seal([]byte(plain), "secret:"+id)
	now := time.Now().UnixMilli()
	return v.st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO secrets(id,nonce,ciphertext,label,created_at,rotated_at) VALUES(?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET nonce=excluded.nonce, ciphertext=excluded.ciphertext, label=excluded.label, rotated_at=excluded.rotated_at`,
			id, nonce, ct, label, now, now)
		return err
	})
}

// Get returns a decrypted secret.
func (v *Vault) Get(ctx context.Context, id string) (string, error) {
	var nonce, ct []byte
	err := v.st.DB.QueryRowContext(ctx, `SELECT nonce,ciphertext FROM secrets WHERE id=?`, id).Scan(&nonce, &ct)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	p, err := v.Open(nonce, ct, "secret:"+id)
	if err != nil {
		return "", err
	}
	return string(p), nil
}

// Has reports whether a secret exists (without decrypting it).
func (v *Vault) Has(ctx context.Context, id string) bool {
	var n int
	_ = v.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM secrets WHERE id=?`, id).Scan(&n)
	return n > 0
}

// Delete removes a secret.
func (v *Vault) Delete(ctx context.Context, id string) error {
	return v.st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM secrets WHERE id=?`, id)
		return err
	})
}

// Verify decrypts every secret to detect a wrong key early.
func (v *Vault) Verify(ctx context.Context) (int, error) {
	rows, err := v.st.DB.QueryContext(ctx, `SELECT id,nonce,ciphertext FROM secrets`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id string
		var nonce, ct []byte
		if err := rows.Scan(&id, &nonce, &ct); err != nil {
			return n, err
		}
		plain, err := v.Open(nonce, ct, "secret:"+id)
		if err != nil {
			return n, err
		}
		clear(plain)
		n++
	}
	return n, rows.Err()
}

// ---- redaction ---------------------------------------------------------------

var secretKeyRe = regexp.MustCompile(`(?i)(pass(word|wd)?|secret|token|api[_-]?key|apikey|authorization|cookie|private|credential)`)

// IsSecretKey reports whether a field name looks sensitive.
func IsSecretKey(k string) bool { return secretKeyRe.MatchString(k) }

var inlineRe = regexp.MustCompile(`(?i)((?:password|passwd|token|secret|apikey|api_key|authorization|cookie)["']?\s*[=:]\s*)("[^"]*"|'[^']*'|(?:basic|bearer)\s+\S+|\S+)`)
var pveTokRe = regexp.MustCompile(`PVEAPIToken=[^\s"']+`)
var bearerRe = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+`)

// RedactString removes inline credentials from free text such as error messages.
func RedactString(s string) string {
	s = pveTokRe.ReplaceAllString(s, "PVEAPIToken=<redacted>")
	s = bearerRe.ReplaceAllString(s, "${1}<redacted>")
	return inlineRe.ReplaceAllString(s, "${1}<redacted>")
}

// RedactMap returns a copy with sensitive keys masked, recursively.
func RedactMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if IsSecretKey(k) {
			if v == nil || v == "" {
				out[k] = v
			} else {
				out[k] = "<redacted>"
			}
			continue
		}
		out[k] = redactValue(v)
	}
	return out
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return RedactMap(t)
	case string:
		return RedactString(t)
	case []any:
		arr := make([]any, len(t))
		for i, e := range t {
			arr[i] = redactValue(e)
		}
		return arr
	default:
		return v
	}
}
