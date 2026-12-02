// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package cas

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
)

func TestSettingsAreThePluginsToCheck(t *testing.T) {
	t.Parallel()

	valid := testSettings("http://127.0.0.1:8080/cas")
	_, err := valid.build()
	require.NoError(t, err)

	for name, test := range map[string]struct {
		change func(*testProvider)
		want   []string
	}{
		"public HTTP and no email to provision from": {func(p *testProvider) {
			p.Settings.BaseURL = "http://cas.example.edu"
			p.Settings.Claims.Email = ""
		}, []string{"Settings.BaseURL: must be an HTTPS URL", "Settings.Claims.Email: is required when AutoProvision is enabled"}},
		"query in base URL":        {func(p *testProvider) { p.Settings.BaseURL = "https://cas.example.edu/cas?x=1" }, []string{"Settings.BaseURL: must not contain a query or fragment"}},
		"relative validation path": {func(p *testProvider) { p.Settings.ValidationPath = "serviceValidate" }, []string{"Settings.ValidationPath"}},
		"slow and unbounded": {func(p *testProvider) {
			p.Settings.Timeout = config.Duration{}
			p.Settings.MaxResponseBytes = 0
		}, []string{"Settings.Timeout: must be between 1s and 30s", "Settings.MaxResponseBytes"}},
		"unknown subject attribute":                   {func(p *testProvider) { p.Settings.Claims.Subject = "1user" }, []string{"Settings.Claims.Subject"}},
		"organizations without their attribute":       {func(p *testProvider) { p.Settings.Claims.HomeOrganization = "" }, []string{"Settings.Claims.HomeOrganization"}},
		"multi-factor values without their attribute": {func(p *testProvider) { p.Settings.Claims.MultiFactorAttribute = "" }, []string{"Settings.Claims.MultiFactorValues"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider := valid
			provider.Settings.Claims.AllowedHomeOrganizations = append([]string(nil), valid.Settings.Claims.AllowedHomeOrganizations...)
			test.change(&provider)
			_, buildErr := provider.build()
			require.Error(t, buildErr)
			for _, want := range test.want {
				require.Contains(t, buildErr.Error(), want)
			}
		})
	}

	definition := valid.definition()
	definition.Settings = json.RawMessage(`{"BaseURL":"https://cas.example.edu","Unknown":true}`)
	_, err = New(definition)
	require.ErrorContains(t, err, `unknown field "Unknown"`)

	definition = valid.definition()
	definition.Secrets = json.RawMessage(`{"Token":"x"}`)
	_, err = New(definition)
	require.ErrorContains(t, err, "CAS takes no secrets")
}
