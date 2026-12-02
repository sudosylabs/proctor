// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
)

// Category is the JSON name of one top-level configuration section.
type Category string

var configType = reflect.TypeFor[Config]()

// Categories returns all installation-wide categories in declaration order.
func Categories() []Category {
	categories := make([]Category, 0, configType.NumField())
	for field := range configType.Fields() {
		if field.Name != "Version" {
			categories = append(categories, Category(field.Tag.Get("json")))
		}
	}
	return categories
}

// IsValid reports whether this build knows the category.
func (c Category) IsValid() bool {
	_, ok := c.field()
	return ok
}

func (c Category) field() (reflect.StructField, bool) {
	for field := range configType.Fields() {
		if field.Name != "Version" && Category(field.Tag.Get("json")) == c {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

// Document encodes a category for in-process editing. It contains plaintext.
func (c Category) Document(cfg Config) (json.RawMessage, error) {
	field, ok := c.field()
	if !ok {
		return nil, errors.New("unknown settings category")
	}
	value := reflect.ValueOf(cfg).FieldByIndex(field.Index)
	if value.Kind() == reflect.Map && value.IsNil() {
		return json.RawMessage("{}"), nil
	}
	raw, err := json.Marshal(value.Interface())
	if err != nil {
		return nil, errors.New("could not encode settings category")
	}
	return raw, nil
}

// Decode replaces the category in cfg once the entire document decodes.
func (c Category) Decode(cfg *Config, raw json.RawMessage) error {
	field, ok := c.field()
	if !ok {
		return errors.New("unknown settings category")
	}
	raw = bytes.TrimSpace(raw)
	if !json.Valid(raw) || raw[0] != '{' {
		return errors.New("settings category must be a JSON object")
	}
	parsed := reflect.New(field.Type)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(parsed.Interface()); err != nil {
		return errors.New("settings category has unknown fields or invalid types")
	}
	reflect.ValueOf(cfg).Elem().FieldByIndex(field.Index).Set(parsed.Elem())
	return nil
}

// MaskedDocument projects a category for display.
func (c Category) MaskedDocument(cfg Config) (json.RawMessage, error) {
	field, ok := c.field()
	if !ok {
		return nil, errors.New("unknown settings category")
	}
	raw, err := c.Document(cfg)
	if err != nil {
		return nil, err
	}
	return transformSecrets(raw, field.Type, []string{string(c)}, maskSecret(SecretMask))
}

// TransformSecrets maps secret fields in a category document according to
// its declarations, including their path and non-secret destination fields.
func (c Category) TransformSecrets(raw json.RawMessage, transform func(any, []string, []any) (any, error)) (json.RawMessage, error) {
	field, ok := c.field()
	if !ok {
		return nil, errors.New("unknown settings category")
	}
	return transformSecrets(raw, field.Type, []string{string(c)}, transform)
}
