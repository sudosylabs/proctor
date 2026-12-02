// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
)

// SettingChange describes a changed field without keeping either value.
// SettingChange identifies a changed field and its effects without holding its value.
type SettingChange struct {
	Path                 string `json:"path"`
	Apply                string `json:"apply"`
	AffectsExams         bool   `json:"affects_exams"`
	Reauthenticate       bool   `json:"reauthenticate"`
	NotifyAdministrators bool   `json:"notify_administrators"`
}

func (c Category) Changes(before, after Config) ([]SettingChange, error) {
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
	fields := make(map[string]SettingDescription, len(definition.Fields))
	for _, field := range definition.Fields {
		fields[field.Path] = field
	}
	changes := []SettingChange{}
	describeChanges(fields, string(c), string(c), old, next, &changes)
	return changes, nil
}

func describeChanges(fields map[string]SettingDescription, path, template string, before, after any, changes *[]SettingChange) {
	if reflect.DeepEqual(before, after) {
		return
	}
	field, known := fields[template]
	if known && field.Type != "object_list" {
		*changes = append(*changes, SettingChange{
			Path: path, Apply: field.Apply, AffectsExams: field.AffectsExams,
			Reauthenticate: field.Reauthenticate, NotifyAdministrators: field.NotifyAdministrators,
		})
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
			describeChanges(fields, path+"."+strconv.Itoa(i), template+"[]", old, next, changes)
		}
		return
	}
	oldMap, _ := before.(map[string]any)
	newMap, _ := after.(map[string]any)
	names := make(map[string]struct{}, len(oldMap)+len(newMap))
	for name := range oldMap {
		names[name] = struct{}{}
	}
	for name := range newMap {
		names[name] = struct{}{}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		describeChanges(fields, path+"."+name, template+"."+name, oldMap[name], newMap[name], changes)
	}
}
