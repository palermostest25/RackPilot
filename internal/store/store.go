// SPDX-License-Identifier: Apache-2.0

// Package store owns the SQLite database inside a deliberately writable,
// verified data directory. It fails closed: a missing marker, missing
// database or newer schema refuses to start instead of silently creating
// fresh, empty state (for example on a tmpfs after a USB SSD failed to mount).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver (BSD-3-Clause)
)

const (
	RestorePending = ".restore-pending"
	MarkerFile     = ".rackpilot-data"
	DBFile         = "rackpilot.db"
)

// Marker identifies an initialised data directory.
type Marker struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Product string    `json:"product"`
}

var (
	ErrNotInitialised  = errors.New("data directory is not initialised (marker missing): refusing to create a new database; run `rackpilot -init -data <dir>` once, or mount the data volume")
	ErrDatabaseMissing = errors.New("data directory marker exists but the database is missing: refusing to create an empty database; restore a backup or investigate the mount")
	ErrNotFound        = errors.New("not found")
)

// Store wraps the database.
type Store struct {
	DB       *sql.DB
	Dir      string
	Marker   Marker
	mu       sync.Mutex // serialises write transactions
	ReadOnly bool
}

// InitDataDir creates the marker and an empty database in dir. It refuses if
// the directory already contains a marker or database.
func InitDataDir(dir string) (*Marker, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	for _, name := range []string{MarkerFile, DBFile, DBFile + "-wal", DBFile + "-shm", DBFile + "-journal", RestorePending} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("cannot initialise %s: %s exists or is inaccessible", dir, name)
		}
	}
	if err := checkWritable(dir); err != nil {
		return nil, err
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	m := Marker{ID: hex.EncodeToString(b), Created: time.Now().UTC(), Product: "rackpilot"}
	data, _ := json.MarshalIndent(m, "", "  ")
	if err := CreateFileAtomic(filepath.Join(dir, MarkerFile), data, 0o640); err != nil {
		return nil, err
	}
	if err := CreateFileAtomic(filepath.Join(dir, DBFile), nil, 0600); err != nil {
		return nil, err
	}
	db, err := openDB(filepath.Join(dir, DBFile))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := migrate(context.Background(), db); err != nil {
		return nil, err
	}
	return &m, nil
}

// Options controls Open.
type Options struct {
	// ExpectedMarkerID, if set, must match the marker (binds the install to a
	// specific data volume).
	ExpectedMarkerID string
	// RequireMountpoint refuses to open unless dir is its own mount point.
	RequireMountpoint bool
}

// ReadMarker verifies the identity record independently of database health.
func ReadMarker(dir string) (Marker, error) {
	if fi, err := os.Lstat(filepath.Join(dir, MarkerFile)); err == nil && (!fi.Mode().IsRegular() || fi.Size() > 4096) {
		return Marker{}, errors.New("invalid marker file")
	}
	raw, err := os.ReadFile(filepath.Join(dir, MarkerFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Marker{}, ErrNotInitialised
		}
		return Marker{}, fmt.Errorf("read marker: %w", err)
	}
	var m Marker
	if err := json.Unmarshal(raw, &m); err != nil {
		return Marker{}, errors.New("data directory marker is corrupt")
	}

	if _, err := hex.DecodeString(m.ID); err != nil || len(m.ID) != 32 || m.Product != "rackpilot" || m.Created.IsZero() {
		return Marker{}, errors.New("invalid RackPilot volume marker")
	}
	return m, nil
}

// Open validates and opens an initialised data directory.
func Open(ctx context.Context, dir string, opt Options) (*Store, error) {
	if _, err := os.Lstat(filepath.Join(dir, RestorePending)); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("restore incomplete: see docs/BACKUPS.md before restarting")
	}
	m, err := ReadMarker(dir)
	if err != nil {
		return nil, err
	}
	if opt.ExpectedMarkerID != "" && opt.ExpectedMarkerID != m.ID {
		return nil, fmt.Errorf("data directory marker id %s does not match expected %s: wrong volume mounted?", m.ID, opt.ExpectedMarkerID)
	}
	if opt.RequireMountpoint {
		ok, err := IsMountpoint(dir)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%s is not a mount point but RACKPILOT_REQUIRE_MOUNT is set: the data volume is probably not mounted", dir)
		}
	}
	dbPath := filepath.Join(dir, DBFile)
	if fi, err := os.Lstat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrDatabaseMissing
		}
		return nil, err
	} else if !fi.Mode().IsRegular() || fi.Size() < 100 || fi.Mode().Perm()&0200 == 0 {
		return nil, errors.New("database missing, truncated or read-only")
	}
	if err := checkWritable(dir); err != nil {
		return nil, fmt.Errorf("data directory is not writable (read-only or full filesystem?): %w", err)
	}
	db, err := openDB(dbPath)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil || integrity != "ok" {
		db.Close()
		return nil, fmt.Errorf("database integrity check failed (%s %v): restore from backup", integrity, err)
	}
	if err := checkHistory(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	st := &Store{DB: db, Dir: dir, Marker: m}
	if err := st.VerifySchema(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return st, nil
}

// OpenMemory opens a throwaway in-memory database for tests and the demo.
func OpenMemory() (*Store, error) {
	dir, err := os.MkdirTemp("", "rackpilot-mem-*")
	if err != nil {
		return nil, err
	}
	if _, err := InitDataDir(dir); err != nil {
		return nil, err
	}
	return Open(context.Background(), dir, Options{})
}

func openDB(path string) (*sql.DB, error) {
	// WAL with synchronous=FULL: durable across power loss, fewer fsyncs than
	// rollback journal. busy_timeout avoids spurious SQLITE_BUSY.
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: abs}).String() + "?mode=rw&_pragma=trusted_schema(OFF)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=wal_autocheckpoint(1000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // single connection: no writer contention, deterministic ordering
	db.SetConnMaxLifetime(0)
	return db, nil
}

