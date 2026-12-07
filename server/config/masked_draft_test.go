// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMaskedSecretListRequiresOriginalLength(t *testing.T) {
	t.Parallel()
	category := Category("Mail")
	previous := Default()
	previous.Mail.SecretSealing.DecryptionKeys = []string{"fixture-key-one", "fixture-key-two"}
	draft := previous.Clone()
	draft.Mail.SecretSealing.DecryptionKeys = []string{SecretMask}
	document, err := category.Document(draft)
	require.NoError(t, err)
	var problem *MaskedDraftError
	require.ErrorAs(t, category.RestoreMaskedDraft(previous, document, &draft), &problem)
	require.Equal(t, "Mail.SecretSealing.DecryptionKeys.0", problem.Path)

	draft.Mail.SecretSealing.DecryptionKeys = []string{SecretMask, SecretMask}
	document, err = category.Document(draft)
	require.NoError(t, err)
	require.NoError(t, category.RestoreMaskedDraft(previous, document, &draft))
	require.Equal(t, previous.Mail.SecretSealing.DecryptionKeys, draft.Mail.SecretSealing.DecryptionKeys)

	draft.Mail.SecretSealing.DecryptionKeys = []string{"fixture-key-two"}
	document, err = category.Document(draft)
	require.NoError(t, err)
	require.NoError(t, category.RestoreMaskedDraft(previous, document, &draft))
	require.Equal(t, []string{"fixture-key-two"}, draft.Mail.SecretSealing.DecryptionKeys)
}

func TestMaskedSMTPPasswordRejectsAnotherTLSPeer(t *testing.T) {
	cfg := Default()
	cfg.Mail.SMTP.Password = "test-fixture"
	proposed := cfg.Clone()
	proposed.Mail.SMTP.ServerName = "another.example.test"
	draft, err := Category("Mail").MaskedDocument(proposed)
	require.NoError(t, err)
	var invalid *MaskedDraftError
	require.ErrorAs(t, Category("Mail").RestoreMaskedDraft(cfg, draft, &proposed), &invalid)
	require.Equal(t, "Mail.SMTP.Password", invalid.Path)
}

// keyedSecretList is one settings list whose items carry a secret, with
// accessors so each list runs through the same cases.
type keyedSecretList struct {
	category Category
	set      func(*Config, []keyedItem)
	get      func(Config) []keyedItem
}

// keyedItem is a list item reduced to its key, one destination field and
// its secret.
type keyedItem struct{ key, address, secret string }

func keyedSecretLists() map[string]keyedSecretList {
	return map[string]keyedSecretList{
		"execution hosts": {
			category: "Execution",
			set: func(cfg *Config, items []keyedItem) {
				cfg.Execution.Hosts = nil
				for _, item := range items {
					cfg.Execution.Hosts = append(cfg.Execution.Hosts, ExecutionHost{Name: item.key, Address: item.address, Token: item.secret})
				}
			},
			get: func(cfg Config) (items []keyedItem) {
				for _, host := range cfg.Execution.Hosts {
					items = append(items, keyedItem{host.Name, host.Address, host.Token})
				}
				return items
			},
		},
		"assistant providers": {
			category: "Assistant",
			set: func(cfg *Config, items []keyedItem) {
				cfg.Assistant.Providers = nil
				for _, item := range items {
					cfg.Assistant.Providers = append(cfg.Assistant.Providers, AssistantProvider{Name: item.key, Kind: "openai_compatible",
						BaseURL: item.address, APIKey: item.secret})
				}
			},
			get: func(cfg Config) (items []keyedItem) {
				for _, provider := range cfg.Assistant.Providers {
					items = append(items, keyedItem{provider.Name, provider.BaseURL, provider.APIKey})
				}
				return items
			},
		},
		"external providers": {
			category: "Authentication",
			set: func(cfg *Config, items []keyedItem) {
				cfg.Authentication.External.Providers = nil
				for _, item := range items {
					cfg.Authentication.External.Providers = append(cfg.Authentication.External.Providers,
						ExternalAuthenticationProvider{ID: item.key, Type: "oidc", Issuer: item.address, ClientSecret: item.secret})
				}
			},
			get: func(cfg Config) (items []keyedItem) {
				for _, provider := range cfg.Authentication.External.Providers {
					items = append(items, keyedItem{provider.ID, provider.Issuer, provider.ClientSecret})
				}
				return items
			},
		},
	}
}

func TestMaskedListSecretsFollowTheirItem(t *testing.T) {
	t.Parallel()
	stored := []keyedItem{
		{"alpha", "https://alpha.example.test", "fixture-alpha"},
		{"bravo", "https://bravo.example.test", "fixture-bravo"},
		{"charlie", "https://charlie.example.test", "fixture-charlie"},
	}
	masked := func(items ...keyedItem) []keyedItem {
		for index := range items {
			items[index].secret = SecretMask
		}
		return items
	}
	for name, list := range keyedSecretLists() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			previous := Default()
			list.set(&previous, stored)
			restore := func(items []keyedItem) (Config, error) {
				t.Helper()
				draft := previous.Clone()
				list.set(&draft, items)
				document, err := list.category.Document(draft)
				require.NoError(t, err)
				err = list.category.RestoreMaskedDraft(previous, document, &draft)
				return draft, err
			}

			added := keyedItem{"delta", "https://delta.example.test", "fixture-delta"}
			draft, err := restore(append(masked(stored[0], stored[1]), added))
			require.NoError(t, err, "adding an item keeps the others' secrets")
			require.Equal(t, []keyedItem{stored[0], stored[1], added}, list.get(draft))

			draft, err = restore(masked(stored[0], stored[2]))
			require.NoError(t, err, "removing an item keeps the rest")
			require.Equal(t, []keyedItem{stored[0], stored[2]}, list.get(draft))

			draft, err = restore(masked(stored[2], stored[0], stored[1]))
			require.NoError(t, err, "reordering keeps every secret")
			require.Equal(t, []keyedItem{stored[2], stored[0], stored[1]}, list.get(draft))

			var problem *MaskedDraftError
			renamed := stored[1]
			renamed.key = "bravo-two"
			_, err = restore(masked(stored[0], renamed))
			require.ErrorAs(t, err, &problem, "a renamed item needs its secret again")
			require.Contains(t, problem.Error(), "destination")

			moved := stored[0]
			moved.address = "https://elsewhere.example.test"
			_, err = restore(masked(moved))
			require.ErrorAs(t, err, &problem, "an item pointed elsewhere needs its secret again")
			require.Contains(t, problem.Error(), "destination")
		})
	}
}
