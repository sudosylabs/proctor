// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

const (
	// ExternalProtocolCAS and ExternalProtocolOIDC are the persisted protocol names.
	ExternalProtocolCAS  = "cas"
	ExternalProtocolOIDC = "oidc"
)

// The configuration layer can validate and describe a protocol even when no
// server is running. Network clients and probes belong to the adapters.
type externalProtocol struct {
	name                      string
	validate                  func(ExternalAuthenticationProvider) error
	unsupportedClientAuthCode string
}

var externalProtocols = [...]externalProtocol{
	{name: ExternalProtocolCAS, validate: ExternalAuthenticationProvider.ValidateCAS, unsupportedClientAuthCode: "cas_client_secret"},
	{name: ExternalProtocolOIDC, validate: ExternalAuthenticationProvider.ValidateOIDC},
}

// ExternalProtocolNames returns the supported protocol types in settings order.
func ExternalProtocolNames() []string {
	names := make([]string, len(externalProtocols))
	for i, protocol := range externalProtocols {
		names[i] = protocol.name
	}
	return names
}

func externalProtocolFor(name string) (externalProtocol, bool) {
	for _, protocol := range externalProtocols {
		if protocol.name == name {
			return protocol, true
		}
	}
	return externalProtocol{}, false
}

// ValidateProtocol applies the settings validator for a specific adapter.
// Configuration errors never include a supplied URL or credential.
func (s ExternalAuthenticationProvider) ValidateProtocol(expected string) error {
	protocol, ok := externalProtocolFor(expected)
	if !ok || s.Type != expected {
		return fmt.Errorf("unexpected external authentication protocol")
	}
	if protocol.unsupportedClientAuthCode != "" && s.ClientSecret != "" {
		return fmt.Errorf("ClientSecret: unsupported by this authentication protocol")
	}
	return protocol.validate(s)
}

// ExternalAuthenticationProvider configures one core sign-in protocol.
type ExternalAuthenticationProvider struct {
	ID               string       `json:"ID"`
	Type             string       `json:"Type" help:"-"`
	DisplayName      string       `json:"DisplayName"`
	Enabled          bool         `json:"Enabled" help:"-"`
	AutoProvision    bool         `json:"AutoProvision"`
	BaseURL          string       `json:"BaseURL" help:"-"`
	ValidationPath   string       `json:"ValidationPath"`
	Issuer           string       `json:"Issuer"`
	ClientID         string       `json:"ClientID" help:"-"`
	Scopes           []string     `json:"Scopes"`
	UseUserInfo      bool         `json:"UseUserInfo"`
	Timeout          Duration     `json:"Timeout" help:"-"`
	MaxResponseBytes int64        `json:"MaxResponseBytes"`
	Claims           ClaimMapping `json:"Claims"`
	ClientSecret     string       `json:"ClientSecret" secret:"ID,Type,Issuer" help:"-"`
}

type ExternalAuthentication struct {
	LoginStateTTL Duration                         `json:"LoginStateTTL"`
	Providers     []ExternalAuthenticationProvider `json:"Providers" help:"-"`
}

func validateExternalAuthentication(
	external ExternalAuthentication,
	add func(string, message),
) {
	if external.LoginStateTTL.Duration < time.Minute ||
		external.LoginStateTTL.Duration > 30*time.Minute {
		add("authentication.external.login_state_ttl", between("1m", "30m"))
	}

	if len(external.Providers) > model.IdentityProviderMaxCount {
		add("authentication.external.providers", problemWith("at_most_items", "Maximum", strconv.Itoa(model.IdentityProviderMaxCount)))
	}

	seen := make(map[string]struct{}, len(external.Providers))
	for index, provider := range external.Providers {
		prefix := fmt.Sprintf("authentication.external.providers[%d]", index)
		if !model.IsValidIdentityProviderID(provider.ID) {
			add(prefix+".id", problem("provider_id"))
		} else if _, exists := seen[provider.ID]; exists {
			add(prefix+".id", problem("unique"))
		} else {
			seen[provider.ID] = struct{}{}
		}

		if len(provider.DisplayName) == 0 ||
			len(provider.DisplayName) > 128 ||
			strings.ContainsAny(provider.DisplayName, "\x00\r\n") {
			add(prefix+".display_name", problemWith("text_length", "Minimum", "1", "Maximum", "128"))
		}

		protocol, known := externalProtocolFor(provider.Type)
		if !known {
			add(prefix+".type", oneOf(ExternalProtocolNames()...))
			continue
		}
		if provider.Enabled && protocol.validate(provider) != nil {
			add(prefix, problem("provider_settings"))
		}
		if protocol.unsupportedClientAuthCode != "" && provider.ClientSecret != "" {
			add(prefix+".client_secret", problem(protocol.unsupportedClientAuthCode))
		}
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}

// ClaimMapping names attributes released by the identity provider.
type ClaimMapping struct {
	Subject                  string   `json:"Subject"`
	Username                 string   `json:"Username" help:"-"`
	Email                    string   `json:"Email" help:"-"`
	EmailVerifiedClaim       string   `json:"EmailVerifiedClaim" help:"-"`
	FirstName                string   `json:"FirstName" help:"-"`
	LastName                 string   `json:"LastName" help:"-"`
	DisplayName              string   `json:"DisplayName" help:"-"`
	HomeOrganization         string   `json:"HomeOrganization" help:"-"`
	Affiliation              string   `json:"Affiliation" help:"-"`
	AllowedHomeOrganizations []string `json:"AllowedHomeOrganizations"`
	TrustEmail               bool     `json:"TrustEmail"`
	MultiFactorAttribute     string   `json:"MultiFactorAttribute"`
	MultiFactorValues        []string `json:"MultiFactorValues"`
}
