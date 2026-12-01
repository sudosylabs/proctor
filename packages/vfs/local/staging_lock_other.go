//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly || windows)

// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package local

import "os"

const stagingRecoverySupported = false

func tryStagingLock(*os.File) (bool, error) { return true, nil }
