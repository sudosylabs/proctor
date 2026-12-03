// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package cas

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
)

func TestSettingsValidation(t *testing.T) {
	t.Parallel()

	valid := testSettings("http://127.0.0.1:8080/cas")
	_, err := valid.build()
	require.NoError(t, err)

	for name, test := range map[string]struct {
		change func(*testProvider)
		want   []string
	}{
		"public HTTP and no email to provision from": {func(p *testProvider) {
			p.BaseURL = "http://cas.example.edu"
			p.Claims.Email = ""
		}, []string{"BaseURL: must be an HTTPS URL", "Claims.Email: is required when AutoProvision is enabled"}},
		"query in base URL":        {func(p *testProvider) { p.BaseURL = "https://cas.example.edu/cas?x=1" }, []string{"BaseURL: must not contain a query or fragment"}},
		"relative validation path": {func(p *testProvider) { p.ValidationPath = "serviceValidate" }, []string{"ValidationPath"}},
		"slow and unbounded": {func(p *testProvider) {
			p.Timeout = config.Duration{}
			p.MaxResponseBytes = 0
		}, []string{"Timeout: must be between 1s and 30s", "MaxResponseBytes"}},
		"unknown subject attribute":                   {func(p *testProvider) { p.Claims.Subject = "1user" }, []string{"Claims.Subject"}},
		"organizations without their attribute":       {func(p *testProvider) { p.Claims.HomeOrganization = "" }, []string{"Claims.HomeOrganization"}},
		"multi-factor values without their attribute": {func(p *testProvider) { p.Claims.MultiFactorAttribute = "" }, []string{"Claims.MultiFactorValues"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider := valid
			provider.Claims.AllowedHomeOrganizations = append([]string(nil), valid.Claims.AllowedHomeOrganizations...)
			test.change(&provider)
			_, buildErr := provider.build()
			require.Error(t, buildErr)
			for _, want := range test.want {
				require.Contains(t, buildErr.Error(), want)
			}
		})
	}

}
