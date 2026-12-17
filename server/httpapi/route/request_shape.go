// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// A request body must match its Go type exactly, as the OpenAPI document
// derived from that type describes it. encoding/json is looser: it decodes a
// missing member, or a null into anything but a pointer, as the zero value,
// and matches member names regardless of case. A PUT that forgot a member
// would then erase what it held, and a "Notes" member would write notes.
//
// The rules, which the OpenAPI agreement test reads through RequestMembers,
// are:
//   - a member is required unless its tag has omitempty, its type is a
//     pointer or Optional, or it is promoted from an embedded pointer;
//   - null is allowed only for a pointer, an interface, an Optional or a
//     json.RawMessage, whose handler sees the null;
//   - member names match their tags exactly.
//
// A type with its own UnmarshalJSON owns its contents: the walk still checks
// its syntax and duplicates, and refuses null unless the type allows it, but
// applies no member rules inside it. Optional and the policy documents check
// their contents by decoding them through DecodeJSONObject, which applies
// these rules again, with paths relative to the member. The walk decodes such
// a member itself to report those errors under the member's path, so an owned
// member is read more than once: the walk is one pass over everything else.

// MemberError names the member a request body got wrong.
type MemberError struct {
	// Path is the member's dotted path, with [] for an array element.
	Path    string
	Problem string
}

func (e *MemberError) Error() string {
	if e.Path == "" {
		return "request body " + e.Problem
	}
	return e.Path + " " + e.Problem
}

var (
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	rawMessageType      = reflect.TypeFor[json.RawMessage]()
	optionalPackage     = reflect.TypeFor[Optional[string]]().PkgPath()
)

// checkJSONBody walks a body once, token by token, beside the type it will
// decode into: target, a pointer. Besides the rules above, it refuses what
// encoding/json would silently resolve anywhere in the body, owned shapes
// included: a duplicate member, of which the decoder keeps the last, and
// nesting deeper than the decoder allows. A value whose JSON type does not
// match its Go type is left for the decoder to report.
func checkJSONBody(data []byte, target reflect.Type) error {
	walk := bodyWalk{data: data, tokens: json.NewDecoder(bytes.NewReader(data))}
	walk.tokens.UseNumber()
	if err := walk.value(target.Elem(), "", 0); err != nil {
		return err
	}
	if _, err := walk.tokens.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return err
	}
	return nil
}

type bodyWalk struct {
	data   []byte
	tokens *json.Decoder
}

// value walks one value. goType is nil inside a value whose Go type sets no
// rules: an owned shape, an interface or a JSON type the decoder will refuse.
func (w *bodyWalk) value(goType reflect.Type, path string, depth int) error {
	start := w.tokens.InputOffset()
	token, err := w.tokens.Token()
	if err != nil {
		return err
	}
	if token == nil {
		if goType != nil && !nullable(goType) {
			return &MemberError{Path: path, Problem: "must not be null"}
		}
		return nil
	}
	for goType != nil && goType.Kind() == reflect.Pointer {
		goType = goType.Elem()
	}
	owned := goType != nil && ownsShape(goType)
	if delim, container := token.(json.Delim); container {
		// Match encoding/json's nesting limit before recursing on a container.
		if depth == 10_000 {
			return errors.New("JSON nesting limit exceeded")
		}
		rules := goType
		if owned {
			rules = nil
		}
		if err = w.container(delim, rules, path, depth); err != nil {
			return err
		}
	}
	if owned {
		return checkOwnedShape(w.data[start:w.tokens.InputOffset()], goType, path)
	}
	return nil
}

func (w *bodyWalk) container(delim json.Delim, goType reflect.Type, path string, depth int) error {
	if delim == '[' {
		var element reflect.Type
		if goType != nil && (goType.Kind() == reflect.Slice || goType.Kind() == reflect.Array) {
			element = goType.Elem()
		}
		for w.tokens.More() {
			if err := w.value(element, path+"[]", depth+1); err != nil {
				return err
			}
		}
		_, err := w.tokens.Token()
		return err
	}

	var fields map[string]shapeField
	var mapValue reflect.Type
	switch {
	case goType == nil:
	case goType.Kind() == reflect.Struct:
		fields = requestFields(goType)
	case goType.Kind() == reflect.Map:
		mapValue = goType.Elem()
	default:
		goType = nil
	}
	seen := make(map[string]struct{})
	for w.tokens.More() {
		token, err := w.tokens.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok {
			return errors.New("JSON object member name is invalid")
		}
		if _, duplicate := seen[name]; duplicate {
			return errors.New("JSON object contains a duplicate member")
		}
		seen[name] = struct{}{}

		memberType := mapValue
		if fields != nil {
			field, known := fields[name]
			if !known {
				return &MemberError{Path: joinPath(path, name), Problem: "is not a member"}
			}
			memberType = field.goType
		}
		if err = w.value(memberType, joinPath(path, name), depth+1); err != nil {
			return err
		}
	}
	for name, field := range fields {
		if _, present := seen[name]; !present && field.required {
			return &MemberError{Path: joinPath(path, name), Problem: "is required"}
		}
	}
	_, err := w.tokens.Token()
	return err
}

