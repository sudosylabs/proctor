// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sudosylabs/proctor/server/internal/weborigin"
)

// browserRequestPolicy protects unsafe requests, including public ones that
// set cookies before a session or CSRF token exists. Its authority is the
// configured public origin, never Host or proxy headers, which a client or
// proxy can forge.
type browserRequestPolicy struct {
	origin string
}

func newBrowserRequestPolicy(publicURL string) (browserRequestPolicy, error) {
	origin, err := weborigin.FromPublicURL(publicURL)
	if err != nil {
		return browserRequestPolicy{}, err
	}
	return browserRequestPolicy{origin: origin}, nil
}

func (p browserRequestPolicy) allows(request *http.Request) bool {
	// Existing provider callbacks use GET and retain their own one-use state and
	// browser binding. A future cross-site POST protocol needs an explicit design.
	if !RequiresCSRF(request.Method) {
		return true
	}
	if origins, present := request.Header["Origin"]; present {
		if len(origins) != 1 {
			return false
		}
		origin, ok := weborigin.FromHeader(origins[0])
		if !ok || p.origin == "" || origin != p.origin {
			return false
		}
	}
	if sites, present := request.Header["Sec-Fetch-Site"]; present {
		return len(sites) == 1 && (sites[0] == "same-origin" || sites[0] == "none")
	}
	// Native clients omit browser headers. JSON decoding separately rejects
	// simple form/text media types, including requests with no Content-Type.
	return true
}

// RequireJSONMediaType reports an error unless the request declares exactly one
// application/json Content-Type, with at most a UTF-8 charset. An operation
// that reads its body without DecodeJSON calls it, so a simple cross-site form
// cannot reach it.
func RequireJSONMediaType(request *http.Request) error {
	values := request.Header.Values("Content-Type")
	if len(values) != 1 {
		return errors.New("one application/json Content-Type is required")
	}
	// Accept only the small grammar used by JSON clients. Bound whitespace
	// as well as tokens before scanning the header.
	const maximumContentTypeBytes = 128
	raw := values[0]
	if len(raw) > maximumContentTypeBytes || strings.IndexFunc(raw, func(r rune) bool { return r > 127 }) >= 0 {
		return errors.New("application/json Content-Type is required")
	}
	mediaType, parameter, hasParameter := strings.Cut(raw, ";")
	if !strings.EqualFold(strings.Trim(mediaType, " \t"), "application/json") {
		return errors.New("application/json Content-Type is required")
	}
	if hasParameter {
		key, value, found := strings.Cut(parameter, "=")
		value = strings.Trim(value, " \t")
		if !found || !strings.EqualFold(strings.Trim(key, " \t"), "charset") ||
			(!strings.EqualFold(value, "utf-8") && !strings.EqualFold(value, `"utf-8"`)) {
			return errors.New("JSON supports only an optional UTF-8 charset")
		}
	}
	return nil
}
