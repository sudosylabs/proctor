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
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// insertAccountEvent records an account fact in the transaction that made
// it true, so its owner hears of every committed change and no rolled-back one.
func insertAccountEvent(ctx context.Context, tx *sqlxTxWrapper, topic model.DomainEventTopic, at time.Time, data any) error {
	event, err := model.NewDomainEvent(topic, at, data)
	if err != nil {
		return fmt.Errorf("build %s event: %w", topic, err)
	}
	return insertDomainEvent(ctx, tx, event, model.NewJobID())
}
