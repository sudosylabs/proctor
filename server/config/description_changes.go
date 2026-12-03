// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// SettingChange identifies a changed field and its effects without holding its value.
type SettingChange struct {
	Path                 string `json:"path"`
	Apply                string `json:"apply"`
	LockoutRisk          bool   `json:"lockout_risk"`
	AffectsExams         bool   `json:"affects_exams"`
	Reauthenticate       bool   `json:"reauthenticate"`
	NotifyAdministrators bool   `json:"notify_administrators"`
}

// Changes compares stored settings and includes any explicitly supplied draft secret.
func (c Category) Changes(before, after Config, draft json.RawMessage) ([]SettingChange, error) {
	definition, ok := c.Description()
	if !ok {
		return nil, errSettingPath
	}
	read := func(cfg Config) (any, error) {
		raw, err := c.Document(cfg)
		if err != nil {
			return nil, err
		}
		return decodeDocument(raw)
	}
	old, err := read(before)
	if err != nil {
		return nil, err
	}
	next, err := read(after)
	if err != nil {
		return nil, err
	}
	schema := changeSchema{fields: make(map[string]SettingDescription, len(definition.Fields)), entryMaps: make(map[string]bool)}
	for _, field := range definition.Fields {
		schema.fields[field.Path] = field
		if prefix, _, entries := strings.Cut(field.Path, ".*."); entries {
			schema.entryMaps[prefix] = true
		}
	}
	var submitted draftMember
	if len(draft) != 0 {
		document, err := decodeDocument(draft)
		if err != nil {
			return nil, err
		}
		submitted = draftMember{value: document, present: true}
	}
	changes := []SettingChange{}
	schema.describeChanges(string(c), string(c), old, next, submitted, &changes)
	return changes, nil
}

type draftMember struct {
	value   any
	present bool
}

func (d draftMember) named(name string) draftMember {
	members, _ := d.value.(map[string]any)
	value, exists := members[name]
	return draftMember{value: value, present: exists}
}

func (d draftMember) indexed(index int) draftMember {
	members, _ := d.value.([]any)
	if index < len(members) {
		return draftMember{value: members[index], present: true}
	}
	return draftMember{}
}

func (d draftMember) suppliesSecret() bool {
	if !d.present {
		return false
	}
	switch value := d.value.(type) {
	case []any:
		return len(value) == 0 || slices.ContainsFunc(value, func(member any) bool { return member != SecretMask })
	case map[string]any:
		for _, member := range value {
			if member != SecretMask {
				return true
			}
		}
		return len(value) == 0
	default:
		return value != SecretMask
	}
}

type changeSchema struct {
	fields    map[string]SettingDescription
	entryMaps map[string]bool
}

func (s changeSchema) describeChanges(path, template string, before, after any, draft draftMember, changes *[]SettingChange) {
	if !draft.present && reflect.DeepEqual(before, after) {
		return
	}
	field, known := s.fields[template]
	// A map with declared entry fields, such as Plugins, must compare those
	// fields individually so the response cannot confirm any supplied secret.
	describedEntries := s.entryMaps[template]
	if known && field.Type != "object_list" && !describedEntries {
		if (field.Secret && draft.suppliesSecret()) || !reflect.DeepEqual(before, after) {
			*changes = append(*changes, SettingChange{
				Path: path, LockoutRisk: field.LockoutRisk, Apply: field.Apply, AffectsExams: field.AffectsExams,
				Reauthenticate: field.Reauthenticate, NotifyAdministrators: field.NotifyAdministrators,
			})
		}
		return
	}
	oldList, oldIsList := before.([]any)
	newList, newIsList := after.([]any)
	if oldIsList || newIsList {
		for i := range max(len(oldList), len(newList)) {
			var old, next any
			if i < len(oldList) {
				old = oldList[i]
			}
			if i < len(newList) {
				next = newList[i]
			}
			s.describeChanges(path+"."+strconv.Itoa(i), template+"[]", old, next, draft.indexed(i), changes)
		}
		return
	}
	oldMap, _ := before.(map[string]any)
	newMap, _ := after.(map[string]any)
	names := make(map[string]struct{})
	for name := range oldMap {
		names[name] = struct{}{}
	}
	for name := range newMap {
		names[name] = struct{}{}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		member := name
		if describedEntries {
			member = "*"
		}
		s.describeChanges(path+"."+name, template+"."+member, oldMap[name], newMap[name], draft.named(name), changes)
	}
}
