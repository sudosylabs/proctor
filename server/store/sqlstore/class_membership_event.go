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

	"github.com/sudosylabs/proctor/server/model"
)

// recordClassMembershipChanged enqueues a single fact in the mutation's
// transaction, including both classes for a transfer.
func recordClassMembershipChanged(ctx context.Context, tx *sqlxTxWrapper, userID model.UserID, classIDs ...model.ClassID) error {
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return fmt.Errorf("read class membership event time: %w", err)
	}
	event, err := model.NewClassMembershipChangedEvent(model.NewDomainEventID(), at,
		model.ClassMembershipChanged{UserID: userID, ClassIDs: classIDs})
	if err != nil {
		return fmt.Errorf("build class membership event: %w", err)
	}
	if err := insertDomainEvent(ctx, tx, event, model.NewJobID()); err != nil {
		return fmt.Errorf("record class membership change: %w", err)
	}
	return nil
}
