// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// VerifySchema compares the actual catalog against a clean migration. A version
// number alone cannot establish that a snapshot is a complete RackPilot DB.
func (s *Store) VerifySchema(ctx context.Context) error {
	ref, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer ref.Close()
	if err = migrate(ctx, ref); err != nil {
		return err
	}
	catalog := func(db *sql.DB) ([]string, error) {
		rows, err := db.QueryContext(ctx, "SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY type, name")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var ddl string
			if err = rows.Scan(&ddl); err != nil {
				return nil, err
			}
			out = append(out, ddl)
		}
		return out, rows.Err()
	}
	want, err := catalog(ref)
	if err != nil {
		return err
	}
	got, err := catalog(s.DB)
	if err != nil {
		return err
	}
	if !slices.Equal(want, got) {
		return errors.New("database schema does not match expected migrations")
	}
	var bad int
	if err = s.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&bad); err != nil {
		return err
	}
	if bad != 0 {
		return errors.New("broken database references")
	}
	return nil
}

func checkHistory(ctx context.Context, db *sql.DB) error {
	var first, last, count int
	if err := db.QueryRowContext(ctx, "SELECT min(version),max(version),count(*) FROM schema_migrations").Scan(&first, &last, &count); err != nil {
		return fmt.Errorf("missing or invalid migration history: %w", err)
	}
	if first != 1 || count != last {
		return errors.New("incomplete migration history")
	}
	return nil
}
