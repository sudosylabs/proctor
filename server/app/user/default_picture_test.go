// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package user

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDefaultProfilePictureSVGMatchesTheApprovedDrawing(t *testing.T) {
	// The seeds are sha256("user-N"); the bodies come from the reference
	// drawing the owner approved.
	golden := []struct {
		seed, sha256, svg string
	}{
		{
			seed:   "7fad6a4d0041a9375e2ef646ad05bae1e67f204792f921e6bf39f1de369192ad",
			sha256: "6cb907f431c716ccc89e9b108c41d7c9502d365ad58f9b716e438a835243ba2e",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><rect width="100" height="100" fill="#EEF0E0"/><g transform="rotate(180 50 50)"><path d="M0 0H100V100Z" fill="#A3B26A" fill-opacity="0.55"/><path d="M20 53A22 22 0 0 1 64 53Z" fill="#4A5A1E"/><circle cx="42" cy="44" r="6" fill="#EEF0E0"/></g></svg>`,
		},
		{
			seed:   "c6c289e49e9c05b2145860387b73bcb18df43fb09a1e4a4a9713c76c88bb541b",
			sha256: "77376d04aa26b836cb9866b354209a4cb8c181fbce62b115379ac851cb5f0f9a",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><rect width="100" height="100" fill="#ECE9E4"/><g transform="rotate(270 50 50)"><rect y="58" width="100" height="42" fill="#9C958B" fill-opacity="0.55"/><path d="M39 63V25A38 38 0 0 1 77 63Z" fill="#3D3A36"/><circle cx="72" cy="70" r="6.5" fill="#3D3A36"/></g></svg>`,
		},
		{
			seed:   "d92b69cfb82cecab45c753f56002b2c0e6d01f132fe39f2c878858dc9528e10b",
			sha256: "c28e81fcad14ed0e258beb6badcdce7142591ab440334914c275883507c8f087",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><rect width="100" height="100" fill="#E6EAF6"/><g transform="rotate(0 50 50)"><circle r="62" fill="#8592D1" fill-opacity="0.55"/><path d="M23 63V25A38 38 0 0 1 61 63Z" fill="#2E3A7A"/><circle cx="72" cy="70" r="6.5" fill="#2E3A7A"/></g></svg>`,
		},
		{
			seed:   "92303aa084836e18e31fc3165e4301ae12861ea528645ca98123ba828e2195ed",
			sha256: "397d8985228c01734eff8e238e5cb06c134916907701de6c302f08286c93f5b4",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><rect width="100" height="100" fill="#E6F2E3"/><g transform="rotate(0 50 50)"><path d="M0 0H100V100Z" fill="#7DB676" fill-opacity="0.55"/><rect x="33" y="33" width="34" height="34" rx="5" fill="#2D5F2A"/><circle cx="50" cy="50" r="6" fill="#E6F2E3"/></g></svg>`,
		},
	}
	for _, want := range golden {
		got, err := DefaultProfilePictureSVG(want.seed)
		require.NoError(t, err)
		require.Equal(t, want.svg, string(got))
		digest := sha256.Sum256(got)
		require.Equal(t, want.sha256, hex.EncodeToString(digest[:]))
	}
}

func TestDefaultProfilePictureSVGIsStableWellFormedAndInert(t *testing.T) {
	for i := range 1000 {
		digest := sha256.Sum256([]byte(fmt.Sprintf("seed-%d", i)))
		seed := hex.EncodeToString(digest[:])

		first, err := DefaultProfilePictureSVG(seed)
		require.NoError(t, err)
		second, err := DefaultProfilePictureSVG(seed)
		require.NoError(t, err)
		require.Equal(t, first, second)

		decoder := xml.NewDecoder(bytes.NewReader(first))
		for {
			token, err := decoder.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			require.NoError(t, err)
			if start, ok := token.(xml.StartElement); ok {
				require.Contains(t, []string{"svg", "rect", "g", "path", "circle"}, start.Name.Local)
				for _, attribute := range start.Attr {
					require.False(t, strings.HasPrefix(strings.ToLower(attribute.Name.Local), "on"), attribute.Name.Local)
					require.NotContains(t, strings.ToLower(attribute.Name.Local), "href")
				}
			}
		}
	}
}

func TestDefaultProfilePictureSVGRejectsInvalidSeeds(t *testing.T) {
	for _, seed := range []string{"", "abc", strings.Repeat("z", 64), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		_, err := DefaultProfilePictureSVG(seed)
		require.Error(t, err, seed)
	}
}
