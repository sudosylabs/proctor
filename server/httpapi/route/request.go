// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/api4/user.go login/logout handlers,
// its session-authenticated boundary, and browser session-cookie behavior.
// Proctor keeps explicit catalog classification and an immutable request
// principal without Mattermost's product-specific handler context.

package route

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
)

// DecodeJSON reads one application/json body and rejects unknown or duplicate
// members, and members missing, null or misnamed for target's type (see
// checkJSONShape). The kernel has already bounded the body for this endpoint.
func DecodeJSON(request *http.Request, target any) error {
	if err := RequireJSONMediaType(request); err != nil {
		return err
	}
	if request.Body == nil {
		return errors.New("request body is required")
	}
	data, err := io.ReadAll(request.Body)
	if err != nil {
		return err
	}
	return decodeJSONValue(data, target)
}

// DecodeJSONObject decodes an already bounded JSON object, such as a
// multipart metadata or manifest field.
func DecodeJSONObject(data []byte, target any) error {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return errors.New("expected a JSON object")
	}
	return decodeJSONValue(data, target)
}

func decodeJSONValue(data []byte, target any) error {
	// encoding/json would replace invalid UTF-8 with U+FFFD and decode text
	// the client never sent.
	if !utf8.Valid(data) {
		return errors.New("request body must be valid UTF-8")
	}
	tokens := json.NewDecoder(bytes.NewReader(data))
	tokens.UseNumber()
	if err := checkJSONMembers(tokens, 0); err != nil {
		return err
	}
	if _, err := tokens.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return err
	}
	if err := checkJSONShape(data, reflect.TypeOf(target)); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func checkJSONMembers(decoder *json.Decoder, depth int) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}

	// Match encoding/json's nesting limit before recursing on a container.
	if depth == 10_000 {
		return errors.New("JSON nesting limit exceeded")
	}
	var keys map[string]struct{}
	if token == json.Delim('{') {
		keys = make(map[string]struct{})
	}
	for decoder.More() {
		if keys != nil {
			member, memberErr := decoder.Token()
			if memberErr != nil {
				return memberErr
			}
			key, ok := member.(string)
			if !ok {
				return errors.New("JSON object member name is invalid")
			}
			if _, duplicate := keys[key]; duplicate {
				return errors.New("JSON object contains a duplicate member")
			}
			keys[key] = struct{}{}
		}
		if err = checkJSONMembers(decoder, depth+1); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

// Request is what an operation receives, after every kernel check passed.
type Request struct {
	// Context carries cancellation and deadlines only; identity travels in
	// Invocation.
	Context context.Context
	// Principal is zero on a public route.
	Principal model.Principal
	// Metadata is the request ID, client address and user agent that audit
	// records.
	Metadata model.RequestMetadata
	// Params are the path variables; read identifiers through PathID.
	Params Params
	HTTP   *http.Request
	// IdempotencyKey is the validated Idempotency-Key header, or "" when the
	// request carried none.
	IdempotencyKey string
}

// Invocation returns the call context for a use case; its principal is zero on
// a public route.
func (r Request) Invocation() invocation.Invocation {
	return invocation.New(r.Principal, r.Metadata)
}

// DecodeJSON strictly decodes the body into target and returns request.invalid
// on any failure.
func (r Request) DecodeJSON(target any) error {
	if err := DecodeJSON(r.HTTP, target); err != nil {
		return InvalidRequest(err)
	}
	return nil
}

// QueryValue returns the named query parameter's first value without
// surrounding whitespace, or "" when the request does not carry it.
func (r Request) QueryValue(name string) string {
	return strings.TrimSpace(r.HTTP.URL.Query().Get(name))
}

// QueryLimit returns the page size, defaulted and bounded like Page.
func (r Request) QueryLimit() (int, error) {
	page, err := r.Page()
	return page.Limit, err
}
