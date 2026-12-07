// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMailSecretSealingValidationIsStrictAndIndependent(t *testing.T) {
	t.Parallel()

	key := func(seed byte) string {
		return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{seed}), 32)))
	}
	tests := []struct {
		name  string
		setup func(*Config)
		field string
	}{
		{
			name:  "fallback requires primary even while disabled",
			setup: func(cfg *Config) { cfg.Mail.SecretSealing.DecryptionKeys = []string{key(1)} },
			field: "mail.secret_sealing.encryption_key",
		},
		{
			name:  "primary must be canonical base64",
			setup: func(cfg *Config) { cfg.Mail.SecretSealing.EncryptionKey = key(1) + "\n" },
			field: "mail.secret_sealing.encryption_key",
		},
		{
			name: "primary input is length bounded before decoding",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = strings.Repeat("A", 1<<20)
			},
			field: "mail.secret_sealing.encryption_key",
		},
		{
			name: "fallback must be 32 bytes",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(1)
				cfg.Mail.SecretSealing.DecryptionKeys = []string{base64.StdEncoding.EncodeToString(make([]byte, 31))}
			},
			field: "mail.secret_sealing.decryption_keys[0]",
		},
		{
			name: "decoded material must be unique",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(1)
				cfg.Mail.SecretSealing.DecryptionKeys = []string{key(1)}
			},
			field: "mail.secret_sealing.decryption_keys",
		},
		{
			name: "fallback ring is bounded",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(1)
				cfg.Mail.SecretSealing.DecryptionKeys = make([]string, 9)
				for index := range cfg.Mail.SecretSealing.DecryptionKeys {
					cfg.Mail.SecretSealing.DecryptionKeys[index] = key(byte(index + 2))
				}
			},
			field: "mail.secret_sealing.decryption_keys",
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			test.setup(&cfg)
			err := cfg.Validate()
			var validation *ValidationError
			require.ErrorAs(t, err, &validation, "Validate() error")
			for _, failure := range validation.Fields {
				if failure.Field == test.field {
					return
				}
			}
			require.FailNow(t, fmt.Sprintf("Validate() fields = %#v, want %q", validation.Fields, test.field))
		})
	}

	valid := Default()
	valid.Mail.Enabled = true
	err := valid.Validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "mail.secret_sealing.encryption_key")
	valid.Mail.SecretSealing.EncryptionKey = key(1)
	valid.Mail.SecretSealing.DecryptionKeys = []string{key(2)}
	require.NoError(t, valid.Validate())
}

func TestMFASecretSealingValidationUsesTheSharedKeyRingContract(t *testing.T) {
	t.Parallel()

	key := func(seed byte) string {
		return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{seed}), 32)))
	}
	tests := []struct {
		name  string
		setup func(*Config)
		field string
	}{
		{
			name:  "fallback requires primary",
			setup: func(cfg *Config) { cfg.Authentication.MFA.DecryptionKeys = []string{key(1)} },
			field: "authentication.mfa.encryption_key",
		},
		{
			name: "primary must be canonical base64",
			setup: func(cfg *Config) {
				cfg.Authentication.MFA.EncryptionKey = key(1) + "\n"
			},
			field: "authentication.mfa.encryption_key",
		},
		{
			name: "decoded material must be unique",
			setup: func(cfg *Config) {
				cfg.Authentication.MFA.EncryptionKey = key(1)
				cfg.Authentication.MFA.DecryptionKeys = []string{key(1)}
			},
			field: "authentication.mfa.decryption_keys",
		},
		{
			name: "fallback ring is bounded",
			setup: func(cfg *Config) {
				cfg.Authentication.MFA.EncryptionKey = key(1)
				cfg.Authentication.MFA.DecryptionKeys = make([]string, 9)
				for index := range cfg.Authentication.MFA.DecryptionKeys {
					cfg.Authentication.MFA.DecryptionKeys[index] = key(byte(index + 2))
				}
			},
			field: "authentication.mfa.decryption_keys",
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			test.setup(&cfg)
			err := cfg.Validate()
			var validation *ValidationError
			require.ErrorAs(t, err, &validation, "Validate() error")
			for _, failure := range validation.Fields {
				if failure.Field == test.field {
					return
				}
			}
			require.FailNow(t, fmt.Sprintf("Validate() fields = %#v, want %q", validation.Fields, test.field))
		})
	}
}

