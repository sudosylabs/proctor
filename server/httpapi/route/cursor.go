// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// DefaultMaximumCursorLength is the encoded length bound a cursor uses unless
// its keyset needs more.
const DefaultMaximumCursorLength = 512

// CursorSpec describes one listing's keyset cursor. Cursors are unversioned:
// Members must be exactly the json members of T, and a "version" member is
// rejected so no cursor can grow a version that only ever holds one value. A
// keyset change simply invalidates outstanding tokens.
//
// Label names the listing in decode errors, MaximumEncodedLength bounds the
// token a client may send, and Validate accepts or refuses a decoded position.
type CursorSpec[T any] struct {
	Label                string
	MaximumEncodedLength int
	Members              []string
	Validate             func(T) error
	scope                string
}

type cursorEnvelope struct {
	Scope    string          `json:"scope"`
	Position json.RawMessage `json:"position"`
}

// BindCursor binds a list cursor to the resource and the original filters.
// The page size may change. The filter values retain their request ordering.
func BindCursor[T any](spec CursorSpec[T], request *http.Request) CursorSpec[T] {
	return BindCursorFilters(spec, request.URL.Path, request.URL.Query())
}

// BindCursorFilters supports lists that normalize filters before querying.
func BindCursorFilters[T any](spec CursorSpec[T], resource string, filters url.Values) CursorSpec[T] {
	query := maps.Clone(filters)
	query.Del("cursor")
	query.Del("limit")
	sum := sha256.Sum256([]byte(spec.Label + "\n" + resource + "\n" + query.Encode()))
	spec.scope = base64.RawURLEncoding.EncodeToString(sum[:])
	return spec
}

// EncodeCursor validates value with spec and returns it as canonical unpadded
// base64url JSON. A failure means the application returned a position the
// listing cannot continue from; callers present it with Unpresentable.
func EncodeCursor[T any](value T, spec CursorSpec[T]) (string, error) {
	if err := validateOpaqueCursorSpec(spec); err != nil {
		return "", err
	}
	if err := spec.Validate(value); err != nil {
		return "", invalidOpaqueCursorError(spec.Label, err)
	}
	encoded, err := marshalCursor(value)
	if err != nil {
		return "", invalidOpaqueCursorError(spec.Label, err)
	}
	if !utf8.Valid(encoded) || len(encoded) == 0 || len(encoded) > base64.RawURLEncoding.DecodedLen(spec.MaximumEncodedLength) {
		return "", invalidOpaqueCursorError(spec.Label, errors.New("encoded document exceeds the safety bound"))
	}
	if scanErr := scanOpaqueCursorJSONObject(encoded, spec.Members); scanErr != nil {
		return "", invalidOpaqueCursorError(spec.Label, scanErr)
	}
	if spec.scope != "" {
		encoded, err = marshalCursor(cursorEnvelope{Scope: spec.scope, Position: encoded})
		if err != nil {
			return "", invalidOpaqueCursorError(spec.Label, err)
		}
	}
	raw := base64.RawURLEncoding.EncodeToString(encoded)
	if len(raw) > spec.MaximumEncodedLength {
		return "", invalidOpaqueCursorError(spec.Label, errors.New("encoded cursor exceeds the safety bound"))
	}
	return raw, nil
}

func marshalCursor(value any) ([]byte, error) {
	var document bytes.Buffer
	encoder := json.NewEncoder(&document)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(document.Bytes(), []byte{'\n'}), nil
}

