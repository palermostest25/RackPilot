// SPDX-License-Identifier: Apache-2.0

//go:build unix && !linux

package store

import (
	"path/filepath"
	"syscall"
)

func isMountpoint(abs string) (bool, error) {
	var st, pst syscall.Stat_t
	if err := syscall.Stat(abs, &st); err != nil {
		return false, err
	}
	if err := syscall.Stat(filepath.Dir(abs), &pst); err != nil {
		return false, err
	}
	if abs == "/" {
		return true, nil
	}
	return st.Dev != pst.Dev || st.Ino == pst.Ino, nil
}
