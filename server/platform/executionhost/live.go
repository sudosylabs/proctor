// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package executionhost

import (
	"context"
	"errors"
	"sync"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/config"
)

// Hosts places machines on the active pool. Existing grants retain the revision of their host credentials.
type Hosts struct {
	mu         sync.RWMutex
	current    int64
	pools      map[int64]*hostPool
	dial       Dialer
	unisolated bool
	closed     bool
	history    func(context.Context, int64) ([]config.ExecutionHost, error)
}

// New prepares the initial host pool. Hosts are dialed on first use.
func New(cfg Config) (*Hosts, error) {
	pool, err := newPool(cfg)
	if err != nil {
		return nil, err
	}
	return &Hosts{
		pools: map[int64]*hostPool{cfg.Revision: pool}, current: cfg.Revision,
		dial: cfg.Dial, unisolated: cfg.AllowUnisolated, history: cfg.History,
	}, nil
}

// Apply redirects placements. Earlier revisions remain reachable for draining grants.
func (h *Hosts) Apply(revision int64, configs []config.ExecutionHost) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return environment.ErrHostUnavailable
	}
	if h.pools[revision] == nil {
		pool, err := newPool(Config{Hosts: configs, Dial: h.dial, AllowUnisolated: h.unisolated})
		if err != nil {
			return err
		}
		h.pools[revision] = pool
	}
	h.current = revision
	return nil
}
func (h *Hosts) Reports(ctx context.Context) []environment.HostReport {
	h.mu.RLock()
	rev := h.current
	pool := h.pools[rev]
	h.mu.RUnlock()
	reports := pool.Reports(ctx)
	for i := range reports {
		reports[i].Revision = rev
	}
	return reports
}
func (h *Hosts) pool(ctx context.Context, rev int64, newPlacement bool) (*hostPool, error) {
	h.mu.RLock()
	closed, current, pool := h.closed, h.current, h.pools[rev]
	h.mu.RUnlock()
	if closed || (newPlacement && rev != current) {
		return nil, environment.ErrHostUnavailable
	}
	if pool != nil {
		return pool, nil
	}
	if h.history == nil {
		return nil, environment.ErrHostUnavailable
	}
	configs, err := h.history(ctx, rev)
	if err != nil {
		return nil, environment.ErrHostUnavailable
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || (newPlacement && rev != h.current) {
		return nil, environment.ErrHostUnavailable
	}
	if pool = h.pools[rev]; pool == nil {
		pool, err = newPool(Config{Hosts: configs, Dial: h.dial, AllowUnisolated: h.unisolated})
		if err != nil {
			return nil, err
		}
		h.pools[rev] = pool
	}
	return pool, nil
}
func (h *Hosts) Ensure(ctx context.Context, g environment.GrantRef, spec environment.MachineSpec) (environment.Machine, error) {
	p, err := h.pool(ctx, g.Revision, spec.NewPlacement)
	if err != nil {
		return nil, err
	}
	return p.Ensure(ctx, g, spec)
}
func (h *Hosts) Revoke(ctx context.Context, g environment.GrantRef) error {
	p, err := h.pool(ctx, g.Revision, false)
	if err != nil {
		return err
	}
	return p.Revoke(ctx, g)
}
func (h *Hosts) WatchGrant(ctx context.Context, g environment.GrantRef) (environment.GrantWatch, error) {
	p, err := h.pool(ctx, g.Revision, false)
	if err != nil {
		return nil, err
	}
	return p.WatchGrant(ctx, g)
}
func (h *Hosts) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	var err error
	for _, p := range h.pools {
		err = errors.Join(err, p.Close())
	}
	return err
}
