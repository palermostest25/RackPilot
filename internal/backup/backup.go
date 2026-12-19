// SPDX-License-Identifier: Apache-2.0

// Package backup exports portable authenticated snapshots and installs them offline.
package backup

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
	"golang.org/x/crypto/argon2"
)

const (
	magic       = "RackPilot\x01"
	headerSize  = len(magic) + 16
	MaxFileSize = 128 << 20
)

// Bound simultaneous Argon2 allocations and snapshot buffers on small hosts.
var busy = make(chan struct{}, 1)

func acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case busy <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func release() { <-busy }

func encryption(passphrase string, salt []byte) (cipher.AEAD, error) {
	if strings.ContainsAny(passphrase, "\r\n") || utf8.RuneCountInString(strings.TrimSpace(passphrase)) < 12 || len(passphrase) > 1024 {
		return nil, errors.New("use a single-line backup passphrase of at least 12 characters and at most 1024 bytes")
	}
	k := argon2.IDKey([]byte(passphrase), salt, 3, 32*1024, 1, 32)
	defer clear(k)
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Create snapshots WAL-backed state with SQLite VACUUM INTO. Only the encrypted
// result leaves the private staging directory.
func Create(ctx context.Context, st *store.Store, passphrase string) ([]byte, error) {
	if err := acquire(ctx); err != nil {
		return nil, err
	}
	defer release()
	header := make([]byte, headerSize)
	copy(header, magic)
	rand.Read(header[len(magic):])
	aead, err := encryption(passphrase, header[len(magic):])
	if err != nil {
		return nil, err
	}
	key, err := secrets.LoadOrCreateKey(st.Dir, false)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	dir, err := os.MkdirTemp(st.Dir, ".snapshot-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, store.DBFile)
	if err = st.Backup(ctx, path); err != nil {
		return nil, err
	}
	marker, err := os.ReadFile(filepath.Join(st.Dir, store.MarkerFile))
	if err != nil {
		return nil, err
	}
	if err = store.WriteFileAtomic(filepath.Join(dir, store.MarkerFile), marker, 0600); err != nil {
		return nil, err
	}
	if err = check(ctx, dir, key, false); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > int64(MaxFileSize-headerSize-32-aead.Overhead()) {
		return nil, errors.New("snapshot exceeds 128 MiB portable backup limit")
	}
	// Seal in place to avoid a second full-sized snapshot allocation.
	file := make([]byte, int64(headerSize)+32+info.Size()+int64(aead.Overhead()))
	copy(file, header)
	payload := file[headerSize : len(file)-aead.Overhead()]
	copy(payload, key)
	if _, err = io.ReadFull(f, payload[32:]); err != nil {
		clear(payload)
		return nil, err
	}
	aead.Seal(payload[:0], nil, payload, header)
	return file, nil
}

// Validate checks a portable archive in a private temporary directory.
func Validate(ctx context.Context, file []byte, passphrase string) error {
	return ValidateInDir(ctx, "", file, passphrase)
}

// ValidateInDir permits staging on a writable data volume when /tmp is small.
func ValidateInDir(ctx context.Context, parent string, file []byte, passphrase string) error {
	if err := acquire(ctx); err != nil {
		return err
	}
	defer release()
	dir, err := os.MkdirTemp(parent, ".rackpilot-validate-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	return unpack(ctx, dir, file, passphrase, false)
}

func unpack(ctx context.Context, dir string, file []byte, passphrase string, install bool) error {
	if len(file) < headerSize+32+28+100 || len(file) > MaxFileSize || !bytes.HasPrefix(file, []byte(magic)) {
		return errors.New("invalid, oversized or unsupported RackPilot backup")
	}
	aead, err := encryption(passphrase, file[len(magic):headerSize])
	if err != nil {
		return err
	}
	payload, err := aead.Open(nil, nil, file[headerSize:], file[:headerSize])
	if err != nil {
		return errors.New("backup authentication failed: incorrect passphrase or corrupt backup")
	}
	defer clear(payload)
	if err = ctx.Err(); err != nil {
		return err
	}
	if _, err = store.InitDataDir(dir); err != nil {
		return err
	}
	key := payload[:32]
	if err = store.WriteFileAtomic(filepath.Join(dir, store.DBFile), payload[32:], 0600); err != nil {
		return err
	}
	if err = check(ctx, dir, key, true); err != nil {
		return err
	}
	if !install {
		return nil
	}
	encoded := hex.AppendEncode(nil, key)
	defer clear(encoded)
	if err = store.CreateFileAtomic(filepath.Join(dir, secrets.KeyFile), encoded, 0600); err != nil {
		return err
	}
	// A systemd credential overrides master.key at startup.
	effective, err := secrets.LoadOrCreateKey(dir, false)
	if err != nil {
		return err
	}
	defer clear(effective)
	if subtle.ConstantTimeCompare(key, effective) != 1 {
		return errors.New("active systemd master key differs from backup")
	}
	return nil
}

func check(ctx context.Context, dir string, key []byte, prepare bool) (err error) {
	st, err := store.Open(ctx, dir, store.Options{})
	if err != nil {
		return errors.New("backup database is corrupt or has an incompatible schema")
	}
	defer func() { err = errors.Join(err, st.Close()) }()
	vault, err := secrets.New(st, key)
	if err != nil {
		return err
	}
	if _, err = vault.Verify(ctx); err != nil {
		return errors.New("backup credential verification failed")
	}
	var result string
	if err = st.DB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil || result != "ok" {
		return errors.New("backup integrity check failed")
	}
	if !prepare {
		return nil
	}
	// Staging is private and discarded in full on any error. Never replay an old
	// power command or resurrect active browser sessions or one-shot tokens.
	_, err = st.DB.ExecContext(ctx, `
 DELETE FROM sessions;
 DELETE FROM action_tokens;
 DELETE FROM enroll_tokens;
 DELETE FROM pair_codes;
 INSERT OR REPLACE INTO settings(key,value) VALUES('automation.armed','false');
 UPDATE jobs SET state='aborted',lease_owner='',lease_until=0,summary='Aborted by offline restore',
 updated_at=unixepoch()*1000,finished_at=unixepoch()*1000 WHERE state IN ('running','pending','blocked');
 INSERT INTO audit(ts,severity,category,message) VALUES(unixepoch()*1000,'warning','restore','Restored backup offline. Automation disarmed.');`)
	return err
}
