// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package user

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strconv"

	"github.com/sudosylabs/proctor/server/model"
)

// defaultPicturePalette holds background, figure and ground colors. Every
// figure color keeps at least 6.5:1 contrast on its background, and none sits
// on a hue the interface uses for status.
var defaultPicturePalette = [...][3]string{
	{"#E3EEF9", "#1F4E86", "#6E9CD3"}, // blue
	{"#E6EAF6", "#2E3A7A", "#8592D1"}, // indigo
	{"#E6F2E3", "#2D5F2A", "#7DB676"}, // green
	{"#E4EDF0", "#2F4F5C", "#86A6B3"}, // slate
	{"#F7E4EC", "#7F1F4F", "#D9799F"}, // rose
	{"#F2E8F4", "#5E2A6B", "#B98BC4"}, // plum
	{"#ECE9E4", "#3D3A36", "#9C958B"}, // graphite
	{"#EEF0E0", "#4A5A1E", "#A3B26A"}, // moss
}

var (
	defaultPictureAnchors = [...][2]int{{50, 50}, {42, 44}, {58, 44}, {46, 58}}
	defaultPictureMarks   = [...][2]int{{72, 30}, {30, 72}, {72, 70}, {28, 30}}
)

var errInvalidDefaultPictureSeed = errors.New("invalid default profile picture seed")

// DefaultProfilePictureSVG draws the user's default picture from their seed.
// The same seed always gives the same bytes, so the picture is never stored;
// changing this drawing restyles every default picture at once. Every form
// stays inside radius 42 of the 100-unit canvas, so a circular crop never cuts
// one.
func DefaultProfilePictureSVG(seed string) ([]byte, error) {
	if len(seed) != model.ProfilePictureSeedLength {
		return nil, errInvalidDefaultPictureSeed
	}
	raw, err := hex.DecodeString(seed)
	if err != nil {
		return nil, errInvalidDefaultPictureSeed
	}

	// The read order is part of the design: reordering it changes every picture.
	bits := seedBits{bytes: raw}
	colors := defaultPicturePalette[bits.next(8)%len(defaultPicturePalette)]
	background, figure, ground := colors[0], colors[1], colors[2]
	turn := bits.next(2) * 90
	anchor := defaultPictureAnchors[bits.next(8)%len(defaultPictureAnchors)]
	shape := bits.next(8) % 4
	mark := defaultPictureMarks[bits.next(8)%len(defaultPictureMarks)]
	cutMark := bits.next(2) == 0
	field := bits.next(8) % 4

	var out bytes.Buffer
	out.Grow(360)
	out.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><rect width="100" height="100" fill="`)
	out.WriteString(background)
	out.WriteString(`"/><g transform="rotate(`)
	out.WriteString(strconv.Itoa(turn))
	out.WriteString(` 50 50)">`)
	writeDefaultPictureGround(&out, field, ground)
	writeDefaultPictureFigure(&out, shape, anchor[0], anchor[1], figure)
	if cutMark {
		writeCircle(&out, anchor[0], anchor[1], "6", background)
	} else {
		writeCircle(&out, mark[0], mark[1], "6.5", figure)
	}
	out.WriteString(`</g></svg>`)
	return out.Bytes(), nil
}

func writeDefaultPictureGround(out *bytes.Buffer, field int, color string) {
	switch field {
	case 0:
		out.WriteString(`<path d="M0 0H100V100Z" fill="`)
	case 1:
		out.WriteString(`<rect y="58" width="100" height="42" fill="`)
	case 2:
		out.WriteString(`<circle r="62" fill="`)
	default:
		out.WriteString(`<rect x="50" width="50" height="100" fill="`)
	}
	out.WriteString(color)
	out.WriteString(`" fill-opacity="0.55"/>`)
}

func writeDefaultPictureFigure(out *bytes.Buffer, shape, x, y int, color string) {
	n := strconv.Itoa
	switch shape {
	case 0:
		writeCircle(out, x, y, "21", color)
		return
	case 1:
		out.WriteString(`<path d="M` + n(x-22) + " " + n(y+9) + "A22 22 0 0 1 " + n(x+22) + " " + n(y+9) + `Z" fill="`)
	case 2:
		out.WriteString(`<rect x="` + n(x-17) + `" y="` + n(y-17) + `" width="34" height="34" rx="5" fill="`)
	default:
		out.WriteString(`<path d="M` + n(x-19) + " " + n(y+19) + "V" + n(y-19) + "A38 38 0 0 1 " + n(x+19) + " " + n(y+19) + `Z" fill="`)
	}
	out.WriteString(color)
	out.WriteString(`"/>`)
}

func writeCircle(out *bytes.Buffer, x, y int, radius, color string) {
	out.WriteString(`<circle cx="`)
	out.WriteString(strconv.Itoa(x))
	out.WriteString(`" cy="`)
	out.WriteString(strconv.Itoa(y))
	out.WriteString(`" r="`)
	out.WriteString(radius)
	out.WriteString(`" fill="`)
	out.WriteString(color)
	out.WriteString(`"/>`)
}

// seedBits reads a seed most significant bit first, wrapping at the end.
type seedBits struct {
	bytes []byte
	at    int
}

func (b *seedBits) next(width int) int {
	value := 0
	for range width {
		octet := b.bytes[(b.at/8)%len(b.bytes)]
		value = value<<1 | int(octet>>(7-b.at%8)&1)
		b.at++
	}
	return value
}
