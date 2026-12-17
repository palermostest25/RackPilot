// SPDX-License-Identifier: Apache-2.0
package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

const pass = "test backup passphrase"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func source(t *testing.T, secret string) *store.Store {
	t.Helper()
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	dir := t.TempDir()
	_, err := store.InitDataDir(dir)
	must(t, err)
	st, err := store.Open(t.Context(), dir, store.Options{})
	must(t, err)
	t.Cleanup(func() { st.Close() })
	key, err := secrets.LoadOrCreateKey(dir, true)
	must(t, err)
	vault, err := secrets.New(st, key)
	must(t, err)
	must(t, vault.Put(t.Context(), "example", "fixture", secret))
	return st
}

func verify(t *testing.T, dir, secret string) {
	t.Helper()
	st, err := store.Open(t.Context(), dir, store.Options{})
	must(t, err)
	defer st.Close()
	key, err := secrets.LoadOrCreateKey(dir, false)
	must(t, err)
	vault, err := secrets.New(st, key)
	must(t, err)
	got, err := vault.Get(t.Context(), "example")
	must(t, err)
	if got != secret {
		t.Fatal("secret mismatch")
	}
}

func TestPortableRestore(t *testing.T) {
	ctx := t.Context()
	st := source(t, "hidden-test-value")
	_, err := st.DB.Exec(`INSERT INTO settings VALUES('automation.armed','true');
 INSERT INTO users(id,username,role,pw_hash,created_at,pw_changed_at) VALUES('u','admin','admin','x',1,1);
 INSERT INTO sessions(id_hash,user_id,csrf,created_at,last_seen,expires_at) VALUES('s','u','test',1,1,1);
 INSERT INTO jobs(id,kind,state,dry_run,reason,priority,requested_by,policy_version,created_at,updated_at) VALUES ('j','scheduled','running',0,'',0,'u',1,1,1);`)
	must(t, err)
	file, err := Create(ctx, st, pass)
	must(t, err)
	key, err := secrets.LoadOrCreateKey(st.Dir, false)
	must(t, err)
	if bytes.Contains(file, key) || bytes.Contains(file, []byte("SQLite format")) || bytes.Contains(file, []byte("hidden-test-value")) {
		t.Fatal("unencrypted backup")
	}
	must(t, Validate(ctx, file, pass))
	dir := t.TempDir()
	must(t, Restore(ctx, dir, file, pass))
	verify(t, dir, "hidden-test-value")
	restored, err := store.Open(ctx, dir, store.Options{})
	must(t, err)
	defer restored.Close()
	var ok bool
	must(t, restored.DB.QueryRow(`SELECT (SELECT value FROM settings WHERE key='automation.armed')='false' AND (SELECT count(*) FROM sessions)=0 AND (SELECT state FROM jobs WHERE id='j')='aborted'`).Scan(&ok))
	if !ok {
		t.Fatal("restore replay risk")
	}
	original, err := st.GetSetting(ctx, "automation.armed")
	must(t, err)
	if original != "true" {
		t.Fatal("source changed")
	}
	old := source(t, "previous")
	must(t, old.Close())
	must(t, Restore(ctx, old.Dir, file, pass))
	verify(t, old.Dir, "hidden-test-value")
	paths, err := filepath.Glob(filepath.Join(old.Dir, "rollback-*"))
	must(t, err)
	if len(paths) != 1 {
		t.Fatal("missing rollback")
	}
	verify(t, paths[0], "previous")
}

func TestRejectInvalidBackup(t *testing.T) {
	ctx := t.Context()
	st := source(t, "original")
	if _, err := Create(ctx, st, "short"); err == nil {
		t.Fatal("weak passphrase")
	}
	file, err := Create(ctx, st, pass)
	must(t, err)
	must(t, st.Close())
	altered := bytes.Clone(file)
	altered[len(altered)-1] ^= 1
	for _, tc := range []struct {
		file     []byte
		password string
	}{{file, "incorrect password"}, {altered, pass}, {file[:10], pass}, {file[:len(file)-1], pass}} {
		if err = Restore(ctx, st.Dir, tc.file, tc.password); err == nil {
			t.Fatal("accepted invalid backup")
		}
	}
	verify(t, st.Dir, "original")
}

func TestRollbackAfterFailedSwap(t *testing.T) {
	st := source(t, "original")
	must(t, st.Close())
	stage := t.TempDir()
	// Replacement fails after swapping the DB because the staged key is absent.
	must(t, os.WriteFile(filepath.Join(stage, store.DBFile), []byte("replacement"), 0600))
	must(t, os.WriteFile(filepath.Join(stage, store.MarkerFile), nil, 0600))
	if err := install(st.Dir, stage); err == nil {
		t.Fatal("expected missing key failure")
	}
	verify(t, st.Dir, "original")
}

func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Validate(ctx, nil, ""); err == nil {
		t.Fatal("accepted cancelled validation")
	}
}

func TestInterruptedRestore(t *testing.T) {
	st := source(t, "previous")
	must(t, st.Close())
	previous, err := os.MkdirTemp(st.Dir, "rollback-*")
	must(t, err)
	j := journal{filepath.Base(previous), map[string]bool{}}
	for _, f := range []string{store.DBFile, secrets.KeyFile, store.MarkerFile} {
		must(t, os.Link(filepath.Join(st.Dir, f), filepath.Join(previous, f)))
		j.Present[f] = true
	}
	raw, err := json.Marshal(j)
	must(t, err)
	must(t, store.CreateFileAtomic(filepath.Join(st.Dir, store.RestorePending), raw, 0600))
	must(t, store.WriteFileAtomic(filepath.Join(st.Dir, secrets.KeyFile), []byte("incomplete"), 0600))
	if _, err := store.Open(t.Context(), st.Dir, store.Options{}); err == nil {
		t.Fatal("opened mixed state")
	}
	must(t, recoverPending(st.Dir))
	verify(t, st.Dir, "previous")
}

func TestBackupRequiresMatchingKey(t *testing.T) {
	st := source(t, "previous")
	creds := t.TempDir()
	must(t, os.WriteFile(filepath.Join(creds, "rackpilot-master-key"), bytes.Repeat([]byte("0"), 64), 0600))
	file, err := Create(t.Context(), st, pass)
	must(t, err)
	t.Setenv("CREDENTIALS_DIRECTORY", creds)
	if _, err := Create(t.Context(), st, pass); err == nil {
		t.Fatal("created snapshot with mismatched key")
	}
	must(t, Validate(t.Context(), file, pass))
	if err := Restore(t.Context(), t.TempDir(), file, pass); err == nil {
		t.Fatal("ignored shadowing systemd credential")
	}
}
