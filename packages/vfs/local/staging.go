// Package local provides a VFS backend rooted in a local directory.
//
// The backend rejects observed symbolic links beneath its root. The root
// directory should nevertheless be writable only by the application because
// portable Go filesystem APIs cannot eliminate every symlink time-of-check to
// time-of-use race caused by a hostile local process.

package local

import (
	"errors"
	"io"
	"io/fs"
	"os"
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
func reapStaging(root string) {
	if !stagingRecoverySupported {
		return
	}
	cutoff := time.Now().Add(-stagingGrace)
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root || !entry.IsDir() || !stagingName(entry.Name()) {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr == nil && info.ModTime().Before(cutoff) && abandonedStage(path) {
			_ = os.RemoveAll(path)
		}
		return fs.SkipDir
	})
}

func abandonedStage(path string) bool {
	marker := filepath.Join(path, "lock")
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	lock, err := os.OpenFile(marker, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer lock.Close()
	locked, err := tryStagingLock(lock)
	if err != nil || !locked {
		return false
	}
	contents, err := io.ReadAll(io.LimitReader(lock, int64(len(stagingMarker)+1)))
	return err == nil && string(contents) == stagingMarker
}
