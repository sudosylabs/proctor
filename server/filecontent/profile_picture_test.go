// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package filecontent_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/image/tiff"

	"github.com/sudosylabs/proctor/packages/vfs"
	"github.com/sudosylabs/proctor/packages/vfs/local"
	"github.com/sudosylabs/proctor/packages/vfs/memory"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/filecontent"
	"github.com/sudosylabs/proctor/server/model"
)

func TestContentStoresCanonicalProfilePictureRenditionsWithoutUpscaling(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			source.Set(x, y, color.NRGBA{R: 200, G: 10, B: 20, A: 255})
		}
	}
	var input bytes.Buffer
	require.NoError(t, png.Encode(&input, source))
	for _, backend := range profileContentBackends() {
		t.Run(backend.name, func(t *testing.T) {
			content, err := filecontent.New(backend.open(t), filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
			require.NoError(t, err)
			revisionID := model.NewFileRevisionID()
			renditions, err := content.NormalizeAndStoreProfilePicture(context.Background(), revisionID, bytes.NewReader(input.Bytes()), int64(input.Len()), time.Unix(1, 0))
			require.NoError(t, err)
			require.Len(t, renditions, 3, "renditions")
			for _, rendition := range renditions {
				require.Equal(t, 20, rendition.Width)
				require.Equal(t, 20, rendition.Height)
				require.Equal(t, "image/jpeg", rendition.MediaType)
				body, openErr := content.OpenProfilePictureRendition(context.Background(), revisionID, rendition.ID)
				require.NoError(t, openErr)
				decoded, decodeErr := jpeg.Decode(body)
				_ = body.Close()
				require.NoError(t, decodeErr)
				require.Equal(t, 20, decoded.Bounds().Dx(), "decoded")
				require.Equal(t, 20, decoded.Bounds().Dy(), "decoded")
			}
		})
	}
}

func profileContentBackends() []struct {
	name string
	open func(*testing.T) vfs.FileSystem
} {
	return []struct {
		name string
		open func(*testing.T) vfs.FileSystem
	}{
		{name: "memory", open: func(*testing.T) vfs.FileSystem { return memory.New() }},
		{name: "local", open: func(t *testing.T) vfs.FileSystem {
			filesystem, err := local.New(filepath.Join(t.TempDir(), "vfs"))
			require.NoError(t, err)
			return filesystem
		}},
	}
}

