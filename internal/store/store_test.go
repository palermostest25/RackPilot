// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) *Store {
	t.Helper()
	d := filepath.Join(t.TempDir(), "rack ?#&")
	m, err := InitDataDir(d)
	if err != nil {
		t.Fatal(err)
	}
	st, err := Open(t.Context(), d, Options{ExpectedMarkerID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestOpenFailsClosed(t *testing.T) {
	ctx := t.Context()
	d := t.TempDir()
	if _, err := Open(ctx, d, Options{}); !errors.Is(err, ErrNotInitialised) {
		t.Fatal("missing marker")
	}
	if _, err := InitDataDir(d); err != nil {
		t.Fatal(err)
	}
	if _, err := InitDataDir(d); err == nil {
		t.Fatal("reinitialized")
	}
	for _, o := range []Options{{ExpectedMarkerID: "another volume"}, {RequireMountpoint: true}} {
		if _, err := Open(ctx, d, o); err == nil {
			t.Fatal("accepted wrong volume")
		}
	}
	for _, tc := range []struct {
		name   string
		change func(string) error
	}{
		{"missing", os.Remove},
		{"truncated", func(p string) error { return os.Truncate(p, 0) }},
		{"corrupt", func(p string) error { return os.WriteFile(p, make([]byte, 8192), 0600) }},
		{"readonly", func(p string) error { return os.Chmod(p, 0400) }},
		{"pending", func(p string) error { return os.WriteFile(filepath.Join(filepath.Dir(p), RestorePending), nil, 0600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := fixture(t)
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(st.Dir, DBFile)
			if err := tc.change(p); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(ctx, st.Dir, Options{}); err == nil {
				t.Fatal("unsafe open")
			}
			if tc.name == "missing" {
				if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("recreated missing db")
				}
			}
		})
	}
}

func TestSchemaValidation(t *testing.T) {
	for _, q := range []string{"DROP TABLE users", "DELETE FROM schema_migrations", fmt.Sprintf("INSERT INTO schema_migrations VALUES (%d,1)", SchemaVersion()+1), "CREATE TRIGGER unexpected AFTER INSERT ON jobs BEGIN DELETE FROM users; END"} {
		st := fixture(t)
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(t.Context(), st.Dir, Options{}); err == nil {
			t.Fatalf("accepted %s", q)
		}
	}
}

func TestMigrationRollback(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// A conflicting object partway through migration must roll back all prior DDL.
	if _, err = db.Exec("CREATE TABLE audit (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if err = migrate(context.Background(), db); err == nil {
		t.Fatal("migration should fail")
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='docs'").Scan(&count); err != nil || count != 0 {
		t.Fatal("partial migration")
	}
	if _, err = db.Exec("DROP TABLE audit"); err != nil {
		t.Fatal(err)
	}
	if err = migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err = migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
}

func TestFullDisk(t *testing.T) {
	st := fixture(t)
	ctx := t.Context()
	if err := st.SetSettings(ctx, map[string]string{"original": "true"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec("PRAGMA max_page_count=1"); err != nil {
		t.Fatal(err)
	}
	err := st.SetSettings(ctx, map[string]string{"original": strings.Repeat("x", 1<<20)})
	var sqliteErr interface{ Code() int }
	if !errors.As(err, &sqliteErr) || sqliteErr.Code() != 13 {
		t.Fatalf("expected SQLITE_FULL, got %v", err)
	}
	if v, err := st.GetSetting(ctx, "original"); err != nil || v != "true" {
		t.Fatal("failed write changed state")
	}
}
