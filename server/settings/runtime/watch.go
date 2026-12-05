// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package runtime

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

const settingsPollInterval = 30 * time.Second

// Notifications listens on a dedicated PostgreSQL connection. A wake is a
// hint to reread the current revisions and may cover more than one category.
type Notifications interface {
	ListenSettings(context.Context, func()) error
}

type Watcher struct {
	persistence      store.SettingsStore
	sealer           *settings.SettingsSealer
	configuration    *config.Store
	notifications    Notifications
	logger           *logging.Logger
	node             store.SettingsNode
	advertiseAddress func() string
	selected         map[string]int64
	fallbacks        []Fallback
	pending          map[string]bool
	pollInterval     time.Duration
	cancel           context.CancelFunc
	done             chan struct{}
}

func NewWatcher(persistence store.SettingsStore, sealer *settings.SettingsSealer,
	configuration *config.Store, notifications Notifications, logger *logging.Logger,
	node store.SettingsNode, advertiseAddress func() string, initial Snapshot,
) *Watcher {
	node.AppliedRevisions = maps.Clone(initial.Applied)
	node.SettingsKeyID = sealer.SettingsKeyID()
	return &Watcher{
		persistence: persistence, sealer: sealer, configuration: configuration,
		notifications: notifications, logger: logger, node: node, advertiseAddress: advertiseAddress,
		selected: maps.Clone(initial.Applied), fallbacks: initial.Fallbacks, pending: make(map[string]bool), pollInterval: settingsPollInterval,
	}
}

// Start publishes the initial status when the node has a serving lease.
func (w *Watcher) Start(ctx context.Context) error {
	if err := ReloadDataKey(ctx, w.persistence, w.sealer); err != nil {
		return err
	}
	if w.advertiseAddress != nil {
		w.node.AdvertiseAddress = w.advertiseAddress()
	}
	if err := w.record(ctx); err != nil {
		return err
	}
	run, cancel := context.WithCancel(ctx)
	w.cancel = cancel
	w.done = make(chan struct{})
	go w.run(run)
	return nil
}

// Close waits for the dedicated listener and any in-flight database read.
func (w *Watcher) Close() error {
	if w == nil || w.cancel == nil {
		return nil
	}
	w.cancel()
	<-w.done
	return nil
}

func (w *Watcher) run(ctx context.Context) {
	defer close(w.done)
	wake := make(chan struct{}, 1)
	var listener sync.WaitGroup
	if w.notifications != nil {
		listener.Go(func() {
			if err := w.notifications.ListenSettings(ctx, func() {
				select {
				case wake <- struct{}{}:
				default:
				}
			}); err != nil && ctx.Err() == nil {
				w.logger.WarnContext(ctx, "settings notifications unavailable; polling continues")
			}
		})
	}
	defer listener.Wait()
	poll := time.NewTimer(w.nextPoll())
	defer poll.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			poll.Reset(w.nextPoll())
		case <-wake:
		}
		if err := w.refresh(ctx); err != nil && ctx.Err() == nil {
			w.logger.WarnContext(ctx, "could not refresh installation settings")
		}
	}
}

func (w *Watcher) nextPoll() time.Duration {
	return time.Duration(float64(w.pollInterval) * (0.8 + 0.4*rand.Float64())) //nolint:gosec // No security decision depends on polling jitter.
}

func (w *Watcher) refresh(ctx context.Context) error {
	if err := ReloadDataKey(ctx, w.persistence, w.sealer); err != nil {
		return err
	}
	snapshot, err := Load(ctx, w.persistence, w.sealer)
	if err != nil {
		return err
	}
	w.node.ApplyErrors = make(map[string]string)
	if !maps.Equal(w.selected, snapshot.Applied) {
		w.applySnapshot(ctx, snapshot)
	}
	for _, fallback := range snapshot.Fallbacks {
		if !slices.Contains(w.fallbacks, fallback) {
			name := string(fallback.Category)
			w.logger.ErrorContext(ctx, "configuration revision failed validation",
				logging.String("category", name), logging.Int64("current_revision", fallback.Current),
				logging.Int64("applied_revision", w.node.AppliedRevisions[name]))
		}
	}
	w.fallbacks = snapshot.Fallbacks
	return w.record(ctx)
}

func (w *Watcher) applySnapshot(ctx context.Context, snapshot Snapshot) {
	running := w.configuration.Get()
	desired := snapshot.Config
	for {
		result, err := w.configuration.ApplyReload(desired)
		for _, category := range config.Categories() {
			name := string(category)
			w.pending[name] = slices.ContainsFunc(result.RestartRequired, func(path string) bool {
				return path == name || strings.HasPrefix(path, name+".")
			})
		}
		if err == nil {
			for name, revision := range snapshot.Applied {
				if _, held := w.node.ApplyErrors[name]; held {
					continue
				}
				w.selected[name] = revision
				if !w.pending[name] {
					w.node.AppliedRevisions[name] = revision
				}
			}
			return
		}
		w.logger.ErrorContext(ctx, "configuration revision could not be applied")
		failure, known := errors.AsType[*config.ApplyError](err)
		if known && w.node.ApplyErrors[string(failure.Category)] == "" {
			w.node.ApplyErrors[string(failure.Category)] = "settings.apply_failed"
			// A rejected listener keeps its working value. Retry unrelated
			// revisions only if their dependencies still form a valid configuration.
			old, readErr := failure.Category.Document(running)
			if readErr == nil && failure.Category.Decode(&desired, old) == nil && desired.Validate() == nil {
				continue
			}
		}
		heldCategory := len(w.node.ApplyErrors) > 0
		for name, revision := range snapshot.Applied {
			if w.selected[name] != revision && (!w.pending[name] || heldCategory) {
				w.node.ApplyErrors[name] = "settings.apply_failed"
			}
		}
		return
	}
}

func (w *Watcher) record(ctx context.Context) error {
	w.node.DataKeyID = w.sealer.DataKeyID()
	w.node.RestartPending = w.node.RestartPending[:0]
	for _, category := range config.Categories() {
		if w.pending[string(category)] {
			w.node.RestartPending = append(w.node.RestartPending, string(category))
		}
	}
	w.node.Fallbacks = make([]store.SettingsFallback, 0, len(w.fallbacks))
	for _, fallback := range w.fallbacks {
		name := string(fallback.Category)
		w.node.Fallbacks = append(w.node.Fallbacks, store.SettingsFallback{Category: name,
			CurrentRevision: fallback.Current, AppliedRevision: w.node.AppliedRevisions[name]})
	}
	if err := w.persistence.UpsertNode(ctx, &w.node); err != nil {
		return err
	}
	return w.persistence.DeleteForgottenNodes(ctx)
}