func TestContentLeavesAnUncertainProfilePictureWriteForBoundedRecovery(t *testing.T) {
	t.Parallel()

	backend := &uncertainWriteVFS{FileSystem: memory.New(), failOnCall: 2}
	content, err := filecontent.New(backend, filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
	require.NoError(t, err)
	source := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	var input bytes.Buffer
	err = png.Encode(&input, source)
	require.NoError(t, err)
	revisionID := model.NewFileRevisionID()
	_, err = content.NormalizeAndStoreProfilePicture(context.Background(), revisionID, bytes.NewReader(input.Bytes()), int64(input.Len()), time.Unix(1, 0))
	require.True(t, filecontent.IsUnavailable(err), "uncertain write error")
	page, err := backend.FileSystem.List(context.Background(), vfs.ListOptions{Prefix: "files/", Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Entries, 1, "uncertain invisible objects")
	err = content.PurgeAbandonedFileRevision(context.Background(), revisionID)
	require.NoError(t, err)
	page, err = backend.FileSystem.List(context.Background(), vfs.ListOptions{Prefix: "files/", Limit: 10})
	require.NoError(t, err)
	require.Empty(t, page.Entries, "uncertain objects after purge")
}

type uncertainWriteVFS struct {
	vfs.FileSystem
	failOnCall int
	writes     int
}

func (f *uncertainWriteVFS) Write(ctx context.Context, path string, body io.Reader, options vfs.WriteOptions) (vfs.Info, error) {
	f.writes++
	info, err := f.FileSystem.Write(ctx, path, body, options)
	if err == nil && f.writes == f.failOnCall {
		return info, errors.New("write acknowledgement lost")
	}
	return info, err
}

func TestContentAcceptsSupportedProfilePictureFormatsAndRejectsOversizedDimensions(t *testing.T) {
	t.Parallel()

	source := image.NewNRGBA(image.Rect(0, 0, 40, 20))
	for _, test := range []struct {
		name   string
		encode func(*bytes.Buffer) error
	}{
		{name: "png", encode: func(output *bytes.Buffer) error { return png.Encode(output, source) }},
		{name: "jpeg", encode: func(output *bytes.Buffer) error { return jpeg.Encode(output, source, nil) }},
		{name: "webp", encode: func(output *bytes.Buffer) error {
			fixture, err := os.ReadFile(filepath.Join("testdata", "profile-picture.webp"))
			output.Write(fixture)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var input bytes.Buffer
			require.NoError(t, test.encode(&input))
			content, err := filecontent.New(memory.New(), filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
			require.NoError(t, err)
			_, err = content.NormalizeAndStoreProfilePicture(context.Background(), model.NewFileRevisionID(), bytes.NewReader(input.Bytes()), int64(input.Len()), time.Unix(1, 0))
			require.NoError(t, err)
		})
	}

	// imaging decodes TIFF and GIF too, and panics on crafted TIFF
	// (CVE-2023-36308); only the formats above may reach it.
	for _, test := range []struct {
		name   string
		encode func(*bytes.Buffer) error
	}{
		{name: "tiff", encode: func(output *bytes.Buffer) error { return tiff.Encode(output, source, nil) }},
		{name: "gif", encode: func(output *bytes.Buffer) error { return gif.Encode(output, source, nil) }},
	} {
		t.Run("rejects "+test.name, func(t *testing.T) {
			var input bytes.Buffer
			require.NoError(t, test.encode(&input))
			content, err := filecontent.New(memory.New(), filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
			require.NoError(t, err)
			_, err = content.NormalizeAndStoreProfilePicture(context.Background(), model.NewFileRevisionID(), bytes.NewReader(input.Bytes()), int64(input.Len()), time.Unix(1, 0))
			require.ErrorIs(t, err, user.ErrInvalidProfilePicture)
		})
	}

	oversized := image.NewNRGBA(image.Rect(0, 0, 4097, 1))
	var input bytes.Buffer
	require.NoError(t, png.Encode(&input, oversized))
	content, err := filecontent.New(memory.New(), filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
	require.NoError(t, err)
	_, err = content.NormalizeAndStoreProfilePicture(context.Background(), model.NewFileRevisionID(), bytes.NewReader(input.Bytes()), int64(input.Len()), time.Unix(1, 0))
	require.ErrorIs(t, err, user.ErrInvalidProfilePicture)
	tooLarge := bytes.Repeat([]byte{'x'}, (5<<20)+1)
	_, err = content.NormalizeAndStoreProfilePicture(context.Background(), model.NewFileRevisionID(), bytes.NewReader(tooLarge), int64(len(tooLarge)), time.Unix(1, 0))
	require.ErrorIs(t, err, user.ErrInvalidProfilePicture)
	_, err = content.NormalizeAndStoreProfilePicture(context.Background(), model.NewFileRevisionID(), nil, -1, time.Unix(1, 0))
	require.ErrorIs(t, err, user.ErrInvalidProfilePicture)
}

func TestContentAppliesEXIFOrientationBeforeProfilePictureCropping(t *testing.T) {
	t.Parallel()

	source := image.NewNRGBA(image.Rect(0, 0, 20, 40))
	for y := 0; y < 40; y++ {
		fill := color.NRGBA{R: 240, A: 255}
		if y >= 20 {
			fill = color.NRGBA{B: 240, A: 255}
		}
		for x := 0; x < 20; x++ {
			source.Set(x, y, fill)
		}
	}
	var encoded bytes.Buffer
	require.NoError(t, jpeg.Encode(&encoded, source, &jpeg.Options{Quality: 100}))
	oriented := jpegWithEXIFOrientation(t, encoded.Bytes(), 6)
	content, err := filecontent.New(memory.New(), filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
	require.NoError(t, err)
	revisionID := model.NewFileRevisionID()
	renditions, err := content.NormalizeAndStoreProfilePicture(context.Background(), revisionID, bytes.NewReader(oriented), int64(len(oriented)), time.Unix(1, 0))
	require.NoError(t, err)
	body, err := content.OpenProfilePictureRendition(context.Background(), revisionID, renditions[0].ID)
	require.NoError(t, err)
	decoded, err := jpeg.Decode(body)
	_ = body.Close()
	require.NoError(t, err)
	topLeft := color.NRGBAModel.Convert(decoded.At(2, 2)).(color.NRGBA)
	bottomLeft := color.NRGBAModel.Convert(decoded.At(2, 17)).(color.NRGBA)
	require.GreaterOrEqual(t, topLeft.B, uint8(180), "orientation was not applied before crop: top-left=%#v bottom-left=%#v", topLeft, bottomLeft)
	require.GreaterOrEqual(t, bottomLeft.B, uint8(180), "orientation was not applied before crop: top-left=%#v bottom-left=%#v", topLeft, bottomLeft)
	require.LessOrEqual(t, topLeft.R, uint8(80), "orientation was not applied before crop: top-left=%#v bottom-left=%#v", topLeft, bottomLeft)
	require.LessOrEqual(t, bottomLeft.R, uint8(80), "orientation was not applied before crop: top-left=%#v bottom-left=%#v", topLeft, bottomLeft)
}

func jpegWithEXIFOrientation(t *testing.T, jpegBytes []byte, orientation uint16) []byte {
	t.Helper()
	require.GreaterOrEqual(t, len(jpegBytes), 2, "invalid JPEG fixture")
	require.Equal(t, byte(0xff), jpegBytes[0], "invalid JPEG fixture")
	require.Equal(t, byte(0xd8), jpegBytes[1], "invalid JPEG fixture")
	payload := make([]byte, 32)
	copy(payload, []byte{'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 0x2a, 0, 8, 0, 0, 0})
	binary.LittleEndian.PutUint16(payload[14:16], 1)
	binary.LittleEndian.PutUint16(payload[16:18], 0x0112)
	binary.LittleEndian.PutUint16(payload[18:20], 3)
	binary.LittleEndian.PutUint32(payload[20:24], 1)
	binary.LittleEndian.PutUint16(payload[24:26], orientation)
	segment := []byte{0xff, 0xe1, 0, byte(len(payload) + 2)} //nolint:gosec // G115: the payload is a fixed 32 bytes.
	segment = append(segment, payload...)
	result := append([]byte(nil), jpegBytes[:2]...)
	result = append(result, segment...)
	return append(result, jpegBytes[2:]...)
}

func TestContentFlattensProfilePictureTransparencyOntoWhite(t *testing.T) {
	t.Parallel()

	source := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	for y := 5; y < 15; y++ {
		for x := 5; x < 15; x++ {
			source.Set(x, y, color.NRGBA{B: 200, A: 255})
		}
	}
	var input bytes.Buffer
	require.NoError(t, png.Encode(&input, source))
	content, err := filecontent.New(memory.New(), filecontent.Policy{MaximumConcurrentOperations: 2}, nil)
	require.NoError(t, err)
	revisionID := model.NewFileRevisionID()
	renditions, err := content.NormalizeAndStoreProfilePicture(context.Background(), revisionID, bytes.NewReader(input.Bytes()), int64(input.Len()), time.Unix(1, 0))
	require.NoError(t, err)
	body, err := content.OpenProfilePictureRendition(context.Background(), revisionID, renditions[0].ID)
	require.NoError(t, err)
	decoded, err := jpeg.Decode(body)
	_ = body.Close()
	require.NoError(t, err)
	corner := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA)
	center := color.NRGBAModel.Convert(decoded.At(10, 10)).(color.NRGBA)
	require.GreaterOrEqual(t, min(corner.R, corner.G, corner.B), uint8(245), "transparent corner should be white, got %#v", corner)
	require.Greater(t, center.B, center.R+100, "opaque center should stay blue, got %#v", center)
}
