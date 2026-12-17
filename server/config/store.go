// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var ErrStoreClosed = errors.New("configuration store is closed")

// Listener applies a configuration change to one consumer. On error it must
// leave its consumer on old; the store then rolls back the listeners that
// already applied the change. It runs while the change is pending and must not
// call Set or Reload.
type Listener func(old, current Config) error

// ReloadResult reports what a successful Reload could not apply.
type ReloadResult struct {
	// RestartRequired are the paths of changed settings that apply only at
	// startup and so kept their running values.
	RestartRequired []string
}

type registeredListener struct {
	id       string
	listener Listener
}

type Store struct {
	operationMu sync.Mutex
	mu          sync.RWMutex
	backing     BackingStore
	persisted   Config
	current     Config
	listeners   []registeredListener
	nextID      uint64
	closed      bool
}

// NewRuntimeStore holds the validated snapshot read from PostgreSQL.
func NewRuntimeStore(cfg Config) (*Store, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Store{current: cfg.Clone(), persisted: cfg.Clone()}, nil
}

// NewStore uses an in-memory backing for tests of the listener chain.
func NewStore(ctx context.Context, backing BackingStore) (*Store, error) {
	if backing == nil {
		return nil, errors.New("configuration backing is required")
	}
	store := &Store{backing: backing}
	cfg, err := store.load(ctx)
	if err != nil {
		return nil, err
	}
	store.current, store.persisted = cfg.Clone(), cfg
	return store, nil
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current.Clone()
}

func (s *Store) GetPersisted() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.persisted.Clone()
}

func (s *Store) Describe() string {
	if s.backing == nil {
		return "postgresql"
	}
	return s.backing.String()
}

// Reload re-reads the backing source and applies live fields through the listeners.
func (s *Store) Reload(ctx context.Context) (ReloadResult, error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()

	candidate, err := s.load(ctx)
	if err != nil {
		return ReloadResult{}, err
	}
	return s.applyReload(candidate)
}

// ApplyReload applies live fields through the listeners and keeps the desired
// revision for comparison of fields that need a restart.
func (s *Store) ApplyReload(candidate Config) (ReloadResult, error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	return s.applyReload(candidate)
}

