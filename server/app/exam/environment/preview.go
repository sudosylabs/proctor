// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// MaxPreviewConnections bounds a single node's open connections per attempt.
// The execution host also enforces a per-grant limit across nodes.
const MaxPreviewConnections = 32

// DefaultPreviewUsageFlush is how often an open connection records what it
// moved when PreviewsDependencies.UsageFlush is zero.
const DefaultPreviewUsageFlush = 5 * time.Second

// previewUsageTimeout bounds recording one span of usage.
const previewUsageTimeout = 2 * time.Second

var (
	// ErrPreviewNotAllowed means the frozen policy does not include the port.
	ErrPreviewNotAllowed = errors.New("the Exam does not allow that preview port")
	// ErrPreviewLimit covers both the node and the grant limit.
	ErrPreviewLimit = errors.New("the preview connection limit is reached")
)

// PreviewsDependencies configures NewPreviews. Access and Usage are required.
type PreviewsDependencies struct {
	Access *Access
	Usage  store.AttemptEnvironmentStore
	// Now defaults to time.Now.
	Now func() time.Time
	// UsageFlush is how often an open connection records what it moved, so a
	// node that stops loses at most that much. Zero means
	// DefaultPreviewUsageFlush.
	UsageFlush time.Duration
	// Report receives metering errors. Nil drops them.
	Report func(model.ExamAttemptID, error)
}

// Previews serves the listeners a candidate can reach on the current grant.
// The connection count is local and includes pending dials.
type Previews struct {
	deps PreviewsDependencies
	mu   sync.Mutex
	open map[model.ExamAttemptID]int
}

// NewPreviews constructs the preview service for a node.
func NewPreviews(deps PreviewsDependencies) (*Previews, error) {
	if deps.Access == nil || deps.Usage == nil {
		return nil, errors.New("previews require environment access and usage storage")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.UsageFlush <= 0 {
		deps.UsageFlush = DefaultPreviewUsageFlush
	}
	return &Previews{deps: deps, open: make(map[model.ExamAttemptID]int)}, nil
}

// PreviewPort describes a listener and whether the frozen policy permits it.
type PreviewPort struct {
	ListeningPort
	Allowed bool
}

// ListPreviewPorts reads the candidate's listeners on the current grant.
func (p *Previews) ListPreviewPorts(ctx context.Context, inv invocation.Invocation, access CandidateAccess) ([]PreviewPort, error) {
	candidate, err := p.verify(ctx, inv, access)
	if err != nil {
		return nil, err
	}
	at, err := p.deps.Access.reach(ctx, candidate.AttemptID)
	if err != nil {
		return nil, previewEnvironmentFailure(err)
	}
	if at.row.Generation != candidate.Generation {
		return nil, previewEnvironmentFailure(ErrEnvironmentNotRunning)
	}
	listed, err := at.machine.ListPorts(ctx)
	if err != nil {
		return nil, previewEnvironmentFailure(err)
	}
	ports := make([]PreviewPort, len(listed))
	for i, port := range listed {
		ports[i] = PreviewPort{ListeningPort: port, Allowed: at.row.Preview.Allows(port.Port)}
	}
	return ports, nil
}

// OpenPreview checks the frozen policy before dialing under the control fence.
func (p *Previews) OpenPreview(ctx context.Context, inv invocation.Invocation, access CandidateAccess, port int) (*PreviewConn, error) {
	candidate, err := p.verify(ctx, inv, access)
	if err != nil {
		return nil, err
	}
	at, err := p.deps.Access.reach(ctx, candidate.AttemptID)
	if err != nil {
		return nil, previewFailure(err)
	}
	if at.row.Generation != candidate.Generation {
		return nil, previewFailure(ErrEnvironmentNotRunning)
	}
	if !at.row.Preview.Allows(port) {
		return nil, previewFailure(ErrPreviewNotAllowed)
	}
	attemptID := candidate.AttemptID
	if !p.reserve(attemptID) {
		return nil, previewFailure(ErrPreviewLimit)
	}
	var conn PortConn
	err = p.deps.Access.fenced(ctx, &at, func(fence Fence) error {
		if at.row.Generation != candidate.Generation {
			return ErrEnvironmentNotRunning
		}
		var dialErr error
		conn, dialErr = at.machine.ConnectPort(ctx, fence, port)
		return dialErr
	})
	if err != nil {
		p.release(attemptID)
		return nil, previewFailure(err)
	}
	c := &PreviewConn{conn: conn, previews: p, at: at, inv: inv, access: access, port: port,
		since: p.deps.Now(), stop: make(chan struct{}), metered: make(chan struct{})}
	go c.meter()
	return c, nil
}

func (p *Previews) verify(ctx context.Context, inv invocation.Invocation, access CandidateAccess) (CandidateAttempt, error) {
	if p == nil {
		return CandidateAttempt{}, apperror.New("exam.attempt.environment_unavailable")
	}
	return p.deps.Access.verify(ctx, inv, access)
}

func (p *Previews) reserve(attemptID model.ExamAttemptID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open[attemptID] >= MaxPreviewConnections {
		return false
	}
	p.open[attemptID]++
	return true
}

func (p *Previews) release(attemptID model.ExamAttemptID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open[attemptID]--
	if p.open[attemptID] == 0 {
		delete(p.open, attemptID)
	}
}

// PreviewConn is the candidate's connection to one port on one incarnation.
type PreviewConn struct {
	conn     PortConn
	previews *Previews
	at       reached
	inv      invocation.Invocation
	access   CandidateAccess
	once     sync.Once
	closeErr error
	port     int
	// Close first interrupts the connection, then waits for in-flight
	// reads and writes to count the bytes they transferred.
	ioMu     sync.RWMutex
	bytesIn  atomic.Int64
	bytesOut atomic.Int64

	// Usage is recorded in spans: what moved since the last recorded one.
	usageMu     sync.Mutex
	since       time.Time
	counted     bool // the connection itself is recorded
	recordedIn  int64
	recordedOut int64
	sealed      bool // the store refuses further usage
	stop        chan struct{}
	metered     chan struct{}
}

// Read transfers bytes out of the guest to the candidate.
func (c *PreviewConn) Read(p []byte) (int, error) {
	c.ioMu.RLock()
	defer c.ioMu.RUnlock()
	n, err := c.conn.Read(p)
	c.bytesOut.Add(int64(n))
	return n, err
}

// Write transfers bytes in from the candidate to the guest.
func (c *PreviewConn) Write(p []byte) (int, error) {
	c.ioMu.RLock()
	defer c.ioMu.RUnlock()
	n, err := c.conn.Write(p)
	c.bytesIn.Add(int64(n))
	return n, err
}

// CloseWrite forwards EOF to the guest while leaving its response readable.
func (c *PreviewConn) CloseWrite() error { return c.conn.CloseWrite() }

// Close interrupts both directions, returns the node's connection slot and
// records what the connection moved since its last recorded span.
func (c *PreviewConn) Close() error {
	c.once.Do(func() {
		c.closeErr = c.conn.Close()
		c.previews.release(c.at.row.AttemptID)
		// In-flight reads and writes count their bytes before metering stops.
		c.ioMu.Lock()
		close(c.stop)
		c.ioMu.Unlock()
		<-c.metered
		c.recordUsage()
	})
	return c.closeErr
}

// meter records the connection's usage every UsageFlush until Close.
func (c *PreviewConn) meter() {
	defer close(c.metered)
	ticker := time.NewTicker(c.previews.deps.UsageFlush)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			c.recordUsage()
		}
	}
}

