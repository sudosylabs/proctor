// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/url"
	"strings"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/internal/clusterbind"
	"github.com/sudosylabs/proctor/server/store"
)

func Server(running func() config.Config) Tester {
	return func(ctx context.Context, cfg config.Config) []Check {
		s := cfg.Server
		var own config.Server
		if running != nil {
			own = running().Server
		}
		owned := func(address string) bool {
			return address != "" && (address == own.ListenAddress || own.TLS.ForwardHTTPToHTTPS && address == own.TLS.HTTPListenAddress)
		}
		checks := []Check{{Code: "settings.check.server_listener", Passed: owned(s.ListenAddress) || canBind(ctx, s.ListenAddress)}}
		if s.TLS.ForwardHTTPToHTTPS {
			checks = append(checks, Check{Code: "settings.check.server_http_listener", Passed: owned(s.TLS.HTTPListenAddress) || canBind(ctx, s.TLS.HTTPListenAddress)})
		}
		if s.TLS.Mode == config.ServerTLSModeStatic {
			pair, err := tls.X509KeyPair([]byte(s.TLS.CertificatePEM), []byte(s.TLS.PrivateKeyPEM))
			checks = append(checks, Check{Code: "settings.check.server_tls_pair", Passed: err == nil})
			covered := false
			if err == nil {
				cert, parseErr := x509.ParseCertificate(pair.Certificate[0])
				u, urlErr := url.Parse(s.PublicURL)
				covered = parseErr == nil && urlErr == nil && cert.VerifyHostname(u.Hostname()) == nil
			}
			checks = append(checks, Check{Code: "settings.check.server_tls_host", Passed: covered})
		}
		return checks
	}
}

func Database(capacity func(context.Context) (store.DatabaseCapacity, error)) Tester {
	return func(ctx context.Context, cfg config.Config) []Check {
		check := Check{Code: "settings.check.database_capacity"}
		if capacity != nil {
			limits, err := capacity(ctx)
			// Leave at least one connection available for operator recovery.
			remaining := limits.Maximum - limits.Reserved - 1
			if err == nil && limits.Nodes > 0 && remaining >= 0 {
				// Job and settings notifications each hold a dedicated listener outside both pools.
				const listenersPerNode = 2
				poolBudget := remaining/limits.Nodes - listenersPerNode
				check.Passed = int64(cfg.Database.MaxOpenConnections) <= poolBudget-int64(cfg.Database.ControlConnections)
			}
		}
		return []Check{check}
	}
}

func Cluster(running func() config.Config) Tester {
	return func(ctx context.Context, cfg config.Config) []Check {
		if cfg.Cluster.Backend != "memberlist" {
			return Validation(ctx, cfg)
		}
		gossip := cfg.Cluster.Memberlist
		keys := append([]string{gossip.EncryptionKey}, gossip.DecryptionKeys...)
		valid := true
		for _, encoded := range keys {
			if _, err := config.DecodeMemberlistKey(strings.TrimSpace(encoded)); err != nil {
				valid = false
			}
		}
		own := false
		if running != nil {
			current := running().Cluster
			own = current.Backend == "memberlist" && current.Memberlist.BindAddress == gossip.BindAddress
		}
		_, bindErr := clusterbind.Parse(gossip.BindAddress, gossip.AllowPublicBind)
		bound := bindErr == nil && own
		if bindErr == nil && !own && canBind(ctx, gossip.BindAddress) {
			packet, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp", gossip.BindAddress)
			bound = err == nil
			if err == nil {
				_ = packet.Close()
			}
		}
		return []Check{{Code: "settings.check.cluster_keys", Passed: valid}, {Code: "settings.check.cluster_listener", Passed: bound}}
	}
}
