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
	"github.com/sudosylabs/proctor/server/store"
)

// commandAudit describes the audit result and classification of a Store
// command. A zero status completes the pending event as a success.
type commandAudit struct {
	result    any
	status    model.AuditStatus
	errorCode string

	// operation preserves the command's SQL error context when it supplies one.
	operation string
	// encodingResource preserves the commands that classify a bad result as
	// invalid Store input. An empty value returns the model error directly.
	encodingResource string
}

// completeCommandAudit closes a pending audit in the command's transaction.
func completeCommandAudit(ctx context.Context, tx *sqlxTxWrapper, id model.AuditEventID, at time.Time, audit commandAudit) error {
	encoded, err := model.EncodeAuditData(audit.result)
	if err != nil {
		if audit.encodingResource != "" {
			return store.NewErrInvalidInput(audit.encodingResource, "audit", nil).Wrap(err)
		}
		return err
	}
	status := audit.status
	if status == "" {
		status = model.AuditStatusSuccess
	}
	_, err = completeAuditEvent(ctx, tx, id, status, audit.errorCode, encoded, at)
	if err != nil && audit.operation != "" {
		return fmt.Errorf("complete %s audit: %w", audit.operation, err)
	}
	return err
}

// completeCommandAuditNow is completeCommandAudit for a replay, which decides
// nothing and so has no instant of its own.
func completeCommandAuditNow(ctx context.Context, tx *sqlxTxWrapper, id model.AuditEventID, audit commandAudit) error {
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	return completeCommandAudit(ctx, tx, id, at, audit)
}