// recordUsage records what moved since the last recorded span, and the
// connection itself the first time. A span the store refuses for the seal
// ends recording; any other failure keeps the span for the next attempt.
func (c *PreviewConn) recordUsage() {
	c.usageMu.Lock()
	defer c.usageMu.Unlock()
	bytesIn, bytesOut := c.bytesIn.Load(), c.bytesOut.Load()
	if c.sealed || (c.counted && bytesIn == c.recordedIn && bytesOut == c.recordedOut) {
		return
	}
	deps := c.previews.deps
	now := deps.Now()
	attemptID := c.at.row.AttemptID
	ctx, cancel := context.WithTimeout(context.Background(), previewUsageTimeout)
	defer cancel()
	err := deps.Usage.AddPreviewUsage(ctx, &store.PreviewUsage{AttemptID: attemptID, Port: c.port,
		Opened: !c.counted, BytesIn: bytesIn - c.recordedIn, BytesOut: bytesOut - c.recordedOut, From: c.since, To: now})
	switch {
	case err == nil:
		c.counted, c.recordedIn, c.recordedOut, c.since = true, bytesIn, bytesOut, now
	case store.IsConflict(err):
		c.sealed = true
	default:
		if deps.Report != nil {
			deps.Report(attemptID, err)
		}
	}
}

// Check reports ErrAccessEnded once the candidate's access or the running grant
// the stream was opened on is gone. Other errors mean neither could be judged.
func (c *PreviewConn) Check(ctx context.Context) error {
	access := c.previews.deps.Access
	if err := access.recheck(ctx, c.inv, c.access); err != nil {
		return err
	}
	row, err := access.environment(ctx, c.at.row.AttemptID)
	if err != nil {
		return fmt.Errorf("read the attempt environment: %w", err)
	}
	if row.Desired != model.AttemptEnvironmentDesiredRunning || row.State != model.AttemptEnvironmentRunning ||
		row.GrantID != c.at.row.GrantID || row.Epoch != c.at.row.Epoch || row.Generation != c.at.row.Generation {
		return ErrAccessEnded
	}
	return nil
}

// PreviewAccessEnded recognizes host-initiated stream termination before
// the next candidate access check.
func PreviewAccessEnded(err error) bool {
	return errors.Is(err, ErrMachineFrozen) || errors.Is(err, ErrMachineRevoked) || errors.Is(err, ErrMachineLost)
}

func previewFailure(err error) error {
	switch {
	case errors.Is(err, ErrPreviewNotAllowed):
		return apperror.New("exam.attempt.preview_not_allowed").Wrap(err)
	case errors.Is(err, ErrPreviewLimit), errors.Is(err, ErrMachineBusy):
		return apperror.New("exam.attempt.preview_limit_reached").Wrap(ErrPreviewLimit)
	case errors.Is(err, ErrPortRefused):
		return apperror.New("exam.attempt.preview_port_closed").Wrap(err)
	default:
		return previewEnvironmentFailure(err)
	}
}

func previewEnvironmentFailure(err error) error {
	switch {
	case errors.Is(err, ErrNoEnvironment):
		return apperror.New("exam.attempt.environment_not_found").Wrap(err)
	case errors.Is(err, ErrEnvironmentNotRunning), errors.Is(err, ErrTerminalEnded), PreviewAccessEnded(err):
		return apperror.New("exam.attempt.environment_not_running").Wrap(err)
	case errors.Is(err, context.Canceled):
		return err
	default:
		return apperror.New("exam.attempt.environment_unavailable").Wrap(err)
	}
}
