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

		if provider.Type != "oidc" && provider.Type != "cas" {
			add(prefix+".type", oneOf("cas", "oidc"))
		}
		if provider.Enabled {
			var err error
			switch provider.Type {
			case "cas":
				err = provider.ValidateCAS()
			case "oidc":
				err = provider.ValidateOIDC()
			}
			if err != nil {
				add(prefix, problem("provider_settings"))
			}
		}
		if provider.Type == "cas" && provider.ClientSecret != "" {
			add(prefix+".client_secret", problem("cas_client_secret"))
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
