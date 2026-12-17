// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package store

import "errors"

func isMountpoint(string) (bool, error) {
	return false, errors.New("mount point checks are only supported on Unix")
}
