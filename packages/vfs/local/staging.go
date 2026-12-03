// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"
)

const stagingGrace = 24 * time.Hour

func beginStaging(dir string) (*os.File, error) {
	owner, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	locked, err := tryStagingLock(owner)
	if err != nil {
		return nil, errors.Join(err, owner.Close())
	}
	if !locked {
		return nil, errors.Join(errors.New("new staging directory is locked"), owner.Close())
	}
	return owner, nil
}

// The private staging tree contains only uploads. The grace period also protects
// a writer between creating its directory and acquiring its lock.
func reapStaging(directory string) {
	if !stagingRecoverySupported {
		return
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return
	}
	defer root.Close()
	cutoff := time.Now().Add(-stagingGrace)
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr == nil && info.ModTime().Before(cutoff) && abandonedStage(root, entry.Name()) {
			_ = root.RemoveAll(entry.Name())
		}
	}
}

func abandonedStage(root *os.Root, relative string) bool {
	marker := path.Join(relative, "lock")
	info, err := root.Lstat(marker)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	lock, err := root.OpenFile(marker, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer lock.Close()
	locked, err := tryStagingLock(lock)
	return err == nil && locked
}
