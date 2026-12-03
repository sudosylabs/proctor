// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package filecontent

import (
	"context"
	"errors"
	"io"
	"time"
)

type workCapacityError struct{}

func (workCapacityError) Error() string         { return "file content: processing capacity is unavailable" }
func (workCapacityError) WorkCapacityExceeded() {}

// ErrWorkCapacity means no processing slot is currently available. Callers may
// retry; the rejected operation has not consumed input or written content.
var ErrWorkCapacity error = workCapacityError{}

// SetWorkLimit resizes admission without interrupting an operation that already holds a slot.
func (c *Content) SetWorkLimit(limit int) error {
	if limit <= 0 {
		return errors.New("file content maximum concurrent operations must be positive")
	}
	c.workMu.Lock()
	c.limit = limit
	c.workMu.Unlock()
	return nil
}

func (c *Content) beginWork(ctx context.Context) (func(), error) {
	c.workMu.Lock()
	if err := ctx.Err(); err != nil {
		c.workMu.Unlock()
		return nil, err
	}
	if c.active >= c.limit {
		c.workMu.Unlock()
		if c.recorder != nil {
			c.recorder.Rejected()
		}
		return nil, ErrWorkCapacity
	}
	c.active++
	c.workMu.Unlock()
	started := time.Now()
	if c.recorder != nil {
		c.recorder.Started()
	}
	return func() {
		if c.recorder != nil {
			c.recorder.Finished(time.Since(started))
		}
		c.workMu.Lock()
		c.active--
		c.workMu.Unlock()
	}, nil
}

// Cancellation can stop between reads, but it never releases the slot while
// an underlying synchronous reader, codec, parser, or VFS call is still running.
type workReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r workReader) Read(body []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(body)
}

// Validators may rewind their spool and ask for large reads, so each read is
// capped to observe cancellation between bounded amounts of input. CPU work
// inside a codec is still not interruptible, and the caller keeps the slot.
type workReadSeeker struct {
	ctx    context.Context
	reader io.ReadSeeker
}

func (r workReadSeeker) Read(body []byte) (int, error) {
	return (workReader{ctx: r.ctx, reader: r.reader}).Read(body[:min(len(body), examResourceCopyBuffer)])
}

func (r workReadSeeker) Seek(offset int64, whence int) (int64, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Seek(offset, whence)
}
