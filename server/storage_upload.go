// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"io"

	"github.com/sudosylabs/proctor/packages/vfs"
	"github.com/sudosylabs/proctor/server/store"
)

// storageUploadFence checks new writes against live nodes on the primary.
// Reads and cleanup continue to use this process's existing backend.
type storageUploadFence struct {
	vfs.FileSystem
	settings store.SettingsStore
}

func (f storageUploadFence) Write(ctx context.Context, path string, body io.Reader, opts vfs.WriteOptions) (vfs.Info, error) {
	if err := f.settings.CheckStorageUpload(ctx); err != nil {
		return vfs.Info{}, err
	}
	return f.FileSystem.Write(ctx, path, body, opts)
}

func (f storageUploadFence) Close() error {
	if closer, ok := f.FileSystem.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}
