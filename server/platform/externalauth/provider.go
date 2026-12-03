// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package externalauth holds the configured external sign-in providers and
// the helpers the core CAS and OIDC protocols share.
// Finding or creating the user, audit and the session stay in app/identity.
package externalauth

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
)

// Factory builds instances of a core sign-in protocol.
type Factory struct {
	Name  string
	Build func(config.ExternalAuthenticationProvider) (IdentityProvider, error)
}

type Registry struct {
	rebuild   sync.Mutex
	mutex     sync.RWMutex
	types     map[string]Factory
	providers map[string]*Provider
}

// NewRegistry returns a Registry that builds providers with types, one per
// protocol Type.
func NewRegistry(types ...Factory) (*Registry, error) {
	byName, err := typesByName(types)
	if err != nil {
		return nil, err
	}
	return &Registry{types: byName, providers: make(map[string]*Provider)}, nil
}

func typesByName(types []Factory) (map[string]Factory, error) {
	byName := make(map[string]Factory, len(types))
	for _, providerType := range types {
		if providerType.Build == nil {
			return nil, errors.New("external authentication provider type is nil")
		}
		name := strings.TrimSpace(providerType.Name)
		if name == "" {
			return nil, errors.New("external authentication provider type name is empty")
		}
		if _, exists := byName[name]; exists {
			return nil, fmt.Errorf(
				"external authentication provider type %q is duplicated",
				name,
			)
		}
		byName[name] = providerType
	}
	return byName, nil
}

// Configure publishes the complete set of enabled providers after all of them build.
func (r *Registry) Configure(settings config.ExternalAuthentication) error {
	r.rebuild.Lock()
	defer r.rebuild.Unlock()
	configured := make(map[string]*Provider)
	for _, definition := range settings.Providers {
		if !definition.Enabled {
			continue
		}

		providerType, exists := r.types[definition.Type]
		if !exists {
			return fmt.Errorf("unknown authentication provider type %q", definition.Type)
		}
		provider, err := providerType.Build(definition)
		if err != nil {
			return fmt.Errorf(
				"configure external authentication provider %q: %w",
				definition.ID,
				err,
			)
		}

		if provider == nil {
			return fmt.Errorf(
				"external authentication provider %q factory returned nil",
				definition.ID,
			)
		}

		if _, exists := configured[definition.ID]; exists {
			return fmt.Errorf(
				"external authentication provider %q is duplicated",
				definition.ID,
			)
		}

		configured[definition.ID] = NewProvider(definition, provider)
	}

	r.mutex.Lock()
	r.providers = configured
	r.mutex.Unlock()
	return nil
}

// Provider returns the enabled provider with id.
func (r *Registry) Provider(id string) (*Provider, bool) {
	r.mutex.RLock()
	defer r.mutex.RUnlock()
	provider, exists := r.providers[id]
	return provider, exists
}

func (r *Registry) Descriptors() []model.ExternalAuthenticationProvider {
	r.mutex.RLock()
	defer r.mutex.RUnlock()
	descriptors := make(
		[]model.ExternalAuthenticationProvider,
		0,
		len(r.providers),
	)
	for _, provider := range r.providers {
		descriptors = append(descriptors, provider.Descriptor)
	}
	sort.Slice(descriptors, func(left, right int) bool {
		return descriptors[left].ID < descriptors[right].ID
	})
	return descriptors
}

// OperationError exposes a stable classification without allowing provider
// URLs, authorization codes, tickets, tokens, claims, or response bodies from
// the wrapped diagnostic error to appear through Error(). Kind is one of the
// Err* sentinels.
type OperationError struct {
	Kind      error
	Operation string
	Cause     error
}

func (e *OperationError) Error() string {
	return e.Operation + ": provider operation failed"
}

func (e *OperationError) Unwrap() error {
	return e.Cause
}

func (e *OperationError) Is(target error) bool {
	return target == e.Kind || errors.Is(e.Cause, target)
}

// Rejected classifies cause as ErrAuthenticationRejected.
func Rejected(operation string, cause error) error {
	return &OperationError{
		Kind:      ErrAuthenticationRejected,
		Operation: operation,
		Cause:     cause,
	}
}

// InvalidResponse classifies cause as ErrInvalidResponse.
func InvalidResponse(operation string, cause error) error {
	return &OperationError{
		Kind:      ErrInvalidResponse,
		Operation: operation,
		Cause:     cause,
	}
}

// Unavailable classifies cause as ErrProviderUnavailable.
func Unavailable(operation string, cause error) error {
	return &OperationError{
		Kind:      ErrProviderUnavailable,
		Operation: operation,
		Cause:     cause,
	}
}
