//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/config"
)

func TestSMTPDraftConnectsToConfiguredRelay(t *testing.T) {
	cfg := config.Default()
	cfg.Mail.SMTP.Address = os.Getenv("PROCTOR_TEST_MAIL_SMTP_ADDRESS")
	require.NotEmpty(t, cfg.Mail.SMTP.Address, "set PROCTOR_TEST_MAIL_SMTP_ADDRESS to the Compose test relay")
	cfg.Mail.SMTP.Security = "none"
	cfg.Mail.SMTP.Authentication = "none"
	require.Equal(t, []Check{{Code: "settings.check.smtp", Passed: true}}, Mail(t.Context(), cfg))
	cfg.Mail.FromAddress = "proctor@example.edu"
	require.Equal(t, []Check{{Code: "settings.check.smtp_delivery", Passed: true}}, MailTo(t.Context(), cfg, "verified@example.edu"))
	// The Compose relay is plaintext. A draft requiring implicit TLS cannot use it.
	cfg.Mail.SMTP.Security = "tls"
	require.Equal(t, []Check{{Code: "settings.check.smtp", Passed: false}}, Mail(t.Context(), cfg))
}
