// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package administration

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/app/invocation"
)

const (
	// assistantModelLimit bounds a provider's list; a picker never needs more.
	assistantModelLimit = 1000
	// assistantModelTTL keeps a provider's answer briefly, so opening the
	// picker repeatedly costs the provider one request a minute.
	assistantModelTTL = time.Minute
)

// ListAssistantProviders returns the configured providers in settings order,
// the same set CreateAssistantProfile accepts.
func (s *Service) ListAssistantProviders(ctx context.Context, inv invocation.Invocation) ([]assistant.Provider, error) {
	if _, _, err := s.authorizeAssistantProfiles(ctx, inv); err != nil {
		return nil, err
	}
	return s.assistantSettings().Providers, nil
}

// ListAssistantModels asks a configured provider which models it serves,
// sorted by ID. The list only helps people pick; profiles accept any model ID.
func (s *Service) ListAssistantModels(ctx context.Context, inv invocation.Invocation, provider string) ([]assistant.Model, error) {
	if _, _, err := s.authorizeAssistantProfiles(ctx, inv); err != nil {
		return nil, err
	}
	settings := s.assistantSettings()
	if !slices.ContainsFunc(settings.Providers, func(configured assistant.Provider) bool { return configured.Name == provider }) {
		return nil, apperror.New("assistant_provider.not_found")
	}
	lister, ok := settings.Gateway.(assistant.ModelLister)
	if !ok {
		return nil, apperror.New("assistant_provider.unavailable")
	}
	models, err := s.assistantModels.list(ctx, lister, provider)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The provider's own error text stays out of the response and logs.
		return nil, apperror.New("assistant_provider.unavailable")
	}
	return models, nil
}

func (s *Service) assistantSettings() assistant.ProviderSettings {
	if s.currentAssistant == nil {
		return assistant.ProviderSettings{}
	}
	return s.currentAssistant()
}

// assistantModelCache holds each provider's last answer on this node and
// lets one request per provider be in flight. A settings change builds a new
// gateway, so its lister is part of the key and old answers are dropped.
type assistantModelCache struct {
	now     func() time.Time
	mu      sync.Mutex
	entries map[assistantModelKey]*assistantModelEntry
}

type assistantModelKey struct {
	lister   assistant.ModelLister
	provider string
}

type assistantModelEntry struct {
	done    chan struct{}
	models  []assistant.Model
	err     error
	fetched time.Time
}

func newAssistantModelCache(now func() time.Time) *assistantModelCache {
	return &assistantModelCache{now: now, entries: map[assistantModelKey]*assistantModelEntry{}}
}

func (c *assistantModelCache) list(ctx context.Context, lister assistant.ModelLister, provider string) ([]assistant.Model, error) {
	key := assistantModelKey{lister: lister, provider: provider}
	c.mu.Lock()
	for stale := range c.entries {
		if stale.lister != lister {
			delete(c.entries, stale)
		}
	}
	entry := c.entries[key]
	leader := entry == nil || entry.expired(c.now())
	if leader {
		entry = &assistantModelEntry{done: make(chan struct{})}
		c.entries[key] = entry
	}
	c.mu.Unlock()

	if leader {
		// Waiting callers share this answer, so one caller leaving does not
		// cancel it; the gateway's own timeout bounds the request.
		models, err := lister.ListModels(context.WithoutCancel(ctx), provider)
		entry.models, entry.err, entry.fetched = boundedModels(models), err, c.now()
		close(entry.done)
	}
	select {
	case <-entry.done:
		return entry.models, entry.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// expired reports whether a finished entry should be asked again. A failure
// is never kept, so the next caller retries.
func (e *assistantModelEntry) expired(now time.Time) bool {
	select {
	case <-e.done:
		return e.err != nil || now.Sub(e.fetched) >= assistantModelTTL
	default:
		return false
	}
}

func boundedModels(models []assistant.Model) []assistant.Model {
	models = slices.Clone(models)
	slices.SortFunc(models, func(a, b assistant.Model) int { return cmp.Compare(a.ID, b.ID) })
	models = slices.CompactFunc(models, func(a, b assistant.Model) bool { return a.ID == b.ID })
	return models[:min(len(models), assistantModelLimit)]
}
