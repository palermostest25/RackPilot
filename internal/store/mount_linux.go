// SPDX-License-Identifier: Apache-2.0

package store

import (
	"golang.org/x/sys/unix"
	"path/filepath"
)

// Device numbers cannot distinguish a bind mount from its parent. Linux 5.8+
// reports mount IDs via statx, including within a container mount namespace.
func isMountpoint(abs string) (bool, error) {
	var here, parent unix.Statx_t
	for path, st := range map[string]*unix.Statx_t{abs: &here, filepath.Dir(abs): &parent} {
		if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_MNT_ID|unix.STATX_BASIC_STATS, st); err != nil {
			return false, err
		}
	}
	return abs == "/" || here.Mnt_id != parent.Mnt_id || here.Dev_major != parent.Dev_major || here.Dev_minor != parent.Dev_minor, nil
}
