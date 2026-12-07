// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package administration

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/assistant"
)

// modelListerFake is a gateway whose providers answer with fixed models.
type modelListerFake struct {
	calls  atomic.Int32
	models []assistant.Model
	err    error
}

func (*modelListerFake) Stream(context.Context, assistant.ModelRequest) (assistant.ModelStream, error) {
	return nil, errors.New("not used")
}

func (g *modelListerFake) ListModels(_ context.Context, provider string) ([]assistant.Model, error) {
	g.calls.Add(1)
	if provider != "campus" {
		return nil, fmt.Errorf("provider %s was asked", provider)
	}
	return g.models, g.err
}

func assistantModelFixture(t *testing.T, gateway assistant.ModelGateway) (pluginFixture, *time.Time) {
	t.Helper()
	fixture, _ := assistantProfileFixture(t)
	now := fixture.at
	fixture.service.now = func() time.Time { return now }
	fixture.service.assistantModels = newAssistantModelCache(func() time.Time { return now })
	fixture.service.currentAssistant = func() assistant.ProviderSettings {
		return assistant.ProviderSettings{Gateway: gateway, Providers: []assistant.Provider{{Name: "campus", DisplayName: "Campus models", Kind: "anthropic"}}}
	}
	return fixture, &now
}

func TestListAssistantProvidersIsWhatProfilesAccept(t *testing.T) {
	t.Parallel()
	fixture, _ := assistantProfileFixture(t)

	providers, err := fixture.service.ListAssistantProviders(t.Context(), fixture.inv)
	require.NoError(t, err)
	require.Equal(t, []assistant.Provider{{Name: "campus", DisplayName: "Campus models", Kind: "openai_compatible"}}, providers)

	_, err = fixture.service.ListAssistantProviders(t.Context(), fixture.stranger)
	require.True(t, apperror.Is(err, "authorization.denied"), "%v", err)
}

func TestListAssistantModelsSortsAndKeepsTheAnswerForAMinute(t *testing.T) {
	t.Parallel()
	gateway := &modelListerFake{models: []assistant.Model{{ID: "b", DisplayName: "B"}, {ID: "a", DisplayName: "A"}, {ID: "b", DisplayName: "B"}}}
	fixture, now := assistantModelFixture(t, gateway)

	models, err := fixture.service.ListAssistantModels(t.Context(), fixture.inv, "campus")
	require.NoError(t, err)
	require.Equal(t, []assistant.Model{{ID: "a", DisplayName: "A"}, {ID: "b", DisplayName: "B"}}, models)
	_, err = fixture.service.ListAssistantModels(t.Context(), fixture.inv, "campus")
	require.NoError(t, err)
	require.Equal(t, int32(1), gateway.calls.Load(), "the second picker opening is served from this node")

	*now = now.Add(assistantModelTTL)
	_, err = fixture.service.ListAssistantModels(t.Context(), fixture.inv, "campus")
	require.NoError(t, err)
	require.Equal(t, int32(2), gateway.calls.Load(), "a minute later the provider is asked again")
}

func TestListAssistantModelsHidesProviderFailuresAndRetries(t *testing.T) {
	t.Parallel()
	gateway := &modelListerFake{err: errors.New("401 from https://models.example.edu: key sk-secret")}
	fixture, _ := assistantModelFixture(t, gateway)

	_, err := fixture.service.ListAssistantModels(t.Context(), fixture.inv, "campus")
	require.True(t, apperror.Is(err, "assistant_provider.unavailable"), "%v", err)
	require.NotContains(t, err.Error(), "sk-secret")
	_, err = fixture.service.ListAssistantModels(t.Context(), fixture.inv, "campus")
	require.Error(t, err)
	require.Equal(t, int32(2), gateway.calls.Load(), "a failure is not kept")
}

func TestListAssistantModelsNeedsAConfiguredProviderThatCanList(t *testing.T) {
	t.Parallel()
	fixture, _ := assistantModelFixture(t, &modelListerFake{})
	_, err := fixture.service.ListAssistantModels(t.Context(), fixture.inv, "elsewhere")
	require.True(t, apperror.Is(err, "assistant_provider.not_found"), "%v", err)
	_, err = fixture.service.ListAssistantModels(t.Context(), fixture.stranger, "campus")
	require.True(t, apperror.Is(err, "authorization.denied"), "%v", err)

	disabled, _ := assistantModelFixture(t, nil)
	_, err = disabled.service.ListAssistantModels(t.Context(), disabled.inv, "campus")
	require.True(t, apperror.Is(err, "assistant_provider.unavailable"), "the assistant is off: %v", err)
}

func TestBoundedModelsKeepsTheFirstThousandByID(t *testing.T) {
	t.Parallel()
	models := make([]assistant.Model, assistantModelLimit+5)
	for index := range models {
		models[index] = assistant.Model{ID: fmt.Sprintf("model-%05d", len(models)-index)}
	}
	bounded := boundedModels(models)
	require.Len(t, bounded, assistantModelLimit)
	require.Equal(t, "model-00001", bounded[0].ID)
}

// blockingModelLister answers only after release is closed.
type blockingModelLister struct {
	modelListerFake
	started chan struct{}
	release chan struct{}
}

func (g *blockingModelLister) ListModels(ctx context.Context, provider string) ([]assistant.Model, error) {
	if g.calls.Load() == 0 {
		close(g.started)
	}
	<-g.release
	return g.modelListerFake.ListModels(ctx, provider)
}

func TestListAssistantModelsAsksOncePerProviderAtATime(t *testing.T) {
	t.Parallel()
	gateway := &blockingModelLister{modelListerFake: modelListerFake{models: []assistant.Model{{ID: "a", DisplayName: "a"}}},
		started: make(chan struct{}), release: make(chan struct{})}
	fixture, _ := assistantModelFixture(t, gateway)

	results := make(chan error, 2)
	go func() {
		_, err := fixture.service.ListAssistantModels(t.Context(), fixture.inv, "campus")
		results <- err
	}()
	<-gateway.started
	go func() {
		_, err := fixture.service.ListAssistantModels(t.Context(), fixture.inv, "campus")
		results <- err
	}()
	close(gateway.release)
	require.NoError(t, <-results)
	require.NoError(t, <-results)
	require.Equal(t, int32(1), gateway.calls.Load())
}
