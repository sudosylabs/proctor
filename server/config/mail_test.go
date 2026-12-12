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

func TestMailComposerLimits(t *testing.T) {
	t.Parallel()
	cfg := Default().Mail
	cfg.Enabled = true
	cfg.FromAddress = "from@[192.0.2.1]"
	cfg.SMTP.MessageIDDomain = "mailer.example.test"
	cfg.SMTP.MaxMessageBytes = MinimumMessageBytes
	fields := func() []string {
		var problems []string
		validateMail(cfg, func(name string, _ message) { problems = append(problems, name) })
		return problems
	}
	require.NotContains(t, fields(), "mail.from_address")
	require.NotContains(t, fields(), "mail.smtp.max_message_bytes")
	require.NotContains(t, fields(), "mail.smtp.message_id_domain")
	cfg.SMTP.MessageIDDomain = "invalid_domain"
	cfg.SMTP.MaxMessageBytes--
	require.Contains(t, fields(), "mail.smtp.max_message_bytes")
	require.Contains(t, fields(), "mail.smtp.message_id_domain")
}
