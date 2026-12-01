//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

// Package local provides a VFS backend rooted in a local directory.
//
// The backend rejects observed symbolic links beneath its root. The root
// directory should nevertheless be writable only by the application because
// portable Go filesystem APIs cannot eliminate every symlink time-of-check to
// time-of-use race caused by a hostile local process.

package local

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const stagingRecoverySupported = true

func tryStagingLock(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}
