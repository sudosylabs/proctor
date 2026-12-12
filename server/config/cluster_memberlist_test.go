// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func memberlistTestKey(fill byte) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(fill), 32)))
}

func TestMemberlistKeyringValidationAndRedaction(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Cache.Backend = "redis"
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.EncryptionKey = memberlistTestKey('a')
	cfg.Cluster.Memberlist.DecryptionKeys = []string{memberlistTestKey('b')}
	cfg.VFS.Backend = "s3"
	cfg.VFS.S3.Endpoint = "127.0.0.1:9000"
	cfg.VFS.S3.Bucket = "proctor"
	require.NoError(t, cfg.Validate())

	cloned := cfg.Clone()
	cfg.Cluster.Memberlist.DecryptionKeys[0] = memberlistTestKey('c')
	require.Equal(t, memberlistTestKey('b'), cloned.Cluster.Memberlist.DecryptionKeys[0], "Clone aliased Memberlist decryption keys")
	redacted := cloned.Redacted()
	require.Equal(t, "[redacted]", redacted.Cluster.Memberlist.EncryptionKey)
	require.Equal(t, "[redacted]", redacted.Cluster.Memberlist.DecryptionKeys[0])
}

func TestMemberlistKeyringRejectsDuplicatesAndExcessFallbacks(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.EncryptionKey = memberlistTestKey('a')
	cfg.Cluster.Memberlist.DecryptionKeys = []string{memberlistTestKey('a')}
	err := cfg.Validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "decryption_keys: duplicate_keys")

	cfg.Cluster.Memberlist.DecryptionKeys = cfg.Cluster.Memberlist.DecryptionKeys[:0]
	for index := range 9 {
		cfg.Cluster.Memberlist.DecryptionKeys = append(
			cfg.Cluster.Memberlist.DecryptionKeys,
			memberlistTestKey(byte('b'+index)),
		)
	}
	err = cfg.Validate()
	require.Error(t, err)
	require.Contains(t, err.Error(), "decryption_keys: at_most_items map[Maximum:8]")
}

func TestMemberlistBindRequiresAnExplicitIP(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Cache.Backend = "redis"
	cfg.Cluster.Backend = "memberlist"
	cfg.Cluster.Memberlist.EncryptionKey = memberlistTestKey('a')
	cfg.Cluster.Memberlist.SeedAddresses = []string{"peer.example.edu:7946"}
	cfg.VFS.Backend = "s3"
	cfg.VFS.S3.Endpoint = "127.0.0.1:9000"
	cfg.VFS.S3.Bucket = "proctor"

	for _, address := range []string{"127.0.0.1:7946", "[::1]:7946", "[fd00::1]:7946", "10.0.0.2:7946"} {
		cfg.Cluster.Memberlist.BindAddress = address
		require.NoError(t, cfg.Validate(), address)
	}
	for _, address := range []string{"0.0.0.0:7946", "[::]:7946", "192.0.2.1:7946"} {
		cfg.Cluster.Memberlist.BindAddress = address
		cfg.Cluster.Memberlist.AllowPublicBind = false
		require.ErrorContains(t, cfg.Validate(), "cluster.memberlist.bind_address", address)
		cfg.Cluster.Memberlist.AllowPublicBind = true
		require.NoError(t, cfg.Validate(), address)
	}
	for _, address := range []string{"localhost:7946", "[fe80::1%eth0]:7946", "127.0.0.1:0"} {
		cfg.Cluster.Memberlist.BindAddress = address
		require.ErrorContains(t, cfg.Validate(), "cluster.memberlist.bind_address", address)
	}
}
