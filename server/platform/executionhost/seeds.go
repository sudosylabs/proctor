// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package executionhost

import (
	"context"
	"errors"
	"io"
	"path"

	"github.com/sudosylabs/execenv"
	"github.com/sudosylabs/execenv/archive"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
)

// SeedDigest is archive.Digest of the files, which every host computes from
// an archive the same way. It refuses a tree an archive cannot hold, so an
// owner decides the same way each time whether a machine has a seed.
func (h *Hosts) SeedDigest(files []environment.SeedFile) (string, error) {
	directories := map[string]bool{}
	entries := make([]archive.Entry, len(files))
	for index, file := range files {
		parent := path.Dir(file.Path)
		if execenv.ValidatePath(file.Path) != nil || parent != "." && !directories[parent] {
			return "", errors.New("the starter files cannot be an execution seed")
		}
		if file.Directory {
			directories[file.Path] = true
			entries[index] = archive.Entry{Path: file.Path, Dir: true}
			continue
		}
		if file.Size < 0 || execenv.ValidateSeedDigest(file.SHA256) != nil {
			return "", errors.New("the starter files cannot be an execution seed")
		}
		entries[index] = archive.Entry{Path: file.Path, Size: file.Size, SHA256: file.SHA256}
	}
	return archive.Digest(entries), nil
}

// PutSeed streams the files to the host as an archive. A host that already
// holds the seed stops reading at the header, which ends the stream.
func (h *Hosts) PutSeed(ctx context.Context, report environment.HostReport, files []environment.SeedFile,
	open environment.SeedOpener,
) error {
	digest, err := h.SeedDigest(files)
	if err != nil {
		return err
	}
	reader, writer := io.Pipe()
	written := make(chan error, 1)
	go func() {
		writeErr := writeSeed(ctx, writer, files, open)
		_ = writer.CloseWithError(writeErr)
		written <- writeErr
	}()
	err = h.onHost(ctx, report, "put seed", func(client execenv.Host) error {
		_, putErr := client.PutSeed(ctx, digest, reader)
		return putErr
	})
	_ = reader.CloseWithError(io.ErrClosedPipe)
	// A body that failed to open is why the host refused the archive.
	if writeErr := <-written; writeErr != nil && !errors.Is(writeErr, io.ErrClosedPipe) {
		return writeErr
	}
	return err
}

func writeSeed(ctx context.Context, w io.Writer, files []environment.SeedFile, open environment.SeedOpener) error {
	seed, err := archive.NewWriter(w, archive.CodecZstd)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.Directory {
			err = seed.Dir(file.Path)
		} else {
			err = writeSeedFile(ctx, seed, file, open)
		}
		if err != nil {
			return err
		}
	}
	_, err = seed.Close()
	return err
}

func writeSeedFile(ctx context.Context, seed *archive.Writer, file environment.SeedFile, open environment.SeedOpener) error {
	body, err := open(ctx, file.Path)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return seed.File(file.Path, false, file.Size, body)
}

// Seeds lists the digests of the seeds a currently configured host holds.
func (h *Hosts) Seeds(ctx context.Context, report environment.HostReport) ([]string, error) {
	var digests []string
	err := h.onHost(ctx, report, "list seeds", func(client execenv.Host) error {
		seeds, err := client.Seeds(ctx)
		for _, seed := range seeds {
			digests = append(digests, seed.Digest)
		}
		return err
	})
	return digests, err
}

// DeleteSeed removes a seed from a currently configured host. Machines
// created from it keep their copy.
func (h *Hosts) DeleteSeed(ctx context.Context, report environment.HostReport, digest string) error {
	return h.onHost(ctx, report, "delete seed", func(client execenv.Host) error {
		return client.DeleteSeed(ctx, digest)
	})
}
