// SPDX-License-Identifier: Apache-2.0
package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/palermostest25/RackPilot/internal/backup"
)

func TestReadArchiveBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup")
	if err := os.WriteFile(path, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := readArchive(path); err != nil || string(b) != "archive" {
		t.Fatalf("read archive: %v", err)
	}
	if err := os.Truncate(path, backup.MaxFileSize+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readArchive(path); err == nil {
		t.Fatal("accepted oversized archive")
	}
}
