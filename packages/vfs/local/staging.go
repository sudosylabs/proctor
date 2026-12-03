// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package local

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	stagingPrefix = ".vfs-stage-"
	stagingMarker = "proctor-vfs-stage"
	stagingGrace  = 24 * time.Hour
)

type stagedFile struct {
	info  fs.FileInfo
	owner *os.File
}

func stagingName(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), stagingPrefix)
}

// A name narrows the marker lookup, but only the marker makes a directory
// private. Staged data is created after the marker has been written.
func ownedStagingDirectory(directory string) bool {
	if !stagingName(filepath.Base(directory)) {
		return false
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return false
	}
	defer root.Close()
	const marker = "lock"
	info, err := root.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := root.Open(marker)
	if err != nil {
		return false
	}
	defer file.Close()
	opened, err := file.Stat()
	return err == nil && os.SameFile(info, opened) && validStagingMarker(file)
}

func validStagingMarker(reader io.Reader) bool {
	contents, err := io.ReadAll(io.LimitReader(reader, int64(len(stagingMarker)+1)))
	return err == nil && string(contents) == stagingMarker
}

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
	if _, err = owner.WriteString(stagingMarker); err != nil {
		return nil, errors.Join(err, owner.Close())
	}
	return owner, nil
}

// reapStaging removes only marked private directories without a live owner.
// The grace period also protects a directory whose writer is creating its lock.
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
	_ = fs.WalkDir(root.FS(), ".", func(relative string, entry fs.DirEntry, err error) error {
		if err != nil || relative == "." || !entry.IsDir() || !ownedStagingDirectory(filepath.Join(directory, relative)) {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr == nil && info.ModTime().Before(cutoff) && abandonedStage(root, relative) {
			_ = root.RemoveAll(relative)
		}
		return fs.SkipDir
	})
}

func abandonedStage(root *os.Root, relative string) bool {
	marker := path.Join(relative, "lock")
	info, err := root.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	lock, err := root.OpenFile(marker, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer lock.Close()
	locked, err := tryStagingLock(lock)
	if err != nil || !locked {
		return false
	}
	return validStagingMarker(lock)
}
