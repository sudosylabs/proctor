//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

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