func checkWritable(dir string) error {
	if fi, err := os.Stat(dir); err != nil {
		return err
	} else if fi.Mode().Perm()&0222 == 0 {
		return os.ErrPermission
	}
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_, werr := f.Write([]byte("ok"))
	serr := f.Sync()
	f.Close()
	os.Remove(name)
	if werr != nil {
		return werr
	}
	return serr
}

// SyncDir makes directory entry updates durable before reporting success.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// CreateFileAtomic installs a file without overwriting a concurrent creator.
func CreateFileAtomic(path string, data []byte, mode os.FileMode) error {
	return publish(path, data, mode, os.Link)
}

func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	return publish(path, data, mode, os.Rename)
}

func publish(path string, data []byte, mode os.FileMode, install func(string, string) error) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = install(tmp.Name(), path); err != nil {
		return err
	}
	return SyncDir(dir)
}

// Close checkpoints and closes the database.
func (s *Store) Close() error {
	if s == nil || s.DB == nil {
		return nil
	}
	var busy, frames, done int
	err := s.DB.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done)
	if busy != 0 {
		err = errors.New("database checkpoint busy")
	}
	return errors.Join(err, s.DB.Close())
}

// Tx runs fn in a serialised write transaction.
func (s *Store) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Backup writes a consistent copy of the live database to dst using
// SQLite's VACUUM INTO (an online, transactionally consistent snapshot).
func (s *Store) Backup(ctx context.Context, dst string) error {
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup target %s exists", dst)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := CreateFileAtomic(dst, nil, 0600); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		os.Remove(dst)
		return err
	}
	f, err := os.Open(dst)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close(), SyncDir(filepath.Dir(dst)))
}

// ---- generic documents -----------------------------------------------------

// Doc kinds.
const (
	KindSite          = "site"
	KindSystem        = "system"
	KindRetired       = "retired_guest" // settings of guests deleted in Proxmox
	KindDomain        = "domain"
	KindIntegration   = "integration"
	KindUPSSource     = "nut_source"
	KindSchedule      = "schedule"
	KindNotifier      = "notifier"
	KindRoute         = "route"
	KindTariff        = "tariff"
	KindGroup         = "group"
	KindOutlet        = "outlet"
	KindClimateDevice = "climate_device"
	KindClimateState  = "climate_state"
)

// Put inserts or replaces a JSON document.
func (s *Store) Put(ctx context.Context, kind, id string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO docs(kind,id,data,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data, updated_at=excluded.updated_at`,
			kind, id, string(data), time.Now().UnixMilli())
		return err
	})
}

// PutTx is Put inside an existing transaction.
func PutTx(ctx context.Context, tx *sql.Tx, kind, id string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO docs(kind,id,data,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data, updated_at=excluded.updated_at`,
		kind, id, string(data), time.Now().UnixMilli())
	return err
}

// Delete removes a document.
func (s *Store) Delete(ctx context.Context, kind, id string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM docs WHERE kind=? AND id=?`, kind, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Get loads a document into a typed value.
func Get[T any](ctx context.Context, s *Store, kind, id string) (T, error) {
	var out T
	var data string
	err := s.DB.QueryRowContext(ctx, `SELECT data FROM docs WHERE kind=? AND id=?`, kind, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	err = json.Unmarshal([]byte(data), &out)
	return out, err
}

// List loads all documents of a kind ordered by id.
func List[T any](ctx context.Context, s *Store, kind string) ([]T, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT data FROM docs WHERE kind=? ORDER BY id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var v T
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---- key/value settings ------------------------------------------------------

// GetSetting returns a raw JSON setting value or "" if unset.
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// AllSettings returns every stored setting.
func (s *Store) AllSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key,value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetSettings stores raw JSON values atomically.
func (s *Store) SetSettings(ctx context.Context, kv map[string]string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		for k, v := range kv {
			if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// NewID returns a short random identifier with a prefix.
func NewID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// IsMountpoint reports whether dir is on a different device than its parent.
func IsMountpoint(dir string) (bool, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	return isMountpoint(abs)
}

// SanitizeFilename keeps backup names safe.
func SanitizeFilename(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
}
