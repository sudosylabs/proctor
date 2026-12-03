// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettingsDescriptionCoversConfiguration(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("../i18n/en.json")
	require.NoError(t, err)
	var catalog []struct {
		ID          string          `json:"id"`
		Translation json.RawMessage `json:"translation"`
	}
	require.NoError(t, json.Unmarshal(source, &catalog))
	text := make(map[string]string, len(catalog))
	for _, message := range catalog {
		var translation string
		if json.Unmarshal(message.Translation, &translation) == nil {
			text[message.ID] = translation
		}
	}

	descriptions := DescribeSettings()
	require.Len(t, descriptions, len(Categories()))
	paths := map[string]bool{}
	for _, category := range descriptions {
		require.NotEmpty(t, text[category.LabelKey], category.LabelKey)
		require.NotEmpty(t, text[category.HelpKey], category.HelpKey)
		require.Equal(t, category.Category == "FileContent" || category.Category == "Execution" || category.Category == "Tracing" || category.Category == "Metrics" || category.Category == "Localization" || category.Category == "Assistant" || category.Category == "Log" || category.Category == "Mail" || category.Category == "Authentication", category.EditableInDesktop)
		require.False(t, category.TestAvailable)
		for _, field := range category.Fields {
			require.False(t, paths[field.Path], field.Path)
			paths[field.Path] = true
			require.NotEmpty(t, text[field.LabelKey], field.LabelKey)
			require.NotEmpty(t, text[field.HelpKey], field.HelpKey)
			parsed, err := ParseSettingPath(strings.NewReplacer("[]", ".0", ".*", ".example").Replace(field.Path))
			require.NoError(t, err, field.Path)
			require.Equal(t, category.Category, parsed.Category)
		}
	}
	for _, category := range descriptions {
		for _, field := range category.Fields {
			if field.VisibleWhen != nil {
				require.True(t, paths[field.VisibleWhen.Path], field.VisibleWhen.Path)
			}
			for _, destination := range field.DestinationFields {
				require.True(t, paths[destination], destination)
			}
		}
	}
	for field := range configType.Fields() {
		if field.Name != "Version" {
			requireDescribedFields(t, field.Type, field.Name, paths)
		}
	}
}

func requireDescribedFields(t *testing.T, typ reflect.Type, path string, paths map[string]bool) {
	t.Helper()
	if typ.Kind() == reflect.Struct && typ != reflect.TypeFor[Duration]() {
		for field := range typ.Fields() {
			requireDescribedFields(t, field.Type, path+"."+field.Name, paths)
		}
		return
	}
	require.True(t, paths[path], path)
	if typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Struct {
		requireDescribedFields(t, typ.Elem(), path+"[]", paths)
	}
	if typ.Kind() == reflect.Map && typ.Elem().Kind() == reflect.Struct {
		requireDescribedFields(t, typ.Elem(), path+".*", paths)
	}
}

func TestAdministratorNoticeAndAssuranceForSettingsChanges(t *testing.T) {
	before := Default()
	after := before.Clone()
	after.Database.MaxOpenConnections++
	after.Server.TLS.Mode = ServerTLSModeStatic
	after.Authentication.Sessions.IdleTTL.Duration++
	for _, tc := range []struct {
		category Category
		path     string
		notify   bool
	}{
		{"Database", "Database.MaxOpenConnections", false},
		{"Server", "Server.TLS.Mode", true},
		{"Authentication", "Authentication.Sessions.IdleTTL", false},
	} {
		changes, err := tc.category.Changes(before, after, nil)
		require.NoError(t, err)
		require.Len(t, changes, 1)
		require.Equal(t, tc.path, changes[0].Path)
		require.Equal(t, tc.notify, changes[0].NotifyAdministrators, tc.path)
		require.True(t, changes[0].Reauthenticate, tc.path)
	}
}

func TestProviderFormDescribesProtocolAndSecretDestination(t *testing.T) {
	description, ok := Category("Authentication").Description()
	require.True(t, ok)
	fields := make(map[string]SettingDescription)
	for _, field := range description.Fields {
		fields[field.Path] = field
	}
	const prefix = "Authentication.External.Providers[]."
	for _, entry := range []struct{ name, protocol string }{{"BaseURL", "cas"}, {"ValidationPath", "cas"}, {"Issuer", "oidc"}, {"ClientID", "oidc"}, {"UseUserInfo", "oidc"}, {"ClientSecret", "oidc"}, {"Scopes", "oidc"}} {
		field := fields[prefix+entry.name]
		require.Equal(t, &SettingCondition{Path: prefix + "Type", Values: []string{entry.protocol}}, field.VisibleWhen)
		require.Equal(t, SettingsLive, field.Apply)
		require.True(t, field.AffectsExams)
	}
	require.True(t, fields[prefix+"ClientSecret"].Secret)
	require.Equal(t, []string{prefix + "ID", prefix + "Type", prefix + "Issuer"}, fields[prefix+"ClientSecret"].DestinationFields)
}