// DecodeCursor strictly decodes a cursor a client sent: canonical encoding
// within the length bound, exactly the spec's members with no duplicate or
// trailing data, and a position spec.Validate accepts. Callers present a
// failure with InvalidRequest.
func DecodeCursor[T any](raw string, spec CursorSpec[T]) (T, error) {
	var zero T
	if err := validateOpaqueCursorSpec(spec); err != nil {
		return zero, err
	}
	if raw == "" || len(raw) > spec.MaximumEncodedLength {
		return zero, invalidOpaqueCursorError(spec.Label, errors.New("encoded cursor exceeds the safety bound"))
	}

	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil {
		return zero, invalidOpaqueCursorError(spec.Label, err)
	}
	if base64.RawURLEncoding.EncodeToString(decoded) != raw {
		return zero, invalidOpaqueCursorError(spec.Label, errors.New("cursor encoding is not canonical"))
	}
	if len(decoded) == 0 || len(decoded) > base64.RawURLEncoding.DecodedLen(spec.MaximumEncodedLength) || !utf8.Valid(decoded) {
		return zero, invalidOpaqueCursorError(spec.Label, errors.New("decoded cursor is invalid"))
	}
	if spec.scope != "" {
		if err = scanOpaqueCursorJSONObject(decoded, []string{"scope", "position"}); err != nil {
			return zero, invalidOpaqueCursorError(spec.Label, err)
		}
		var enclosing cursorEnvelope
		if err = decodeJSONValue(decoded, &enclosing); err != nil {
			return zero, invalidOpaqueCursorError(spec.Label, err)
		}
		if enclosing.Scope != spec.scope {
			return zero, invalidOpaqueCursorError(spec.Label, errors.New("cursor belongs to another resource or filter selection"))
		}
		decoded = enclosing.Position
	}
	if err = scanOpaqueCursorJSONObject(decoded, spec.Members); err != nil {
		return zero, invalidOpaqueCursorError(spec.Label, err)
	}

	var value T
	if err = decodeJSONValue(decoded, &value); err != nil {
		return zero, invalidOpaqueCursorError(spec.Label, err)
	}

	if err = spec.Validate(value); err != nil {
		return zero, invalidOpaqueCursorError(spec.Label, err)
	}

	return value, nil
}

func validateOpaqueCursorSpec[T any](spec CursorSpec[T]) error {
	if spec.Label == "" ||
		len(spec.Label) > 64 ||
		!utf8.ValidString(spec.Label) ||
		spec.MaximumEncodedLength <= 0 ||
		spec.MaximumEncodedLength > 4096 ||
		len(spec.Members) == 0 ||
		spec.Validate == nil {
		return errors.New("invalid opaque cursor specification")
	}

	seen := make(map[string]struct{}, len(spec.Members))
	for _, member := range spec.Members {
		if member == "" || member == "version" || !utf8.ValidString(member) {
			return errors.New("invalid opaque cursor specification")
		}
		if _, duplicate := seen[member]; duplicate {
			return errors.New("invalid opaque cursor specification")
		}

		seen[member] = struct{}{}
	}

	declared := opaqueCursorJSONMembers(reflect.TypeFor[T]())
	if len(declared) != len(seen) {
		return errors.New("invalid opaque cursor specification")
	}

	for _, member := range declared {
		if _, listed := seen[member]; !listed {
			return errors.New("invalid opaque cursor specification")
		}
	}

	return nil
}

func opaqueCursorJSONMembers(cursorType reflect.Type) []string {
	if cursorType.Kind() != reflect.Struct {
		return nil
	}
	members := make([]string, 0, cursorType.NumField())
	for index := range cursorType.NumField() {
		field := cursorType.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		members = append(members, name)
	}
	return members
}

func invalidOpaqueCursorError(label string, err error) error {
	if err == nil {
		err = errors.New("invalid value")
	}
	return fmt.Errorf("invalid %s cursor: %w", label, err)
}

// scanOpaqueCursorJSONObject enforces the cursor's exact member names,
// including case, before encoding or decoding its typed keyset.
func scanOpaqueCursorJSONObject(data []byte, members []string) error {
	var fields map[string]json.RawMessage
	if err := DecodeJSONObject(data, &fields); err != nil {
		return err
	}
	for member := range fields {
		if !slices.Contains(members, member) {
			return errors.New("cursor contains an unknown member")
		}
	}
	return nil
}
