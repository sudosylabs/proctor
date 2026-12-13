// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"

	"github.com/lib/pq"
)

// ListenSettings uses a dedicated connection. A nil notification marks a
// reconnect, so the node rereads any revisions it missed while disconnected.
func (ss *SQLStore) ListenSettings(ctx context.Context, wake func()) error {
	return ss.listenNotifications(ctx, settingsNotificationChannel, func(*pq.Notification) { wake() })
}
