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
