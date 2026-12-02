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

	"github.com/lib/pq"
)

// ListenSettings uses a dedicated connection. A nil notification marks a
// reconnect, so the node rereads any revisions it missed while disconnected.
func (ss *SQLStore) ListenSettings(ctx context.Context, wake func()) error {
	dataSource, err := listenerDataSource(ss.settings.DataSource)
	if err != nil {
		return err
	}
	listener := pq.NewListener(dataSource, listenerMinimumReconnect, listenerMaximumReconnect, nil)
	defer func() { _ = listener.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()

	if err := listener.Listen(settingsNotificationChannel); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("listen for settings notifications: %w", err)
	}
	wake()
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-listener.Notify:
			if !ok {
				return nil
			}
			wake()
		}
	}
}
