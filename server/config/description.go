// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"reflect"
	"slices"
	"strings"
	"unicode"
)

// SettingsDescription describes a single category.
type SettingsDescription struct {
	Category          Category             `json:"category"`
	LabelKey          string               `json:"label_key"`
	HelpKey           string               `json:"help_key"`
	Permission        string               `json:"permission"`
	EditableInDesktop bool                 `json:"editable_in_desktop"`
	TestAvailable     bool                 `json:"test_available"`
	Fields            []SettingDescription `json:"fields"`
}

// SettingDescription describes a field, including its type and change effects.
type SettingDescription struct {
	Path                 string            `json:"path"`
	Type                 string            `json:"type"`
	LabelKey             string            `json:"label_key"`
	HelpKey              string            `json:"help_key"`
	Limits               SettingLimits     `json:"limits"`
	VisibleWhen          *SettingCondition `json:"visible_when,omitempty"`
	Secret               bool              `json:"secret"`
	DestinationFields    []string          `json:"destination_fields,omitempty"`
	Apply                string            `json:"apply"`
	LockoutRisk          bool              `json:"lockout_risk"`
	AffectsExams         bool              `json:"affects_exams"`
	EnablesFeature       bool              `json:"enables_feature"`
	Reauthenticate       bool              `json:"reauthenticate"`
	NotifyAdministrators bool              `json:"notify_administrators"`
}

// SettingLimits contains the applicable validation bounds and allowed values.
type SettingLimits struct {
	Minimum         *float64 `json:"minimum,omitempty"`
	Maximum         *float64 `json:"maximum,omitempty"`
	MaximumLength   int      `json:"maximum_length,omitempty"`
	MinimumDuration string   `json:"minimum_duration,omitempty"`
	MaximumDuration string   `json:"maximum_duration,omitempty"`
	AllowedValues   []string `json:"allowed_values,omitempty"`
	Format          string   `json:"format,omitempty"`
}

// SettingCondition describes when a client should show the field.
type SettingCondition struct {
	Path   string   `json:"path"`
	Values []string `json:"values"`
}

const (
	SettingsLive    = "live"
	SettingsRestart = "restart"
)

// DescribeSettings describes the installation-wide configuration value contract.
// Array element fields use [] and map entries use .* in a path.
func DescribeSettings() []SettingsDescription {
	out := make([]SettingsDescription, 0, len(Categories()))
	for _, category := range Categories() {
		description, _ := category.Description()
		out = append(out, description)
	}
	return out
}

func isLiveCategory(category Category) bool {
	switch category {
	case "FileContent", "Execution", "Assistant", "Authentication", "Localization", "Log", "Mail", "Metrics", "Tracing":
		return true
	default:
		return false
	}
}

// Description returns the schema for a recognized category.
func (c Category) Description() (SettingsDescription, bool) {
	field, exists := c.field()
	if !exists {
		return SettingsDescription{}, false
	}
	key := "settings.schema.categories." + settingSnakeCase(string(c))
	result := SettingsDescription{
		Category: c, LabelKey: key + ".label", HelpKey: key + ".help",
		Permission: c.ManagePermission(), EditableInDesktop: true,
	}
	if field.Type.Kind() == reflect.Struct {
		result.Fields = describeChildren(field.Type, string(c))
	} else {
		result.Fields = describeSetting(field, string(c))
	}
	return result, true
}

// ManagePermission names the action that permits changes to this category.
func (c Category) ManagePermission() string {
	name := settingSnakeCase(string(c))
	if c == "VFS" {
		name = "file_storage"
	}
	return name + "_settings.manage"
}

func describeChildren(typ reflect.Type, parent string) []SettingDescription {
	var out []SettingDescription
	for field := range typ.Fields() {
		out = append(out, describeSetting(field, parent+"."+field.Tag.Get("json"))...)
	}
	return out
}

