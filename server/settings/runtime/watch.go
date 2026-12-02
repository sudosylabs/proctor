// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package settingsruntime

import (
	"context"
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
	seen             map[string]int64
	pending          map[string]bool
	pollInterval     time.Duration
	cancel           context.CancelFunc
	done             chan struct{}
}

func NewWatcher(persistence store.SettingsStore, sealer *settings.SettingsSealer,
	configuration *config.Store, notifications Notifications, logger *logging.Logger,
	node store.SettingsNode, advertiseAddress func() string, initial Snapshot,
) *Watcher {
	node.AppliedRevisions = initial.Applied
	return &Watcher{
		persistence: persistence, sealer: sealer, configuration: configuration,
		notifications: notifications, logger: logger, node: node, advertiseAddress: advertiseAddress,
		seen: initial.Current, pending: make(map[string]bool), pollInterval: settingsPollInterval,
	}
}

// Start publishes the initial status when the node has a serving lease.
func (w *Watcher) Start(ctx context.Context) error {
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
	snapshot, err := Load(ctx, w.persistence, w.sealer)
	if err != nil {
		return err
	}
	for _, category := range config.Categories() {
		name := string(category)
		revision := snapshot.Current[name]
		if revision <= w.seen[name] {
			continue
		}
		if snapshot.Applied[name] != revision {
			w.logger.ErrorContext(ctx, "configuration revision failed validation",
				logging.String("category", name), logging.Int64("current_revision", revision),
				logging.Int64("applied_revision", w.node.AppliedRevisions[name]))
			w.seen[name] = revision
			continue
		}
		candidate := w.configuration.GetPersisted()
		if err := copyCategory(category, &candidate, snapshot.Config); err != nil {
			return err
		}
		result, err := w.configuration.ApplyReload(candidate)
		if err != nil {
			w.logger.ErrorContext(ctx, "configuration revision could not be applied",
				logging.String("category", name), logging.Int64("current_revision", revision))
			continue
		}
		w.seen[name] = revision
		w.pending[name] = slices.ContainsFunc(result.RestartRequired, func(path string) bool {
			return path == name || strings.HasPrefix(path, name+".")
		})
		if !w.pending[name] {
			w.node.AppliedRevisions[name] = revision
		}
	}
	return w.record(ctx)
}

func (w *Watcher) record(ctx context.Context) error {
	w.node.RestartPending = w.node.RestartPending[:0]
	for _, category := range config.Categories() {
		if w.pending[string(category)] {
			w.node.RestartPending = append(w.node.RestartPending, string(category))
		}
	}
	if err := w.persistence.UpsertNode(ctx, &w.node); err != nil {
		return err
	}
	return w.persistence.DeleteInactiveNodes(ctx)
}
