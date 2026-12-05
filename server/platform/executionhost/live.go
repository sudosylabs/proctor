// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package executionhost

import (
	"context"
	"sync"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/config"
)

// Hosts retains each revision while a caller is using it. Equal host configurations
// across revisions share one client and readiness cache.
type Hosts struct {
	mu         sync.Mutex
	clientMu   sync.Mutex
	current    int64
	pools      map[int64]*hostPool
	clients    map[config.ExecutionHost]*host
	dial       Dialer
	unisolated bool
	closed     bool
	history    func(context.Context, int64) ([]config.ExecutionHost, error)
}

func New(cfg Config) (*Hosts, error) {
	h := &Hosts{pools: make(map[int64]*hostPool), clients: make(map[config.ExecutionHost]*host), current: cfg.Revision,
		dial: cfg.Dial, unisolated: cfg.AllowUnisolated, history: cfg.History}
	_, err := h.addPool(cfg.Revision, cfg.Hosts)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// addPool and retire run under mu. clientMu protects shared dial and readiness state.
func (h *Hosts) addPool(rev int64, configs []config.ExecutionHost) (*hostPool, error) {
	p, err := newPool(Config{Hosts: configs, Dial: h.dial, AllowUnisolated: h.unisolated})
	if err != nil {
		return nil, err
	}
	p.mu = &h.clientMu
	p.revision = rev
	for name, target := range p.byName {
		if shared := h.clients[target.config]; shared != nil {
			target = shared
			p.byName[name] = shared
		} else {
			h.clients[target.config] = target
		}
		target.pools++
	}
	h.pools[rev] = p
	return p, nil
}
func (h *Hosts) retire(p *hostPool) {
	if p == nil || p.closed || !h.closed && (p.revision == h.current || p.users != 0) {
		return
	}
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	p.closed = true
	delete(h.pools, p.revision)
	for _, target := range p.byName {
		target.pools--
		if target.pools == 0 {
			delete(h.clients, target.config)
			closeClient(target.client)
			target.client = nil
		}
	}
}
func (h *Hosts) release(p *hostPool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p.users--
	h.retire(p)
}

// Apply redirects placements. Earlier revisions can be reloaded for draining grants.
func (h *Hosts) Apply(revision int64, configs []config.ExecutionHost) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return environment.ErrHostUnavailable
	}
	if h.pools[revision] == nil {
		if _, err := h.addPool(revision, configs); err != nil {
			return err
		}
	}
	old := h.pools[h.current]
	h.current = revision
	h.retire(old)
	return nil
}
func (h *Hosts) Reports(ctx context.Context) []environment.HostReport {
	h.mu.Lock()
	p := h.pools[h.current]
	if p == nil {
		h.mu.Unlock()
		return nil
	}
	p.users++
	h.mu.Unlock()
	defer h.release(p)
	reports := p.Reports(ctx)
	for i := range reports {
		reports[i].Revision = p.revision
	}
	return reports
}

// Inventory lists all hosts in the current revision, including hosts that did not answer.
func (h *Hosts) Inventory(ctx context.Context) []environment.HostStatus {
	h.mu.Lock()
	p := h.pools[h.current]
	if p == nil {
		h.mu.Unlock()
		return []environment.HostStatus{}
	}
	// The probes hold the pool even after the read returns or settings change.
	p.users += len(p.order)
	h.mu.Unlock()

	wait, cancel := context.WithTimeout(ctx, inventoryWait)
	defer cancel()
	type answer struct {
		index  int
		report environment.HostReport
	}
	answers := make(chan answer, len(p.order))
	statuses := make([]environment.HostStatus, len(p.order))
	for index, name := range p.order {
		statuses[index].Name = name
		statuses[index].Revision = p.revision
		go func() {
			defer h.release(p)
			probe, stop := context.WithTimeout(context.WithoutCancel(ctx), readyTimeout)
			defer stop()
			target := p.byName[name]
			// Concurrent inventory reads share readiness work through the cache.
			target.inventoryMu.Lock()
			defer target.inventoryMu.Unlock()
			if probe.Err() != nil {
				answers <- answer{index: index}
				return
			}
			report, ok := p.ready(probe, name)
			if !ok {
				answers <- answer{index: index}
				return
			}
			view := toReport(name, report)
			view.Revision = p.revision
			answers <- answer{index: index, report: view}
		}()
	}

	for range statuses {
		select {
		case received := <-answers:
			if received.report.Name != "" {
				statuses[received.index] = environment.HostStatus{HostReport: received.report, Reachable: true}
			}
		case <-wait.Done():
			return statuses
		}
	}
	return statuses
}

