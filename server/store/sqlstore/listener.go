// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/store"
)

const (
	// ListenersPerNode is the connection budget for the dedicated listeners.
	ListenersPerNode = store.ListenersPerNode

	// PoolListener names both dedicated connections in pg_stat_activity.
	PoolListener             = "proctor-listener"
	listenerMinimumReconnect = 500 * time.Millisecond
	listenerMaximumReconnect = 30 * time.Second
	listenerConnectTimeout   = 5 * time.Second
)

// listenNotifications wakes once on initial subscription and with a nil
// notification after each reconnect so callers can catch up on missed work.
func (ss *SQLStore) listenNotifications(ctx context.Context, channel string, wake func(*pq.Notification)) error {
	if ctx.Err() != nil {
		return nil
	}
	dataSource, err := listenerDataSource(ss.settings.DataSource)
	if err != nil {
		return err
	}
	listener := pq.NewDialListener(newListenerDialer(ctx), dataSource, listenerMinimumReconnect, listenerMaximumReconnect, nil)
	defer func() { _ = listener.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()

	err = listener.Listen(channel)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("subscribe to %s: %w", channel, err)
	}
	wake(nil)
	for {
		select {
		case <-ctx.Done():
			return nil
		case notification, ok := <-listener.Notify:
			if !ok || ctx.Err() != nil {
				return nil
			}
			wake(notification)
		}
	}
}

// pq holds its listener lock while dialing, authenticating and waiting for
// LISTEN to be acknowledged. Close alone cannot interrupt these operations.
// Tie each raw socket to the subscription, including on reconnect.
type listenerDialer func(string, string, time.Duration) (net.Conn, error)

func newListenerDialer(ctx context.Context) listenerDialer {
	return func(network, address string, timeout time.Duration) (net.Conn, error) {
		conn, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		return &listenerConn{Conn: conn, stop: stop}, nil
	}
}

func (d listenerDialer) Dial(network, address string) (net.Conn, error) {
	return d(network, address, listenerConnectTimeout)
}

func (d listenerDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	return d(network, address, timeout)
}

type listenerConn struct {
	net.Conn
	stop func() bool
}

func (c *listenerConn) Close() error {
	c.stop()
	return c.Conn.Close()
}

func listenerDataSource(dataSource string) (string, error) {
	parsed, err := url.Parse(dataSource)
	if err != nil {
		return "", fmt.Errorf("parse database data source: %w", err)
	}
	query := parsed.Query()
	query.Set("application_name", PoolListener)
	// lib/pq applies connect_timeout to both dialing and authentication.
	limit := int(listenerConnectTimeout / time.Second)
	if seconds, _ := strconv.Atoi(query.Get("connect_timeout")); seconds <= 0 || seconds > limit {
		query.Set("connect_timeout", strconv.Itoa(limit))
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}