func (s *Store) applyReload(candidate Config) (ReloadResult, error) {
	s.mu.RLock()
	closed, running, listeners := s.closed, s.current.Clone(), s.copyListenersLocked()
	s.mu.RUnlock()
	if closed {
		return ReloadResult{}, ErrStoreClosed
	}
	effective := reloadable(running, candidate)
	var result ReloadResult
	for _, change := range Diff(effective, candidate) {
		result.RestartRequired = append(result.RestartRequired, change.Path)
	}
	if err := effective.Validate(); err != nil {
		return result, fmt.Errorf("validate reloaded configuration: %w", err)
	}
	if !reflect.DeepEqual(running, effective) {
		if err := applyListeners(listeners, running, effective); err != nil {
			return result, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ReloadResult{}, ErrStoreClosed
	}
	s.persisted = candidate.Clone()
	s.current = effective
	return result, nil
}

// liveFields indexes each category's live fields. A list or map is
// replaced as one field. Its entry descriptions describe changes within
// that value for preview and audit.
var liveFields = sync.OnceValue(func() map[Category][][]int {
	indices := map[Category][][]int{}
	for _, category := range DescribeSettings() {
		for _, field := range category.Fields {
			if field.Apply != SettingsLive || strings.ContainsAny(field.Path, "[*") {
				continue
			}
			var index []int
			typ := configType
			for name := range strings.SplitSeq(field.Path, ".") {
				member, _ := typ.FieldByName(name)
				index = append(index, member.Index...)
				typ = member.Type
			}
			indices[category.Category] = append(indices[category.Category], index)
		}
	}
	return indices
})

// reloadable is the running configuration with the candidate's live
// fields. The candidate was validated whole, but its live fields can depend
// on its restart fields, which keep their running values until a restart:
// metrics can take over the address the server leaves. When the whole mix
// is invalid, live changes apply category by category for as long as one
// still fits; a category whose change does not fit keeps its running values
// and waits for the restart with what it depends on. Without this, the
// invalid mix would fail every reload, and every later live change of any
// category would wait for the restart too.
func reloadable(running, candidate Config) Config {
	categories := Categories()
	if effective := withLive(running, candidate, categories...); effective.Validate() == nil {
		return effective
	}
	effective := running.Clone()
	for applied := true; applied; {
		applied = false
		for index := 0; index < len(categories); {
			if next := withLive(effective, candidate, categories[index]); next.Validate() == nil {
				effective, applied = next, true
				categories = slices.Delete(categories, index, index+1)
				continue
			}
			index++
		}
	}
	return effective
}

// withLive copies the candidate's live fields of categories into a copy of
// base.
func withLive(base, candidate Config, categories ...Category) Config {
	result := base.Clone()
	to, from := reflect.ValueOf(&result).Elem(), reflect.ValueOf(candidate.Clone())
	for _, category := range categories {
		for _, index := range liveFields()[category] {
			to.FieldByIndex(index).Set(from.FieldByIndex(index))
		}
	}
	return result
}

// ApplyError identifies the category whose listener rejected a revision.
type ApplyError struct {
	Category Category
	cause    error
}

func (e *ApplyError) Error() string { return "could not apply settings category " + string(e.Category) }
func (e *ApplyError) Unwrap() error { return e.cause }

// AddCategoryListener identifies which component failed without publishing its error text.
func (s *Store) AddCategoryListener(category Category, listener Listener) string {
	field, ok := category.field()
	if !ok || listener == nil {
		return ""
	}
	return s.AddListener(func(old, current Config) error {
		if reflect.DeepEqual(reflect.ValueOf(old).FieldByIndex(field.Index).Interface(), reflect.ValueOf(current).FieldByIndex(field.Index).Interface()) {
			return nil
		}
		if err := listener(old, current); err != nil {
			return &ApplyError{Category: category, cause: err}
		}
		return nil
	})
}

func (s *Store) load(ctx context.Context) (Config, error) {
	if s.backing == nil {
		return Config{}, errors.New("configuration updates are read from PostgreSQL")
	}
	data, err := s.backing.Load(ctx)
	if err != nil {
		return Config{}, err
	}
	cfg := Default()
	if len(bytes.TrimSpace(data)) != 0 {
		if err := decodeStrict(data, &cfg); err != nil {
			return Config{}, err
		}
	}
	return cfg, cfg.Validate()
}

// Set persists candidate as the complete configuration. Listeners apply the
// change before it is saved, and a listener or save failure rolls them back.
func (s *Store) Set(ctx context.Context, candidate Config) (Config, Config, error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()

	s.mu.RLock()
	closed, old, listeners := s.closed, s.current.Clone(), s.copyListenersLocked()
	s.mu.RUnlock()
	if closed {
		return Config{}, Config{}, ErrStoreClosed
	}
	if s.backing == nil {
		return Config{}, Config{}, errors.New("configuration updates are written to PostgreSQL")
	}

	current := candidate.Clone()
	if err := current.Validate(); err != nil {
		return Config{}, Config{}, err
	}
	data, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return Config{}, Config{}, fmt.Errorf("encode configuration: %w", err)
	}
	data = append(data, '\n')
	changed := !reflect.DeepEqual(old, current)
	if changed {
		if err := applyListeners(listeners, old, current); err != nil {
			return Config{}, Config{}, err
		}
	}
	if err := s.backing.Save(ctx, data); err != nil {
		if changed {
			err = errors.Join(err, rollbackListeners(listeners, old, current))
		}
		return Config{}, Config{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.persisted = current.Clone()
	s.current = current.Clone()
	return old, current, nil
}

func (s *Store) AddListener(listener Listener) string {
	if listener == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ""
	}
	s.nextID++
	id := strconv.FormatUint(s.nextID, 10)
	s.listeners = append(s.listeners, registeredListener{id: id, listener: listener})
	return id
}

func (s *Store) RemoveListener(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = slices.DeleteFunc(s.listeners, func(registered registeredListener) bool { return registered.id == id })
}

func (s *Store) Close() error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.listeners = nil
	s.mu.Unlock()
	if s.backing == nil {
		return nil
	}
	return s.backing.Close()
}

func (s *Store) copyListenersLocked() []Listener {
	listeners := make([]Listener, 0, len(s.listeners))
	for _, registered := range s.listeners {
		listeners = append(listeners, registered.listener)
	}
	return listeners
}

// applyListeners runs in registration order; on failure it rolls back the
// listeners that already applied the change, in reverse order.
func applyListeners(listeners []Listener, old, current Config) error {
	for index, listener := range listeners {
		if err := listener(old.Clone(), current.Clone()); err != nil {
			return errors.Join(
				fmt.Errorf("apply configuration change: %w", err),
				rollbackListeners(listeners[:index], old, current),
			)
		}
	}
	return nil
}

func rollbackListeners(applied []Listener, old, current Config) error {
	var result error
	for index := len(applied) - 1; index >= 0; index-- {
		if err := applied[index](current.Clone(), old.Clone()); err != nil {
			result = errors.Join(result, fmt.Errorf("restore previous configuration: %w", err))
		}
	}
	return result
}

func decodeStrict(data []byte, target *Config) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("configuration must contain exactly one JSON object")
		}
		return fmt.Errorf("read trailing configuration data: %w", err)
	}
	return nil
}

type Change struct {
	Path string
}

func Diff(old, current Config) []Change {
	var paths []string
	diffValue(reflect.ValueOf(old), reflect.ValueOf(current), "", &paths)
	sort.Strings(paths)
	changes := make([]Change, 0, len(paths))
	for _, path := range paths {
		changes = append(changes, Change{Path: path})
	}
	return changes
}

func diffValue(old, current reflect.Value, prefix string, paths *[]string) {
	if old.Type() != current.Type() {
		*paths = append(*paths, prefix)
		return
	}
	if old.Kind() != reflect.Struct || old.Type() == reflect.TypeOf(Duration{}) {
		if !reflect.DeepEqual(old.Interface(), current.Interface()) {
			*paths = append(*paths, prefix)
		}
		return
	}
	for index := 0; index < old.NumField(); index++ {
		field := old.Type().Field(index)
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "" {
			name = field.Name
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		diffValue(old.Field(index), current.Field(index), path, paths)
	}
}
