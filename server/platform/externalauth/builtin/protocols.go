// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package builtin pairs the core external sign-in adapters with the
// connection checks an administrator can run on a settings draft.
package builtin

import (
	"encoding/json"
	"strings"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/platform/externalauth"
	"github.com/sudosylabs/proctor/server/platform/externalauth/cas"
	"github.com/sudosylabs/proctor/server/platform/externalauth/oidc"
)

// Probe reads a bounded public endpoint using the caller's network policy.
type Probe func(address string, allowRedirect bool) ([]byte, bool)

// Check exposes only the stable check code and outcome.
type Check struct {
	Code   string
	Passed bool
}

type definition struct {
	factory externalauth.Factory
	check   func(config.ExternalAuthenticationProvider, Probe) []Check
}

var protocols = [...]definition{
	{factory: externalauth.Factory{Name: cas.Type, Build: cas.New}, check: checkCAS},
	{factory: externalauth.Factory{Name: oidc.Type, Build: oidc.New}, check: checkOIDC},
}

// Factories returns the constructors for one server's provider registry.
func Factories() []externalauth.Factory {
	factories := make([]externalauth.Factory, len(protocols))
	for i, protocol := range protocols {
		factories[i] = protocol.factory
	}
	return factories
}

// CheckProvider runs the same constructor used during activation. Rejected
// settings still yield their individual failed checks without any request.
func CheckProvider(settings config.ExternalAuthenticationProvider, probe Probe) []Check {
	for _, protocol := range protocols {
		if protocol.factory.Name != settings.Type {
			continue
		}
		if _, err := protocol.factory.Build(settings); err != nil {
			probe = func(string, bool) ([]byte, bool) { return nil, false }
		}
		return protocol.check(settings, probe)
	}
	return []Check{{Code: "settings.check.validation"}}
}

func checkCAS(p config.ExternalAuthenticationProvider, probe Probe) []Check {
	base := strings.TrimRight(p.BaseURL, "/")
	_, login := probe(base+"/login", true)
	_, validation := probe(base+p.ValidationPath, false)
	return []Check{
		{Code: "settings.check.cas_login", Passed: login},
		{Code: "settings.check.cas_validation", Passed: validation},
	}
}

func checkOIDC(p config.ExternalAuthenticationProvider, probe Probe) []Check {
	var discovery struct {
		Issuer string
		JWKS   string `json:"jwks_uri"`
	}
	data, ok := probe(p.Issuer+"/.well-known/openid-configuration", false)
	valid := ok && json.Unmarshal(data, &discovery) == nil && discovery.Issuer == p.Issuer && oidc.ValidEndpoint(discovery.JWKS)
	keysOK := false
	if valid {
		data, ok = probe(discovery.JWKS, false)
		var jwks struct {
			Keys []struct {
				KeyType string `json:"kty"`
			}
		}
		keysOK = ok && json.Unmarshal(data, &jwks) == nil && len(jwks.Keys) > 0
		for _, key := range jwks.Keys {
			if key.KeyType == "" {
				keysOK = false
			}
		}
	}
	return []Check{
		{Code: "settings.check.oidc_discovery", Passed: valid},
		{Code: "settings.check.oidc_jwks", Passed: keysOK},
	}
}