func TestSecretSealingRejectsDecodedKeyReuseAcrossDomains(t *testing.T) {
	t.Parallel()

	key := func(seed byte) string {
		return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{seed}), 32)))
	}
	tests := []struct {
		name  string
		setup func(*Config)
		field string
	}{
		{
			name: "MFA primary",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(1)
				cfg.Authentication.MFA.EncryptionKey = key(1)
			},
			field: "mail.secret_sealing.encryption_key",
		},
		{
			name: "MFA fallback",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(1)
				cfg.Mail.SecretSealing.DecryptionKeys = []string{key(2)}
				cfg.Authentication.MFA.DecryptionKeys = []string{key(2)}
			},
			field: "mail.secret_sealing.decryption_keys[0]",
		},
		{
			name: "Memberlist",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(3)
				configureMemberlistForSecretSealingTest(cfg, key(3))
			},
			field: "mail.secret_sealing.encryption_key",
		},
		{
			name: "whitespace-padded Memberlist",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(4)
				configureMemberlistForSecretSealingTest(cfg, "  \n"+key(4)+"\t ")
			},
			field: "mail.secret_sealing.encryption_key",
		},
		{
			name: "newline-bearing MFA",
			setup: func(cfg *Config) {
				cfg.Mail.SecretSealing.EncryptionKey = key(5)
				encoded := key(5)
				cfg.Authentication.MFA.EncryptionKey = encoded[:20] + "\r\n" + encoded[20:]
			},
			field: "mail.secret_sealing.encryption_key",
		},
		{
			name: "MFA primary and Memberlist fallback",
			setup: func(cfg *Config) {
				cfg.Authentication.MFA.EncryptionKey = key(6)
				configureMemberlistForSecretSealingTest(cfg, key(7))
				cfg.Cluster.Memberlist.DecryptionKeys = []string{key(6)}
			},
			field: "authentication.mfa.encryption_key",
		},
		{
			name: "MFA fallback and Memberlist primary",
			setup: func(cfg *Config) {
				cfg.Authentication.MFA.EncryptionKey = key(8)
				cfg.Authentication.MFA.DecryptionKeys = []string{key(9)}
				configureMemberlistForSecretSealingTest(cfg, key(9))
			},
			field: "authentication.mfa.decryption_keys[0]",
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cfg := Default()
			test.setup(&cfg)
			err := cfg.Validate()
			var validation *ValidationError
			require.ErrorAs(t, err, &validation, "Validate() error")
			for _, failure := range validation.Fields {
				if failure.Field == test.field && failure.Key == "key_reuse" {
					return
				}
			}
			require.FailNow(t, fmt.Sprintf("Validate() fields = %#v, want reuse failure for %q", validation.Fields, test.field))
		})
	}
}

func configureMemberlistForSecretSealingTest(cfg *Config, encryptionKey string) {
	cfg.Cache.Backend = "redis"
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.EncryptionKey = encryptionKey
	cfg.VFS.Backend = "s3"
	cfg.VFS.S3.Endpoint = "127.0.0.1:9000"
	cfg.VFS.S3.Bucket = "proctor"
}

func TestMailSecretSealingKeysAreClonedAndRedacted(t *testing.T) {
	t.Parallel()

	primary := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("p", 32)))
	fallback := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("f", 32)))
	cfg := Default()
	cfg.Mail.SecretSealing.EncryptionKey = primary
	cfg.Mail.SecretSealing.DecryptionKeys = []string{fallback}

	clone := cfg.Clone()
	clone.Mail.SecretSealing.DecryptionKeys[0] = "changed"
	require.Equal(t, fallback, cfg.Mail.SecretSealing.DecryptionKeys[0], "Clone() exposed the mail decryption-key slice")
	redacted, err := cfg.RedactedJSON()
	require.NoError(t, err)
	for _, forbidden := range []string{primary, fallback} {
		require.NotContains(t, string(redacted), forbidden, "RedactedJSON() exposed key material")
	}
	var projected Config
	require.NoError(t, json.Unmarshal(redacted, &projected))
	require.Equal(t, "[redacted]", projected.Mail.SecretSealing.EncryptionKey)
	require.Len(t, projected.Mail.SecretSealing.DecryptionKeys, 1)
	require.Equal(t, "[redacted]", projected.Mail.SecretSealing.DecryptionKeys[0])
}