func (h *Hosts) acquire(ctx context.Context, grant environment.GrantRef, newPlacement bool) (*hostPool, error) {
	rev := grant.Revision
	h.mu.Lock()
	if h.closed || newPlacement && rev != h.current {
		h.mu.Unlock()
		return nil, environment.ErrHostUnavailable
	}
	p := h.pools[rev]
	if p != nil {
		p = h.holdGrant(p, grant.Host)
		h.mu.Unlock()
		return p, nil
	}
	h.mu.Unlock()
	if h.history == nil {
		return nil, environment.ErrHostUnavailable
	}
	configs, err := h.history(ctx, rev)
	if err != nil {
		return nil, environment.ErrHostUnavailable
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || newPlacement && rev != h.current {
		return nil, environment.ErrHostUnavailable
	}
	if p = h.pools[rev]; p == nil {
		p, err = h.addPool(rev, configs)
		if err != nil {
			return nil, err
		}
	}
	return h.holdGrant(p, grant.Host), nil
}

// A host at the original endpoint still owns the grant after a key rotation.
func (h *Hosts) currentEndpoint(target *host) *host {
	if target == nil || h.closed {
		return nil
	}
	c := h.pools[h.current].byName[target.config.Name]
	if c == nil || c.config.Address != target.config.Address || c.config.ServerName != target.config.ServerName {
		return nil
	}
	return c
}

func (h *Hosts) holdGrant(p *hostPool, name string) *hostPool {
	if h.currentEndpoint(p.byName[name]) != nil && p.revision != h.current {
		current := h.pools[h.current]
		current.users++
		h.retire(p)
		return current
	}
	p.users++
	return p
}

func (h *Hosts) Ensure(ctx context.Context, g environment.GrantRef, spec environment.MachineSpec) (environment.Machine, error) {
	p, err := h.acquire(ctx, g, spec.NewPlacement)
	if err != nil {
		return nil, err
	}
	m, err := p.Ensure(ctx, g, spec)
	if err != nil {
		h.release(p)
		return nil, err
	}
	release := sync.OnceFunc(func() { h.release(p) })
	stop := context.AfterFunc(ctx, release)
	target := p.byName[g.Host]
	m.needsReconnect = func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		current := h.currentEndpoint(target)
		return current != nil && current != target
	}
	m.release = func() { stop(); release() }
	return m, nil
}

func (h *Hosts) Revoke(ctx context.Context, g environment.GrantRef) error {
	p, err := h.acquire(ctx, g, false)
	if err != nil {
		return err
	}
	defer h.release(p)
	return p.Revoke(ctx, g)
}

type heldWatch struct {
	environment.GrantWatch
	release func()
}

func (w heldWatch) Close() error {
	defer w.release()
	return w.GrantWatch.Close()
}
func (h *Hosts) WatchGrant(ctx context.Context, g environment.GrantRef) (environment.GrantWatch, error) {
	p, err := h.acquire(ctx, g, false)
	if err != nil {
		return nil, err
	}
	w, err := p.WatchGrant(ctx, g)
	if err != nil {
		h.release(p)
		return nil, err
	}
	return heldWatch{w, sync.OnceFunc(func() { h.release(p) })}, nil
}
func (h *Hosts) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for _, p := range h.pools {
		h.retire(p)
	}
	return nil
}
