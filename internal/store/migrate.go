// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"fmt"
)

// migrations are append-only. Never edit a released migration.
var migrations = []string{
	// 1: base schema
	`CREATE TABLE docs (kind TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, updated_at INTEGER NOT NULL, PRIMARY KEY(kind,id));
	CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
	CREATE TABLE users (
		id TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE COLLATE NOCASE, role TEXT NOT NULL,
		pw_hash TEXT NOT NULL, totp_secret_enc TEXT NOT NULL DEFAULT '', recovery_hashes TEXT NOT NULL DEFAULT '[]',
		disabled INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, pw_changed_at INTEGER NOT NULL);
	CREATE TABLE sessions (
		id_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE, csrf TEXT NOT NULL,
		created_at INTEGER NOT NULL, last_seen INTEGER NOT NULL, expires_at INTEGER NOT NULL,
		reauth_at INTEGER NOT NULL DEFAULT 0, ip TEXT NOT NULL DEFAULT '', ua TEXT NOT NULL DEFAULT '');
	CREATE TABLE secrets (id TEXT PRIMARY KEY, nonce BLOB NOT NULL, ciphertext BLOB NOT NULL, label TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, rotated_at INTEGER NOT NULL);
	CREATE TABLE audit (
		seq INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, severity TEXT NOT NULL, category TEXT NOT NULL,
		actor TEXT NOT NULL DEFAULT '', target TEXT NOT NULL DEFAULT '', job_id TEXT NOT NULL DEFAULT '',
		message TEXT NOT NULL, detail TEXT NOT NULL DEFAULT '{}');
	CREATE INDEX audit_ts ON audit(ts);
	CREATE INDEX audit_job ON audit(job_id);
	CREATE TABLE jobs (
		id TEXT PRIMARY KEY, kind TEXT NOT NULL, occurrence_key TEXT UNIQUE, state TEXT NOT NULL, dry_run INTEGER NOT NULL,
		reason TEXT NOT NULL, priority INTEGER NOT NULL, requested_by TEXT NOT NULL, policy_version INTEGER NOT NULL,
		created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, not_before INTEGER NOT NULL DEFAULT 0,
		finished_at INTEGER NOT NULL DEFAULT 0, lease_owner TEXT NOT NULL DEFAULT '', lease_until INTEGER NOT NULL DEFAULT 0,
		snapshot TEXT NOT NULL DEFAULT '{}', plan TEXT NOT NULL DEFAULT '{}', summary TEXT NOT NULL DEFAULT '');
	CREATE INDEX jobs_state ON jobs(state);
	CREATE TABLE job_steps (
		job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE, idx INTEGER NOT NULL, stage INTEGER NOT NULL,
		system_id TEXT NOT NULL, action TEXT NOT NULL, method TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL DEFAULT 1, deadline INTEGER NOT NULL DEFAULT 0,
		issued_at INTEGER NOT NULL DEFAULT 0, op_ref TEXT NOT NULL DEFAULT '', evidence TEXT NOT NULL DEFAULT '{}',
		last_error TEXT NOT NULL DEFAULT '', blocked_by TEXT NOT NULL DEFAULT '', depends TEXT NOT NULL DEFAULT '[]',
		updated_at INTEGER NOT NULL, PRIMARY KEY(job_id, idx));
	CREATE TABLE telemetry_minute (source TEXT NOT NULL, metric TEXT NOT NULL, ts INTEGER NOT NULL, avg REAL NOT NULL, min REAL NOT NULL, max REAL NOT NULL, n INTEGER NOT NULL, PRIMARY KEY(source,metric,ts));
	CREATE TABLE telemetry_hour (source TEXT NOT NULL, metric TEXT NOT NULL, ts INTEGER NOT NULL, avg REAL NOT NULL, min REAL NOT NULL, max REAL NOT NULL, n INTEGER NOT NULL, PRIMARY KEY(source,metric,ts));
	CREATE TABLE deliveries (
		id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, notifier_id TEXT NOT NULL, event TEXT NOT NULL,
		severity TEXT NOT NULL, title TEXT NOT NULL, state TEXT NOT NULL, attempts INTEGER NOT NULL, error TEXT NOT NULL DEFAULT '', dedupe_key TEXT NOT NULL DEFAULT '');
	CREATE INDEX deliveries_ts ON deliveries(ts);
	CREATE TABLE action_tokens (
		hash TEXT PRIMARY KEY, action TEXT NOT NULL, scope TEXT NOT NULL, recipient TEXT NOT NULL, state_tag TEXT NOT NULL,
		dangerous INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, outcome TEXT NOT NULL DEFAULT '');
	CREATE TABLE enroll_tokens (
		hash TEXT PRIMARY KEY, os TEXT NOT NULL, label TEXT NOT NULL, system_id TEXT NOT NULL DEFAULT '', created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE agents (
		id TEXT PRIMARY KEY, pubkey TEXT NOT NULL UNIQUE, fingerprint TEXT NOT NULL, hostname TEXT NOT NULL, os TEXT NOT NULL, arch TEXT NOT NULL,
		version TEXT NOT NULL, info TEXT NOT NULL DEFAULT '{}', status TEXT NOT NULL, system_id TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL, approved_at INTEGER NOT NULL DEFAULT 0, last_seen INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE domain_state (domain_id TEXT PRIMARY KEY, state TEXT NOT NULL, data TEXT NOT NULL, updated_at INTEGER NOT NULL);
	CREATE TABLE overrides (key TEXT PRIMARY KEY, kind TEXT NOT NULL, value TEXT NOT NULL, created_by TEXT NOT NULL, created_at INTEGER NOT NULL);
	CREATE TABLE energy_daily (scope TEXT NOT NULL, day TEXT NOT NULL, kind TEXT NOT NULL, kwh REAL NOT NULL, cost REAL NOT NULL, PRIMARY KEY(scope,day,kind));`,
	// Paired phone apps: one-time pairing codes and hashed device tokens.
	`CREATE TABLE pair_codes (hash TEXT PRIMARY KEY, created_by TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE devices (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, platform TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE,
		created_by TEXT NOT NULL, created_at INTEGER NOT NULL, last_seen INTEGER NOT NULL DEFAULT 0);`,
	// Scoped service tokens for peer integrations (e.g. RackLume reading/controlling climate).
	`CREATE TABLE service_tokens (
		id TEXT PRIMARY KEY, name TEXT NOT NULL, scope TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE,
		created_by TEXT NOT NULL, created_at INTEGER NOT NULL, last_seen INTEGER NOT NULL DEFAULT 0);`,
}

// SchemaVersion is the highest migration this binary understands.
func SchemaVersion() int { return len(migrations) }

func migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this binary supports (%d): downgrades are not supported, restore the pre-upgrade backup or reinstall the newer version", cur, len(migrations))
	}
	for v := cur + 1; v <= len(migrations); v++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[v-1]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", v, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(?, strftime('%s','now'))`, v); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %d commit: %w", v, err)
		}
	}
	return nil
}

// CurrentVersion returns the applied schema version.
func (s *Store) CurrentVersion(ctx context.Context) (int, error) {
	var v int
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&v)
	return v, err
}
