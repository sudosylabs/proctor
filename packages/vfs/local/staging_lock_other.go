//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly || windows)

// Package local provides a VFS backend rooted in a local directory.
//
// The backend rejects observed symbolic links beneath its root. The root
// directory should nevertheless be writable only by the application because
// portable Go filesystem APIs cannot eliminate every symlink time-of-check to
// time-of-use race caused by a hostile local process.

package local

import "os"

const stagingRecoverySupported = false

func tryStagingLock(*os.File) (bool, error) { return true, nil }
