// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutboundAddress(t *testing.T) {
	for _, test := range []struct {
		address string
		allowed bool
	}{
		{"192.168.10.127", false}, {"192.168.10.126", true}, {"192.168.11.255", true}, {"127.0.0.1", true}, {"::1", true}, {"10.2.3.4", true}, {"fd00::7", true},
		{"fd00:ec2::254", false}, {"fd00:ec2:1::1", false}, {"64:ff9b::a9fe:a9fe", false}, {"64:ff9b::a00:7", true},
		{"64:ff9b::e000:1", false}, {"64:ff9b::c0a8:a7f", false}, {"192.0.2.9", true}, {"198.51.100.10", true},
		{"0.0.0.0", false}, {"::", false}, {"169.254.169.254", false}, {"fe80::1%lo0", false},
		{"::ffff:169.254.169.254", false}, {"224.0.0.1", false}, {"ff02::1", false},
		{"255.255.255.255", false}, {"::ffff:255.255.255.255", false},
	} {
		t.Run(test.address, func(t *testing.T) {
			require.Equal(t, test.allowed, allowedAddress(netip.MustParseAddr(test.address), []netip.Prefix{netip.MustParsePrefix("192.168.10.0/25")}))
		})
	}
}

func TestResolveAllAddressesBeforeDial(t *testing.T) {
	answers := []netip.Addr{netip.MustParseAddr("10.2.3.4"), netip.MustParseAddr("169.254.1.1")}
	calls := 0
	lookup := func(_ context.Context, network, host string) ([]netip.Addr, error) {
		calls++
		require.Equal(t, "ip", network)
		require.Equal(t, "smtp.example.test", host)
		return answers, nil
	}
	checked, err := checkedAddresses(t.Context(), "smtp.example.test:587", nil, lookup)
	require.Error(t, err)
	require.Empty(t, checked)
	require.Equal(t, 1, calls)
	answers[1] = netip.MustParseAddr("::1")
	checked, err = checkedAddresses(t.Context(), "smtp.example.test:587", nil, lookup)
	require.NoError(t, err)
	require.Equal(t, []string{"10.2.3.4:587", "[::1]:587"}, checked)
	require.Equal(t, 2, calls)
}
