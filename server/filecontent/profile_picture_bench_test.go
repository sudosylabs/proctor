// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package filecontent

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/vfs/memory"
	"github.com/sudosylabs/proctor/server/model"
)

func BenchmarkNormalizeAndStoreProfilePicture512(b *testing.B) {
	input := benchmarkContentPNG512(b)
	content, err := New(memory.New(), Policy{MaximumConcurrentOperations: 2}, nil)
	require.NoError(b, err)
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(input)))
	for b.Loop() {
		revisionID := model.NewFileRevisionID()
		renditions, err := content.NormalizeAndStoreProfilePicture(ctx, revisionID, bytes.NewReader(input), int64(len(input)), time.Unix(1, 0))
		require.NoError(b, err)
		b.StopTimer()
		require.NoError(b, content.RemoveProfilePictureRenditions(ctx, revisionID, renditions))
		b.StartTimer()
	}
}

func benchmarkContentPNG512(b *testing.B) []byte {
	b.Helper()
	source := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			source.SetNRGBA(x, y, color.NRGBA{R: byte(x & 0xff), G: byte(y & 0xff), B: byte((x ^ y) & 0xff), A: 255})
		}
	}
	var encoded bytes.Buffer
	require.NoError(b, png.Encode(&encoded, source))
	return encoded.Bytes()
}
