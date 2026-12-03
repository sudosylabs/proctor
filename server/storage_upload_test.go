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
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/packages/vfs"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type movingStorage struct {
	store.SettingsStore
	err error
}

func (s *movingStorage) CheckStorageUpload(context.Context) error { return s.err }

type storageProbe struct {
	vfs.FileSystem
	writes, reads int
}

func (s *storageProbe) Write(context.Context, string, io.Reader, vfs.WriteOptions) (vfs.Info, error) {
	s.writes++
	return vfs.Info{}, nil
}
func (s *storageProbe) Open(context.Context, string, vfs.OpenOptions) (*vfs.File, error) {
	s.reads++
	return &vfs.File{}, nil
}

func TestStorageFenceAdmitsReadsWhilePausingUploads(t *testing.T) {
	t.Parallel()
	settings := &movingStorage{err: model.ErrStorageMoving}
	probe := &storageProbe{}
	fenced := storageUploadFence{FileSystem: probe, settings: settings}
	_, err := fenced.Write(t.Context(), "file", nil, vfs.WriteOptions{})
	require.ErrorIs(t, err, model.ErrStorageMoving)
	require.Zero(t, probe.writes)
	_, err = fenced.Open(t.Context(), "file", vfs.OpenOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, probe.reads)
	settings.err = nil
	_, err = fenced.Write(t.Context(), "file", nil, vfs.WriteOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, probe.writes)
}
