// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"os"

	"github.com/sudosylabs/proctor/server/config"
)

// Open with the privileges of the answering node. Appending zero bytes
// leaves an existing log intact and exercises the same access mode.
func checkLogTarget(ctx context.Context, target config.LogTarget) bool {
	if ctx.Err() != nil {
		return false
	}
	info, err := os.Stat(target.File)
	if os.IsNotExist(err) {
		created, openErr := os.OpenFile(target.File, os.O_APPEND|os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if openErr == nil {
			closeErr := created.Close()
			removeErr := os.Remove(target.File)
			return closeErr == nil && removeErr == nil && ctx.Err() == nil
		}
		if !os.IsExist(openErr) {
			return false
		}
		info, err = os.Stat(target.File)
	}
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.OpenFile(target.File, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return false
	}
	return file.Close() == nil && ctx.Err() == nil
}
