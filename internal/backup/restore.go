// SPDX-License-Identifier: Apache-2.0

package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/store"
)

var stateFiles = []string{store.DBFile + "-shm", store.DBFile + "-wal", store.DBFile + "-journal", store.DBFile, secrets.KeyFile, store.MarkerFile}

// Restore requires exclusive ownership of the stopped controller's data lock.
// Stage inside the mount: replacing the mount itself would lose the lock and
// cannot work for Docker bind mounts. The durable pending file gates store.Open
// until the full replacement (or rollback) has reached disk.
func Restore(ctx context.Context, dir string, file []byte, passphrase string) error {
	if err := acquire(ctx); err != nil {
		return err
	}
	defer release()
	stage, err := os.MkdirTemp(dir, ".restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err = unpack(ctx, stage, file, passphrase, true); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = recoverPending(dir); err != nil {
		return err
	}
	return install(dir, stage)
}

type journal struct {
	Previous string
	Present  map[string]bool
}

func install(dir, stage string) error {
	previous, err := os.MkdirTemp(dir, "rollback-*")
	if err != nil {
		return err
	}
	record := journal{filepath.Base(previous), make(map[string]bool)}
	saved := false
	defer func() {
		if !saved {
			os.RemoveAll(previous)
		}
	}()
	for _, name := range stateFiles {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to replace non-regular %s", name)
		}
		if err = os.Link(path, filepath.Join(previous, name)); err != nil {
			return err
		}
		record.Present[name] = true
		if name == store.MarkerFile {
			if _, err := store.ReadMarker(dir); err != nil {
				return err
			}
			// Preserve the existing volume binding across restore.
			if err = os.Remove(filepath.Join(stage, name)); err != nil {
				return err
			}
			if err = os.Link(path, filepath.Join(stage, name)); err != nil {
				return err
			}
		}
	}
	if err = store.SyncDir(previous); err != nil {
		return err
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	saved = true
	if err = store.CreateFileAtomic(filepath.Join(dir, store.RestorePending), raw, 0600); err != nil {
		return err
	}
	if err = replace(dir, stage); err != nil {
		return errors.Join(err, recoverPending(dir))
	}
	return nil
}

func replace(dir, stage string) error {
	for _, name := range stateFiles {
		path := filepath.Join(dir, name)
		if strings.HasPrefix(name, store.DBFile+"-") {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if err := os.Rename(filepath.Join(stage, name), path); err != nil {
			return err
		}
	}
	return commit(dir)
}

func commit(dir string) error {
	if err := store.SyncDir(dir); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, store.RestorePending)); err != nil {
		return err
	}
	return store.SyncDir(dir)
}

// The rollback set remains intact until commit, including on repeated crashes.
func recoverPending(dir string) error {
	raw, err := os.ReadFile(filepath.Join(dir, store.RestorePending))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var record journal
	if json.Unmarshal(raw, &record) != nil || record.Present == nil || !strings.HasPrefix(record.Previous, "rollback-") || filepath.Base(record.Previous) != record.Previous {
		return errors.New("invalid restore journal")
	}
	old := filepath.Join(dir, record.Previous)
	if info, err := os.Lstat(old); err != nil || !info.IsDir() {
		return errors.New("missing rollback directory")
	}
	for _, name := range stateFiles {
		original := filepath.Join(old, name)
		info, err := os.Lstat(original)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if (info != nil) != record.Present[name] || (info != nil && !info.Mode().IsRegular()) {
			return errors.New("invalid rollback file")
		}
	}
	for _, name := range stateFiles {
		path := filepath.Join(dir, name)
		original := filepath.Join(old, name)
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if record.Present[name] {
			if err = os.Link(original, path); err != nil {
				return err
			}
		}
	}
	return commit(dir)
}
