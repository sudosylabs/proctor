// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"errors"
	"slices"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

// RotateMFAKey lets a host operator promote a generated primary or retire
// just the fallback named in a completed rekey proof. The secrets stay inside
// the configuration service. The settings revision and operator audit commit
// together with the new primary fence.
func (s *Service) RotateMFAKey(ctx context.Context, inv invocation.Invocation, retire string) (store.SettingsCategory, error) {
	if inv.OSUser() == "" {
		return store.SettingsCategory{}, errors.New("MFA key rotation requires a host operator")
	}
	const category = "Authentication"
	draft, err := s.prepare(ctx, category, nil, nil, func(_, candidate *config.Config) error {
		return rotateMFAKey(&candidate.Authentication.MFA, retire)
	})
	if err != nil {
		return store.SettingsCategory{}, err
	}
	input := &store.SettingsSave{
		Category: category, ExpectedRevision: draft.revisions[category], ExpectedRevisions: draft.revisions,
		Author:           store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: inv.OSUser()},
		RetiringMFAKeyID: retire,
	}
	for _, change := range draft.changes {
		input.ChangedPaths = append(input.ChangedPaths, change.Path)
	}
	saved, err := s.saveWithCurrentDataKey(ctx, draft.candidate, input)
	if store.IsSettingsMFAKeyConflict(err) {
		return store.SettingsCategory{}, errors.New("complete the MFA rekey and verify its retirement proof before changing these keys")
	}
	return saved, err
}

func rotateMFAKey(mfa *config.MFA, retire string) error {
	if retire == "" {
		if mfa.EncryptionKey != "" {
			if len(mfa.DecryptionKeys) >= secretseal.MaximumFallbackKeys {
				return errors.New("retire an MFA fallback key before promoting another primary")
			}
			mfa.DecryptionKeys = append(mfa.DecryptionKeys, mfa.EncryptionKey)
		}
		key, err := settings.GenerateSettingsSecret()
		if err != nil {
			return err
		}
		mfa.EncryptionKey = key
		return nil
	}

	for index, key := range mfa.DecryptionKeys {
		fallback, err := secretseal.NewMFASealer(config.MFA{EncryptionKey: key})
		if err != nil {
			return err
		}
		if fallback.PrimaryKeyID() == retire {
			mfa.DecryptionKeys = slices.Delete(mfa.DecryptionKeys, index, index+1)
			return nil
		}
	}
	return errors.New("the specified key is not an MFA fallback")
}
