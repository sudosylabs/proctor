// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// DomainEventStore reads and retires domain-event outbox rows. It has no
// insert. The Go operation that causes a fact writes its outbox row and
// dispatch Job together with the domain mutation.
//
// Get returns ErrNotFound for an absent row, including one already delivered.
// Deleting an absent row succeeds, so a repeated or concurrent delivery cannot
// fail on it.
type DomainEventStore interface {
	// RecoverDispatches queues up to limit undelivered facts with an old
	// failed or canceled dispatch, or a dispatch no longer in Job history.
	RecoverDispatches(context.Context, int) (DomainEventRecovery, error)
	Get(context.Context, model.DomainEventID) (*model.DomainEvent, error)
	Delete(context.Context, model.DomainEventID) error
}

// DomainEventRecovery reports one recovery pass and the remaining outbox.
type DomainEventRecovery struct {
	Queued   int
	Parked   int64
	OldestAt time.Time
}
