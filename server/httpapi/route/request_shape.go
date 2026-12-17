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
	"reflect"
	"slices"
	"strings"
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
// A type with its own UnmarshalJSON owns its shape; the check stops there.
// Optional and the policy documents check their contents by decoding them
// through DecodeJSONObject, which applies these rules again, with paths
// relative to the member. The check decodes such a member itself to report
// those errors under the member's path.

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

// checkJSONShape checks a body decoded into target, a pointer.
func checkJSONShape(data []byte, target reflect.Type) error {
	if target.Kind() == reflect.Pointer {
		target = target.Elem()
	}
	return checkMember(json.RawMessage(data), target, "")
}

func checkShape(value json.RawMessage, goType reflect.Type, path string) error {
	for goType.Kind() == reflect.Pointer {
		goType = goType.Elem()
	}
	if isNull(value) {
		return nil
	}
	if ownsShape(goType) {
		return checkOwnedShape(value, goType, path)
	}
	switch goType.Kind() {
	case reflect.Struct:
		return checkObjectShape(value, goType, path)
	case reflect.Slice, reflect.Array:
		if goType == rawMessageType || goType.Elem().Kind() == reflect.Uint8 {
			return nil
		}
		var elements []json.RawMessage
		if json.Unmarshal(value, &elements) != nil {
			return nil // the decoder reports the type mismatch
		}
		for _, element := range elements {
			if err := checkMember(element, goType.Elem(), path+"[]"); err != nil {
				return err
			}
		}
	case reflect.Map:
		var members map[string]json.RawMessage
		if json.Unmarshal(value, &members) != nil {
			return nil
		}
		for name, member := range members {
			if err := checkMember(member, goType.Elem(), joinPath(path, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkObjectShape(value json.RawMessage, goType reflect.Type, path string) error {
	var members map[string]json.RawMessage
	if json.Unmarshal(value, &members) != nil {
		return nil
	}
	fields := shapeFields(goType, false)
	for name, member := range members {
		field, known := fields[name]
		if !known {
			return &MemberError{Path: joinPath(path, name), Problem: "is not a member"}
		}
		if err := checkMember(member, field.goType, joinPath(path, name)); err != nil {
			return err
		}
	}
	for name, field := range fields {
		if _, present := members[name]; !present && field.required {
			return &MemberError{Path: joinPath(path, name), Problem: "is required"}
		}
	}
	return nil
}

// checkOwnedShape reports a member error from a member that decodes itself
// under the member's path. Any other failure is the decoder's to report.
func checkOwnedShape(value json.RawMessage, goType reflect.Type, path string) error {
	if path == "" {
		return nil // the body itself: its own paths are already complete
	}
	var member *MemberError
	if !errors.As(json.Unmarshal(value, reflect.New(goType).Interface()), &member) {
		return nil
	}
	if member.Path == "" {
		return &MemberError{Path: path, Problem: member.Problem}
	}
	return &MemberError{Path: path + "." + member.Path, Problem: member.Problem}
}

func checkMember(value json.RawMessage, goType reflect.Type, path string) error {
	if isNull(value) {
		if nullable(goType) {
			return nil
		}
		return &MemberError{Path: path, Problem: "must not be null"}
	}
	return checkShape(value, goType, path)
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
	fields := shapeFields(goType, false)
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

func isNull(value json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(value), []byte("null"))
}

func joinPath(path, name string) string {
	if path == "" {
		return name
	}
	return fmt.Sprintf("%s.%s", path, name)
}
