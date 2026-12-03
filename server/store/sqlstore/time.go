// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// Time SQL adapters map domain time.Time / OptionalTime onto PostgreSQL
// timestamptz columns (nullable via sql.NullTime).

// DatabaseNow reads the Store's PostgreSQL clock.
func (ss *SQLStore) DatabaseNow(ctx context.Context) (time.Time, error) {
	return databaseWallTime(ctx, ss.GetMaster())
}

// sqlClockNow records timestamps and can time decisions once their locks are held.
const sqlClockNow = "(clock_timestamp() + ? * interval '1 microsecond')"

// TestClockOffset advances a test's Stores relative to PostgreSQL's clock.
type TestClockOffset struct {
	nanoseconds atomic.Int64
}

// AdvanceClock moves the configured test clock forward. Production Stores have no offset.
func (ss *SQLStore) AdvanceClock(d time.Duration) error {
	offset := ss.settings.ClockOffset
	if offset == nil {
		return errors.New("store has no test clock offset")
	}
	if d <= 0 {
		return errors.New("clock advance must be positive")
	}
	if d%time.Microsecond != 0 {
		return errors.New("clock advance must be a whole number of microseconds")
	}
	for {
		current := offset.nanoseconds.Load()
		if int64(d) > math.MaxInt64-current {
			return errors.New("clock offset would overflow")
		}
		if offset.nanoseconds.CompareAndSwap(current, current+int64(d)) {
			return nil
		}
	}
}

type storeClock struct {
	offset *TestClockOffset
}

func (c storeClock) offsetMicroseconds() int64 {
	if c.offset == nil {
		return 0
	}
	return time.Duration(c.offset.nanoseconds.Load()).Microseconds()
}

func (c storeClock) read(ctx context.Context, executor sqlxExecutor) (time.Time, error) {
	var now time.Time
	if err := executor.Get(ctx, &now, `SELECT clock_timestamp()`); err != nil {
		return time.Time{}, fmt.Errorf("read database wall time: %w", err)
	}
	return now.Add(time.Duration(c.offsetMicroseconds()) * time.Microsecond).UTC(), nil
}

// databaseWallTime reads through the executor that owns the operation's locks.
func databaseWallTime(ctx context.Context, executor sqlxExecutor) (time.Time, error) {
	return executor.clock().read(ctx, executor)
}

// NullTimeFromOptional maps OptionalTime onto database/sql.NullTime.
func NullTimeFromOptional(value model.OptionalTime) sql.NullTime {
	if !value.Valid {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: model.TimeUTC(value.Time), Valid: true}
}

// OptionalTimeFromNullTime maps sql.NullTime onto OptionalTime.
func OptionalTimeFromNullTime(value sql.NullTime) model.OptionalTime {
	if !value.Valid {
		return model.OptionalTime{}
	}
	return model.OptionalTimeFrom(value.Time)
}

// NullTimeFromTime represents an unknown instant (zero) as SQL NULL.
func NullTimeFromTime(value time.Time) sql.NullTime {
	return sql.NullTime{Time: model.TimeUTC(value), Valid: !value.IsZero()}
}

// TimeFromNullTime maps sql.NullTime onto time.Time. NULL becomes zero.
func TimeFromNullTime(value sql.NullTime) time.Time {
	if !value.Valid {
		return time.Time{}
	}
	return model.TimeUTC(value.Time)
}

// UTCTime normalizes a non-zero time to UTC microseconds for row writes.
func UTCTime(value time.Time) time.Time {
	return model.TimeUTC(value)
}

// latestTime returns the later of a row's persisted modification time and a
// requested mutation instant, matching SQL GREATEST(updated_at, ?) so a
// returned model reports the stored value.
func latestTime(persisted, requested time.Time) time.Time {
	if requested.After(persisted) {
		return UTCTime(requested)
	}
	return UTCTime(persisted)
}

// transitionInstant returns the instant recorded for one PostgreSQL-timed
// transition. PostgreSQL time still makes every validity decision, but rows
// created by a node whose clock leads the database must not record a
// transition that precedes their own lifecycle, so the instant is raised to
// the latest such floor. Like every Store instant it keeps microseconds.
func transitionInstant(databaseNow time.Time, floors ...time.Time) time.Time {
	at := UTCTime(databaseNow)
	for _, floor := range floors {
		if floor = UTCTime(floor); floor.After(at) {
			at = floor
		}
	}
	return at
}

// deliveryTransitionInstant is transitionInstant for a Desktop delivery
// document, whose instants are whole milliseconds: the instant is truncated to
// the millisecond and a floor raises it to the next millisecond at or after it.
func deliveryTransitionInstant(databaseNow time.Time, floors ...time.Time) time.Time {
	at := UTCTime(databaseNow).Truncate(time.Millisecond)
	for _, floor := range floors {
		floor = UTCTime(floor)
		if floor.After(at) {
			at = floor.Truncate(time.Millisecond)
			if at.Before(floor) {
				at = at.Add(time.Millisecond)
			}
		}
	}
	return at
}
