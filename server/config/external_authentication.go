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
	add func(string, string),
) {
	if external.LoginStateTTL.Duration < time.Minute ||
		external.LoginStateTTL.Duration > 30*time.Minute {
		add(
			"authentication.external.login_state_ttl",
			"must be between 1m and 30m",
		)
	}

	if len(external.Providers) > model.IdentityProviderMaxCount {
		add(
			"authentication.external.providers",
			fmt.Sprintf("must contain at most %d providers", model.IdentityProviderMaxCount),
		)
	}

	seen := make(map[string]struct{}, len(external.Providers))
	for index, provider := range external.Providers {
		prefix := fmt.Sprintf("authentication.external.providers[%d]", index)
		if !model.IsValidIdentityProviderID(provider.ID) {
			add(prefix+".id", "must contain 1-64 lowercase letters, numbers, dots, underscores, or hyphens")
		} else if _, exists := seen[provider.ID]; exists {
			add(prefix+".id", "must be unique")
		} else {
			seen[provider.ID] = struct{}{}
		}

		if len(provider.DisplayName) == 0 ||
			len(provider.DisplayName) > 128 ||
			strings.ContainsAny(provider.DisplayName, "\x00\r\n") {
			add(prefix+".display_name", "must contain between 1 and 128 safe characters")
		}

		if provider.Type != "oidc" && provider.Type != "cas" {
			add(prefix+".type", "must be cas or oidc")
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
				add(prefix, err.Error())
			}
		}
		if provider.Type == "cas" && provider.ClientSecret != "" {
			add(prefix+".client_secret", "CAS does not take a client secret")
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