func describeSetting(field reflect.StructField, path string) []SettingDescription {
	typ := field.Type
	if typ.Kind() == reflect.Struct && typ != reflect.TypeFor[Duration]() {
		return describeChildren(typ, path)
	}
	key := settingsFieldTextKey(path)
	definition := settingDefinitions[path]
	kind := settingsFieldType(typ)
	if len(definition.Limits.AllowedValues) != 0 {
		kind = "enum"
	}
	secret := field.Tag.Get("secret")
	apply := SettingsRestart
	category, _, _ := strings.Cut(path, ".")
	if isLiveCategory(Category(category)) {
		apply = SettingsLive
	}
	notify := settingsAffectsAdministration(path)
	helpKey := key + ".help"
	// A field whose label says everything, such as a timeout, carries no help.
	if field.Tag.Get("help") == "-" {
		helpKey = ""
	}
	description := SettingDescription{
		Path: path, Type: kind, LabelKey: key + ".label", HelpKey: helpKey,
		Limits: definition.Limits, VisibleWhen: definition.VisibleWhen, Secret: secret != "",
		Apply: apply,
		AffectsExams: category == "Execution" || category == "Assistant" || apply == SettingsRestart ||
			withinSetting(path, "Authentication.External.Providers") || isSessionLifetime(path),
		LockoutRisk:          path == "Server.ListenAddress" || path == "Server.PublicURL" || withinSetting(path, "Server.TLS"),
		EnablesFeature:       enablesFeature(path),
		Reauthenticate:       apply == SettingsRestart || secret != "" || notify || settingsNeedsStrongSession(path),
		NotifyAdministrators: notify,
	}
	if secret != "" && secret != "-" {
		parent := path[:strings.LastIndex(path, ".")+1]
		for name := range strings.SplitSeq(secret, ",") {
			description.DestinationFields = append(description.DestinationFields, parent+name)
		}
	}

	if path == "Mail.SMTP.Password" {
		description.DestinationFields = append(description.DestinationFields, "Mail.SMTP.ServerName")
	}
	out := []SettingDescription{description}
	if kind == "object_list" {
		out = append(out, describeChildren(typ.Elem(), path+"[]")...)
	}
	if typ.Kind() == reflect.Map && typ.Elem().Kind() == reflect.Struct {
		out = append(out, describeChildren(typ.Elem(), path+".*")...)
	}
	return out
}

func settingsFieldType(typ reflect.Type) string {
	switch {
	case typ == reflect.TypeFor[Duration]():
		return "duration"
	case typ == rawMessageType || typ.Kind() == reflect.Map:
		return "map"
	case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Struct:
		return "object_list"
	case typ.Kind() == reflect.Slice:
		return "string_list"
	case typ.Kind() == reflect.Bool:
		return "boolean"
	case typ.Kind() == reflect.String:
		return "string"
	case typ.Kind() == reflect.Float64:
		return "number"
	default:
		return "integer"
	}
}

func settingsFieldTextKey(path string) string {
	parts := strings.Split(strings.ReplaceAll(path, "[]", ""), ".")
	for i, part := range parts {
		if part == "*" {
			parts[i] = "entry"
		} else {
			parts[i] = settingSnakeCase(part)
		}
	}
	return "settings.schema.fields." + strings.Join(parts, ".")
}

func settingSnakeCase(value string) string {
	var result strings.Builder
	letters := []rune(value)
	for i, letter := range letters {
		if i > 0 && unicode.IsUpper(letter) &&
			(unicode.IsLower(letters[i-1]) || (i+1 < len(letters) && unicode.IsLower(letters[i+1]))) {
			result.WriteByte('_')
		}
		result.WriteRune(unicode.ToLower(letter))
	}
	return result.String()
}

func withinSetting(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+".") || strings.HasPrefix(path, prefix+"[]")
}

func settingsAffectsAdministration(path string) bool {
	return slices.ContainsFunc([]string{
		"Authentication.External", "Authentication.MFA", "Authentication.Bootstrap.Secret",
		"Server.ListenAddress", "Server.PublicURL", "Server.TrustedProxies", "Server.TLS", "Cluster", "VFS",
	}, func(prefix string) bool { return withinSetting(path, prefix) })
}

func enablesFeature(path string) bool {
	switch path {
	case "Mail.Enabled", "Metrics.Enabled", "Tracing.Enabled", "Execution.Enabled", "Assistant.Enabled", "Authentication.External.Providers[].Enabled":
		return true
	default:
		return false
	}
}

// EnabledFeatures keys provider switches by provider ID so list reordering
// cannot hide a new activation or require a redundant test.
func (c Category) EnabledFeatures(cfg Config) map[string]bool {
	enabled := make(map[string]bool)
	if c == "Authentication" {
		for _, provider := range cfg.Authentication.External.Providers {
			if provider.Enabled {
				enabled[provider.ID] = true
			}
		}
		return enabled
	}
	if enablesFeature(string(c) + ".Enabled") {
		field, _ := c.field()
		if reflect.ValueOf(cfg).FieldByIndex(field.Index).FieldByName("Enabled").Bool() {
			enabled[string(c)] = true
		}
	}
	return enabled
}

func settingsNeedsStrongSession(path string) bool {
	return slices.ContainsFunc([]string{
		"Authentication",
		"Database", "Cache", "FileContent", "Execution.Hosts",
		"Mail.Backend", "Mail.SMTP", "Metrics.ListenAddress", "Metrics.TLS",
		"Tracing.EndpointURL", "Assistant.Providers[].BaseURL",
		"Log.Targets[].File", "Log.Targets[].Type",
	}, func(prefix string) bool { return withinSetting(path, prefix) })
}

func isSessionLifetime(path string) bool {
	switch path {
	case "Authentication.Sessions.AccessTTL", "Authentication.Sessions.RefreshTTL", "Authentication.Sessions.IdleTTL", "Authentication.Sessions.AbsoluteTTL":
		return true
	default:
		return false
	}
}
