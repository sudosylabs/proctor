// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package clusterbind validates the exact listener address used by Memberlist.
package clusterbind

import (
	"errors"
	"net/netip"
)

// ErrPublic reports a public or wildcard address without explicit consent.
var ErrPublic = errors.New("binding the cluster transport to a public interface is rejected by default")

// Parse rejects hostnames and zone identifiers. Memberlist passes its host to
// net.ParseIP, where a failed parse would silently produce a wildcard bind.
// Port zero is available to ephemeral listeners. Persisted settings reject it.
func Parse(address string, allowPublic bool) (netip.AddrPort, error) {
	bind, err := netip.ParseAddrPort(address)
	if err != nil || bind.Addr().Zone() != "" {
		return netip.AddrPort{}, errors.New("bind_address must be an IP address and port")
	}
	ip := bind.Addr().Unmap()
	if !allowPublic && !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()) {
		return netip.AddrPort{}, ErrPublic
	}
	return bind, nil
}
