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
	"errors"
	"fmt"
	"net"

	"github.com/redis/rueidis"

	"github.com/sudosylabs/proctor/server/config"
)

func Redis(ctx context.Context, cfg config.Config) []Check {
	if cfg.Cache.Backend != "redis" {
		return Validation(ctx, cfg)
	}
	checks := Validation(ctx, cfg)
	for i, address := range cfg.Cache.Redis.Addresses {
		checks = append(checks, Check{
			Code: "settings.check.redis_ping", Field: fmt.Sprintf("Cache.Redis.Addresses.%d", i),
			Passed: pingRedis(ctx, cfg.Cache.Redis, address),
		})
	}
	return checks
}

func pingRedis(ctx context.Context, cfg config.CacheRedis, address string) bool {
	ctx, cancel := context.WithTimeout(ctx, cfg.ConnectTimeout.Duration)
	defer cancel()
	checked, err := Resolve(ctx, address)
	if err != nil {
		return false
	}
	host, _, _ := net.SplitHostPort(address)
	opt := rueidis.ClientOption{InitAddress: []string{address}, Username: cfg.Username, Password: cfg.Password, SelectDB: cfg.Database,
		ForceSingleClient: true, DisableCache: true, DisableRetry: true, ConnWriteTimeout: cfg.ConnectTimeout.Duration,
		DialCtxFn: func(_ context.Context, dst string, dialer *net.Dialer, _ *tls.Config) (net.Conn, error) {
			if dst != address {
				return nil, errors.New("unexpected Redis destination")
			}
			for _, ip := range checked {
				conn, dialErr := dialer.DialContext(ctx, "tcp", ip)
				if dialErr != nil {
					continue
				}
				if deadline, ok := ctx.Deadline(); ok {
					_ = conn.SetDeadline(deadline)
				}
				if !cfg.TLS {
					return conn, nil
				}
				secure := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
				if secure.HandshakeContext(ctx) == nil {
					return secure, nil
				}
				_ = conn.Close()
			}
			return nil, errors.New("Redis draft connection failed")
		}}
	client, err := rueidis.NewClient(opt)
	if err != nil {
		return false
	}
	defer client.Close()
	reply, err := client.Do(ctx, client.B().Ping().Build()).ToString()
	return err == nil && reply == "PONG"
}
