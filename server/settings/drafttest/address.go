// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package drafttest checks proposed installation settings on the answering node.
package drafttest

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

var (
	metadataNetwork = netip.MustParsePrefix("fd00:ec2::/32")
	wellKnownNAT64  = netip.MustParsePrefix("64:ff9b::/96")
)

func allowedAddress(address netip.Addr, local []netip.Prefix) bool {
	address = address.Unmap()
	if metadataNetwork.Contains(address) {
		return false
	}
	if wellKnownNAT64.Contains(address) {
		raw := address.As16()
		address = netip.AddrFrom4([4]byte(raw[12:]))
	}
	if !address.IsLoopback() && !address.IsGlobalUnicast() {
		return false
	}
	if address.Is4() {
		for _, prefix := range local {
			if prefix.Bits() < 31 && prefix.Contains(address) && !prefix.Contains(address.Next()) {
				return false
			}
		}
	}
	return true
}

// checkedAddresses resolves the entire answer before a caller can dial any
// member. A mixed DNS answer fails even when the first address is usable.
func checkedAddresses(ctx context.Context, address string, local []netip.Prefix,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
) ([]string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("invalid test destination")
	}
	addresses, err := lookup(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, errors.New("could not resolve test destination")
	}
	checked := make([]string, 0, len(addresses))
	for _, ip := range addresses {
		if !allowedAddress(ip, local) {
			return nil, errors.New("test destination is not allowed")
		}
		checked = append(checked, net.JoinHostPort(ip.Unmap().String(), port))
	}
	return checked, nil
}

// Resolve returns numeric endpoints. Clients keep the original hostname for
// TLS verification and use these endpoints for the actual connection.
func Resolve(ctx context.Context, address string) ([]string, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, errors.New("could not determine local networks")
	}
	var local []netip.Prefix
	for _, addr := range addrs {
		if prefix, parseErr := netip.ParsePrefix(addr.String()); parseErr == nil {
			local = append(local, prefix)
		}
	}
	return checkedAddresses(ctx, address, local, net.DefaultResolver.LookupNetIP)
}
