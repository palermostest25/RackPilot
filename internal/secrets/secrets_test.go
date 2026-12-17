// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/palermostest25/RackPilot/internal/store"
)

func TestKeyFile(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	d := t.TempDir()
	p := filepath.Join(d, KeyFile)
	if _, err := LoadOrCreateKey(d, false); err == nil {
		t.Fatal("created missing key")
	}
	k, err := LoadOrCreateKey(d, true)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("permissions")
	}
	if k2, err := LoadOrCreateKey(d, true); err != nil || !bytes.Equal(k, k2) {
		t.Fatal("key changed")
	}
	if err := os.Chmod(p, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(d, true); err == nil {
		t.Fatal("accepted public key file")
	}
	if err := os.Rename(p, p+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p+".old", 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p+".old", p); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(d, true); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestVault(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	ctx := t.Context()
	d := t.TempDir()
	if _, err := store.InitDataDir(d); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, d, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := LoadOrCreateKey(d, true)
	if err != nil {
		t.Fatal(err)
	}
	v, err := New(st, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"first", "updated"} {
		if err = v.Put(ctx, "device", "fixture", value); err != nil {
			t.Fatal(err)
		}
		if got, err := v.Get(ctx, "device"); err != nil || got != value {
			t.Fatal("bad value")
		}
	}
	wrong, err := New(st, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = wrong.Verify(ctx); !errors.Is(err, ErrWrongKey) {
		t.Fatal("wrong key")
	}
	for _, q := range []string{"UPDATE secrets SET id='different'", "UPDATE secrets SET nonce=x'00'"} {
		if _, err = st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
		if _, err = v.Verify(ctx); !errors.Is(err, ErrWrongKey) {
			t.Fatal("accepted tampering")
		}
	}
}

func TestRedaction(t *testing.T) {
	m := map[string]any{"nested": []any{[]any{map[string]any{"password": "hidden"}}, "Authorization: Basic hidden", "PVEAPIToken=hidden", `{"token":"hidden"}`, "Bearer hidden"}}
	raw, err := json.Marshal(RedactMap(m))
	if err != nil || strings.Contains(string(raw), "hidden") {
		t.Fatal("credential leaked")
	}
}
