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
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"time"

	"github.com/disintegration/imaging"
	_ "golang.org/x/image/webp"

	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/model"
)

const (
	maximumProfilePictureBytes = int64(5 << 20)
	profilePictureJPEGQuality  = 85
)

var profilePictureSizes = [...]int{128, 256, 512}

// NormalizeAndStoreProfilePicture converts one upload into every rendition
// size. A size of -1 means unknown; invalid content fails with
// user.ErrInvalidProfilePicture.
func (c *Content) NormalizeAndStoreProfilePicture(
	ctx context.Context,
	revisionID model.FileRevisionID,
	body io.Reader,
	size int64,
	at time.Time,
) ([]model.FileRendition, error) {
	if c == nil || c.filesystem == nil || !revisionID.IsValid() || body == nil || size == 0 || size < -1 || size > maximumProfilePictureBytes {
		return nil, user.ErrInvalidProfilePicture
	}

	finish, err := c.beginWork(ctx)
	if err != nil {
		return nil, err
	}

	defer finish()
	raw, err := io.ReadAll(io.LimitReader(workReader{ctx: ctx, reader: body}, maximumProfilePictureBytes+1))
	if cancellation := ctx.Err(); cancellation != nil {
		return nil, cancellation
	}
	if err != nil || int64(len(raw)) > maximumProfilePictureBytes || (size >= 0 && int64(len(raw)) != size) {
		return nil, user.ErrInvalidProfilePicture
	}

	configuration, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil ||
		(format != "png" && format != "jpeg" && format != "webp") ||
		configuration.Width <= 0 ||
		configuration.Height <= 0 ||
		configuration.Width > 4096 ||
		configuration.Height > 4096 {
		return nil, user.ErrInvalidProfilePicture
	}

	if format == "jpeg" && checkJPEGScanCount(bytes.NewReader(raw)) != nil {
		return nil, user.ErrInvalidProfilePicture
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}

	imageValue, err := imaging.Decode(bytes.NewReader(raw), imaging.AutoOrientation(true))
	if cancellation := ctx.Err(); cancellation != nil {
		return nil, cancellation
	}

	if err != nil ||
		imageValue.Bounds().Dx() <= 0 ||
		imageValue.Bounds().Dy() <= 0 {
		return nil, user.ErrInvalidProfilePicture
	}

	squareSize := min(imageValue.Bounds().Dx(), imageValue.Bounds().Dy())
	square := imaging.CropCenter(imageValue, squareSize, squareSize)
	renditions := make([]model.FileRendition, 0, len(profilePictureSizes))
	for _, target := range profilePictureSizes {
		if err = ctx.Err(); err != nil {
			return nil, err
		}

		dimension := min(target, squareSize)
		normalized := square
		if dimension < squareSize {
			normalized = imaging.Resize(square, dimension, dimension, imaging.Lanczos)
		}
		if err = ctx.Err(); err != nil {
			return nil, err
		}

		var encoded bytes.Buffer
		if err = jpeg.Encode(&encoded, onWhite(normalized), &jpeg.Options{Quality: profilePictureJPEGQuality}); err != nil {
			_ = c.RemoveProfilePictureRenditions(ctx, revisionID, renditions)
			return nil, err
		}

		if err = ctx.Err(); err != nil {
			return nil, err
		}

		checksum := fmt.Sprintf("%x", sha256.Sum256(encoded.Bytes()))
		rendition, modelErr := model.NewFileRendition(
			model.NewFileRenditionID(),
			revisionID,
			fmt.Sprintf("profile_%d", target),
			"image/jpeg",
			int64(encoded.Len()),
			dimension,
			dimension,
			checksum,
			at,
		)
		if modelErr != nil {
			_ = c.RemoveProfilePictureRenditions(ctx, revisionID, renditions)
			return nil, modelErr
		}

		if err = c.storeRendition(ctx, revisionID, rendition.ID, bytes.NewReader(encoded.Bytes()), int64(encoded.Len())); err != nil {
			_ = c.RemoveProfilePictureRenditions(ctx, revisionID, renditions)
			return nil, err
		}

		renditions = append(renditions, *rendition)
	}

	return renditions, nil
}

// RemoveProfilePictureRenditions removes exactly the listed renditions,
// ignoring ones already gone.
func (c *Content) RemoveProfilePictureRenditions(
	ctx context.Context,
	revisionID model.FileRevisionID,
	renditions []model.FileRendition,
) error {
	ids := make([]model.FileRenditionID, 0, len(renditions))
	for _, rendition := range renditions {
		ids = append(ids, rendition.ID)
	}

	return c.removeRenditions(ctx, revisionID, ids)
}

// onWhite flattens transparency onto white, because JPEG has no alpha and
// would otherwise turn transparent areas black.
func onWhite(source image.Image) image.Image {
	canvas := image.NewRGBA(source.Bounds())
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(canvas, canvas.Bounds(), source, source.Bounds().Min, draw.Over)
	return canvas
}
