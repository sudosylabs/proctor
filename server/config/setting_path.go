// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// SettingPath identifies a category or a value within it by its JSON keys.
// A literal dot in a map key is escaped as \. and arrays use decimal indexes.
type SettingPath struct {
	Category  Category
	parts     []string
	typ       reflect.Type
	sensitive bool
}

var errSettingPath = errors.New("unknown settings path")

func ParseSettingPath(path string) (SettingPath, error) {
	if len(path) == 0 || len(path) > 1024 {
		return SettingPath{}, errSettingPath
	}
	var parts []string
	var part strings.Builder
	escaped := false
	for _, c := range path {
		switch {
		case escaped:
			if c != '.' && c != '\\' {
				return SettingPath{}, errSettingPath
			}
			part.WriteRune(c)
			escaped = false
		case c == '\\':
			escaped = true
		case c == '.':
			if part.Len() == 0 {
				return SettingPath{}, errSettingPath
			}
			parts = append(parts, part.String())
			part.Reset()
		default:
			part.WriteRune(c)
		}
	}
	if escaped || part.Len() == 0 {
		return SettingPath{}, errSettingPath
	}
	parts = append(parts, part.String())
	category := Category(parts[0])
	field, ok := category.field()
	if !ok {
		return SettingPath{}, errSettingPath
	}
	typ, sensitive := field.Type, false
	for _, name := range parts[1:] {
		switch typ.Kind() {
		case reflect.Struct:
			field, ok := typ.FieldByName(name)
			if !ok || field.Tag.Get("json") != name {
				return SettingPath{}, errSettingPath
			}
			typ, sensitive = field.Type, sensitive || field.Tag.Get("secret") != ""
		case reflect.Map:
			typ = typ.Elem()
		case reflect.Slice:
			if typ == rawMessageType {
				return SettingPath{}, errSettingPath
			}
			if i, err := strconv.Atoi(name); err != nil || i < 0 || strconv.Itoa(i) != name {
				return SettingPath{}, errSettingPath
			}
			typ = typ.Elem()
		default:
			return SettingPath{}, errSettingPath
		}
	}
	return SettingPath{Category: category, parts: parts[1:], typ: typ, sensitive: sensitive || canContainSecrets(typ)}, nil
}

func canContainSecrets(typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Struct:
		for field := range typ.Fields() {
			if field.Tag.Get("secret") != "" || canContainSecrets(field.Type) {
				return true
			}
		}
	case reflect.Map, reflect.Slice:
		return typ != rawMessageType && canContainSecrets(typ.Elem())
	}
	return false
}

// Sensitive reports whether input at the path can contain a secret.
func (p SettingPath) Sensitive() bool { return p.sensitive }

func (p SettingPath) MaskedValue(cfg Config) (json.RawMessage, error) {
	raw, err := p.Category.MaskedDocument(cfg)
	if err != nil {
		return nil, err
	}
	document, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	value, err := settingDocumentValue(document, p.parts)
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func settingDocumentValue(document any, parts []string) (any, error) {
	for _, path := range parts {
		switch value := document.(type) {
		case map[string]any:
			var ok bool
			document, ok = value[path]
			if !ok {
				return nil, errSettingPath
			}
		case []any:
			index, err := strconv.Atoi(path)
			if err != nil || index < 0 || index >= len(value) {
				return nil, errSettingPath
			}
			document = value[index]
		default:
			return nil, errSettingPath
		}
	}
	return document, nil
}

// Replace interprets strings and durations in their native spelling and
// other values as JSON. It never includes an input value in an error.
func (p SettingPath) Replace(cfg *Config, input []byte) error {
	if !utf8.Valid(input) {
		return errors.New("settings input contains invalid UTF-8")
	}
	if p.typ.Kind() == reflect.String || p.typ == reflect.TypeFor[Duration]() {
		input, _ = json.Marshal(string(input))
	}
	value, err := decodeDocument(input)
	if err != nil || containsMask(value) {
		return errors.New("settings value is invalid or masked")
	}
	target := reflect.New(p.typ)
	if (value == nil && p.typ.Kind() != reflect.Map && p.typ.Kind() != reflect.Slice) ||
		json.Unmarshal(input, target.Interface()) != nil {
		return errors.New("settings value has the wrong type")
	}
	categoryRaw, err := p.Category.Document(*cfg)
	if err != nil {
		return err
	}
	document, err := decodeDocument(categoryRaw)
	if err != nil {
		return err
	}
	field, _ := p.Category.field()
	document, err = replaceSettingValue(document, field.Type, p.parts, value)
	if err != nil {
		return err
	}
	updated, err := json.Marshal(document)
	if err != nil {
		return errSettingsDocument
	}
	if !p.sensitive {
		if err := keepSecretDestinations(p.Category, categoryRaw, updated); err != nil {
			return err
		}
	}
	return p.Category.Decode(cfg, updated)
}

func containsMask(value any) bool {
	switch value := value.(type) {
	case string:
		return value == SecretMask
	case []any:
		for _, member := range value {
			if containsMask(member) {
				return true
			}
		}
	case map[string]any:
		for _, member := range value {
			if containsMask(member) {
				return true
			}
		}
	}
	return false
}

func replaceSettingValue(document any, typ reflect.Type, path []string, value any) (any, error) {
	if len(path) == 0 {
		return value, nil
	}
	name := path[0]
	switch typ.Kind() {
	case reflect.Map, reflect.Struct:
		object, ok := document.(map[string]any)
		if !ok {
			object = make(map[string]any)
		}
		var child reflect.Type
		if typ.Kind() == reflect.Map {
			child = typ.Elem()
		} else {
			field, ok := typ.FieldByName(name)
			if !ok {
				return nil, errSettingPath
			}
			child = field.Type
		}
		replaced, err := replaceSettingValue(object[name], child, path[1:], value)
		if err != nil {
			return nil, err
		}
		object[name] = replaced
		return object, nil
	case reflect.Slice:
		array, ok := document.([]any)
		index, err := strconv.Atoi(name)
		if !ok || err != nil || index < 0 || index >= len(array) {
			return nil, errSettingPath
		}
		replaced, err := replaceSettingValue(array[index], typ.Elem(), path[1:], value)
		if err != nil {
			return nil, err
		}
		array[index] = replaced
		return array, nil
	default:
		return nil, errSettingPath
	}
}

func keepSecretDestinations(category Category, before, after json.RawMessage) error {
	previous := make(map[string][]any)
	_, err := category.TransformSecrets(before, func(value any, path []string, destination []any) (any, error) {
		key, _ := json.Marshal(path)
		previous[string(key)] = destination
		return value, nil
	})
	if err != nil {
		return err
	}
	_, err = category.TransformSecrets(after, func(value any, path []string, destination []any) (any, error) {
		key, _ := json.Marshal(path)
		if prior, exists := previous[string(key)]; exists && !reflect.DeepEqual(prior, destination) {
			return nil, errors.New("changing this destination requires supplying its secret again")
		}
		return value, nil
	})
	return err
}
