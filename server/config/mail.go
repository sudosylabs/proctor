// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"fmt"
	"strings"

	mailpkg "github.com/sudosylabs/proctor/packages/mail"
	"github.com/sudosylabs/proctor/server/model"
)

// MinimumMessageBytes allows for quoted-printable expansion of a frozen
// message, the embedded logo, headers and MIME boundaries.
const MinimumMessageBytes = 4 << 20

type MailSMTP struct {
	Address         string   `json:"Address"`
	ServerName      string   `json:"ServerName"`
	LocalName       string   `json:"LocalName"`
	Security        string   `json:"Security"`
	Username        string   `json:"Username" help:"-"`
	Password        string   `json:"Password" secret:"Address,Security,Authentication,Username" help:"-"`
	Authentication  string   `json:"Authentication"`
	Timeout         Duration `json:"Timeout" help:"-"`
	MessageIDDomain string   `json:"MessageIDDomain"`
	MaxMessageBytes int64    `json:"MaxMessageBytes"`
	MaxRecipients   int      `json:"MaxRecipients" help:"-"`
}

// SecretSealing holds the AES-256 key that seals new values and the bounded
// ring of older keys that still read values sealed before rotation.
type SecretSealing struct {
	EncryptionKey  string   `json:"EncryptionKey" secret:"-"`
	DecryptionKeys []string `json:"DecryptionKeys" secret:"-"`
}

type Mail struct {
	Enabled     bool   `json:"Enabled" help:"-"`
	Backend     string `json:"Backend" help:"-"`
	FromAddress string `json:"FromAddress"`
	FromName    string `json:"FromName" help:"-"`
	// SupportAddress is shown in every message footer when set.
	SupportAddress string `json:"SupportAddress"`
	// DisplayTimezone is the IANA zone for message times when the recipient
	// has not chosen one.
	DisplayTimezone string        `json:"DisplayTimezone"`
	SMTP            MailSMTP      `json:"SMTP"`
	SecretSealing   SecretSealing `json:"SecretSealing"`
}

func validateMail(mailConfig Mail, add func(string, message)) {
	if mailConfig.Backend != "smtp" {
		add("mail.backend", oneOf("smtp"))
	}

	validateSecretSealing(
		"mail.secret_sealing",
		mailConfig.SecretSealing,
		add,
	)
	if mailConfig.SupportAddress != "" && !validMailbox(mailConfig.SupportAddress) {
		add("mail.support_address", problem("optional_email"))
	}

	if zone := mailConfig.DisplayTimezone; zone != "" {
		if !model.IsTimezone(zone) {
			add("mail.display_timezone", problem("timezone"))
		}
	}

	if !mailConfig.Enabled {
		return
	}
	if mailConfig.SecretSealing.EncryptionKey == "" {
		add("mail.secret_sealing.encryption_key", problem("required_when_mail_enabled"))
	}
	if !validMailbox(mailConfig.FromAddress) || (mailpkg.Address{Address: mailConfig.FromAddress}).Validate() != nil {
		add("mail.from_address", problem("email"))
	}
	if (mailpkg.Address{Name: mailConfig.FromName, Address: "from@example.test"}).Validate() != nil {
		add("mail.from_name", problem("invalid_characters"))
	}
	if !validHostPort(mailConfig.SMTP.Address) {
		add("mail.smtp.address", problem("host_port"))
	}
	if strings.ContainsAny(mailConfig.SMTP.ServerName, "\x00\r\n") {
		add("mail.smtp.server_name", problem("invalid_characters"))
	}
	if strings.ContainsAny(mailConfig.SMTP.LocalName, "\x00\r\n") {
		add("mail.smtp.local_name", problem("invalid_characters"))
	}

	switch mailConfig.SMTP.Security {
	case "none", "starttls", "tls":
	default:
		add("mail.smtp.security", oneOf("none", "starttls", "tls"))
	}

	switch mailConfig.SMTP.Authentication {
	case "none":
		if mailConfig.SMTP.Username != "" || mailConfig.SMTP.Password != "" {
			add("mail.smtp.authentication", problem("smtp_authentication_with_credentials"))
		}
	case "auto", "plain", "login":
		if mailConfig.SMTP.Username == "" {
			add("mail.smtp.username", problem("required_with_smtp_authentication"))
		}
		if mailConfig.SMTP.Security == "none" {
			add("mail.smtp.security", problem("smtp_authentication_needs_tls"))
		}
	default:
		add("mail.smtp.authentication", oneOf("none", "auto", "plain", "login"))
	}

	if mailConfig.SMTP.Timeout.Duration <= 0 {
		add("mail.smtp.timeout", problem("positive"))
	}

	if _, err := mailpkg.NewComposer(mailpkg.ComposerConfig{MessageIDDomain: mailConfig.SMTP.MessageIDDomain}); err != nil {
		add("mail.smtp.message_id_domain", problem("domain"))
	}

	if mailConfig.SMTP.MaxMessageBytes < MinimumMessageBytes || mailConfig.SMTP.MaxMessageBytes > 100<<20 {
		add("mail.smtp.max_message_bytes", between("4194304", "104857600"))
	}
	if mailConfig.SMTP.MaxRecipients < 1 || mailConfig.SMTP.MaxRecipients > 1000 {
		add("mail.smtp.max_recipients", between("1", "1000"))
	}
}

func validateSecretSealing(
	prefix string,
	settings SecretSealing,
	add func(string, message),
) {
	const maximumFallbackKeys = 8
	if len(settings.DecryptionKeys) > maximumFallbackKeys {
		add(prefix+".decryption_keys", problemWith("at_most_items", "Maximum", "8"))
	}

	if settings.EncryptionKey == "" && len(settings.DecryptionKeys) > 0 {
		add(prefix+".encryption_key", problem("required"))
	}

	keys := make([]string, 0, 1+len(settings.DecryptionKeys))
	keys = append(keys, settings.EncryptionKey)
	keys = append(keys, settings.DecryptionKeys...)
	seen := make(map[[32]byte]struct{}, len(keys))
	for index, encoded := range keys {
		if encoded == "" && index == 0 {
			continue
		}

		field := prefix + ".encryption_key"
		if index > 0 {
			field = fmt.Sprintf("%s.decryption_keys[%d]", prefix, index-1)
		}

		material, ok := decodeCanonicalAES256Key(encoded)
		if !ok {
			add(field, problem("base64_key"))
			continue
		}

		if _, duplicate := seen[material]; duplicate {
			add(prefix+".decryption_keys", problem("duplicate_keys"))
			continue
		}

		seen[material] = struct{}{}
	}
}