// checkOwnedShape reports a member error from a member that decodes itself
// under the member's path. Any other failure is the decoder's to report.
func checkOwnedShape(value []byte, goType reflect.Type, path string) error {
	if path == "" {
		return nil // the body itself: its own paths are already complete
	}
	// value starts where the previous token ended, before the separator.
	value = bytes.TrimLeft(value, " \t\r\n:,")
	var member *MemberError
	if !errors.As(json.Unmarshal(value, reflect.New(goType).Interface()), &member) {
		return nil
	}
	if member.Path == "" {
		return &MemberError{Path: path, Problem: member.Problem}
	}
	if strings.HasPrefix(member.Path, "[]") {
		return &MemberError{Path: path + member.Path, Problem: member.Problem}
	}
	return &MemberError{Path: path + "." + member.Path, Problem: member.Problem}
}

// RequestMember is one member a request body of a struct type accepts, as
// DecodeJSON enforces it. The OpenAPI agreement test derives the document's
// request members and required lists from RequestMembers, so the published
// contract and the decoder share this one definition.
type RequestMember struct {
	Name     string
	Type     reflect.Type
	Required bool
}

// RequestMembers lists the members a request body of goType accepts, in name
// order. goType is a struct, or a pointer to one.
func RequestMembers(goType reflect.Type) []RequestMember {
	for goType.Kind() == reflect.Pointer {
		goType = goType.Elem()
	}
	fields := requestFields(goType)
	members := make([]RequestMember, 0, len(fields))
	for name, field := range fields {
		members = append(members, RequestMember{Name: name, Type: field.goType, Required: field.required})
	}
	slices.SortFunc(members, func(a, b RequestMember) int { return strings.Compare(a.Name, b.Name) })
	return members
}

type shapeField struct {
	goType   reflect.Type
	required bool
}

// fieldsByType caches requestFields: a body checks one table per object, and
// an array of a thousand objects would otherwise rebuild it a thousand times.
var fieldsByType sync.Map // reflect.Type -> map[string]shapeField

// requestFields returns the members a struct accepts. The map is shared:
// never modify it.
func requestFields(goType reflect.Type) map[string]shapeField {
	if fields, ok := fieldsByType.Load(goType); ok {
		return fields.(map[string]shapeField)
	}
	fields, _ := fieldsByType.LoadOrStore(goType, shapeFields(goType, false))
	return fields.(map[string]shapeField)
}

// shapeFields lists a struct's JSON members as encoding/json resolves them,
// promoting the members of an untagged embedded struct.
func shapeFields(goType reflect.Type, viaPointer bool) map[string]shapeField {
	fields := make(map[string]shapeField, goType.NumField())
	for field := range goType.Fields() {
		tag := field.Tag.Get("json")
		name, options, _ := strings.Cut(tag, ",")
		if name == "-" && options == "" {
			continue
		}
		if field.Anonymous && name == "" {
			embedded, pointer := field.Type, false
			if embedded.Kind() == reflect.Pointer {
				embedded, pointer = embedded.Elem(), true
			}
			if embedded.Kind() == reflect.Struct && !ownsShape(embedded) {
				for promoted, member := range shapeFields(embedded, viaPointer || pointer) {
					if _, shadowed := fields[promoted]; !shadowed {
						fields[promoted] = member
					}
				}
				continue
			}
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		fields[name] = shapeField{
			goType: field.Type,
			required: !viaPointer && !presenceAware(field.Type) &&
				!strings.Contains(","+options+",", ",omitempty,"),
		}
	}
	return fields
}

func presenceAware(goType reflect.Type) bool {
	return goType.Kind() == reflect.Pointer || isOptional(goType)
}

func nullable(goType reflect.Type) bool {
	return presenceAware(goType) || goType.Kind() == reflect.Interface || goType == rawMessageType
}

func isOptional(goType reflect.Type) bool {
	return goType.PkgPath() == optionalPackage && strings.HasPrefix(goType.Name(), "Optional[")
}

func ownsShape(goType reflect.Type) bool {
	return goType.Implements(jsonUnmarshalerType) || reflect.PointerTo(goType).Implements(jsonUnmarshalerType)
}

func joinPath(path, name string) string {
	if path == "" {
		return name
	}
	return fmt.Sprintf("%s.%s", path, name)
}
