// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package pluginhost_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/plugin"
	"github.com/sudosylabs/proctor/server/pluginhost"
)

// reconfigurablePlugin records Reconfigure calls with the settings it saw.
type reconfigurablePlugin struct {
	*fixturePlugin
	reconfigureErr error
}

func (p *reconfigurablePlugin) Reconfigure(_ context.Context, host plugin.Host) error {
	p.log.record("reconfigure:" + p.manifest.ID + ":" + string(host.Settings()))
	return p.reconfigureErr
}

func activateForReconcile(t *testing.T, changes *atomic.Int32, plugins ...plugin.Plugin) *pluginhost.Host {
	t.Helper()
	host, err := pluginhost.Activate(context.Background(), pluginhost.Dependencies{
		Plugins: plugins,
		Logger:  discardLogger(),
	})
	require.NoError(t, err)
	host.AddChangeListener(func() { changes.Add(1) })
	return host
}

func TestReconcileTurnsPluginsOnAndOffWhileRunning(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	var changes atomic.Int32
	optional := newFixture(log, "optional", false)
	host := activateForReconcile(t, &changes, optional)
	require.Equal(t, pluginhost.StateDisabled, host.Statuses()[0].State)

	host.Reconcile(context.Background(), map[string]pluginhost.Settings{"optional": {Enable: boolPointer(true)}})
	require.Equal(t, pluginhost.StateActive, host.Statuses()[0].State)
	host.Reconcile(context.Background(), map[string]pluginhost.Settings{"optional": {Enable: boolPointer(true)}})
	host.Reconcile(context.Background(), map[string]pluginhost.Settings{"optional": {Enable: boolPointer(false)}})
	require.Equal(t, pluginhost.StateDisabled, host.Statuses()[0].State)

	// Turned on, unchanged, turned off: two changes, and an unchanged pass
	// touches nothing.
	require.Equal(t, []string{"activate:optional", "deactivate:optional"}, log.all())
	require.Equal(t, int32(2), changes.Load())
}

func TestReconcileReactivatesOrReconfiguresOnNewSettings(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	var changes atomic.Int32
	plain := newFixture(log, "plain", true)
	inPlace := &reconfigurablePlugin{fixturePlugin: newFixture(log, "in-place", true)}
	host := activateForReconcile(t, &changes, plain, inPlace)

	host.Reconcile(context.Background(), map[string]pluginhost.Settings{
		"plain":    {Settings: json.RawMessage(`{"v":2}`)},
		"in-place": {Settings: json.RawMessage(`{"v":2}`)},
	})
	// A plain plugin is restarted with its new settings; a Reconfigurer
	// takes them in place.
	require.Equal(t, []string{
		"activate:plain", "activate:in-place",
		"deactivate:plain", "activate:plain",
		`reconfigure:in-place:{"v":2}`,
	}, log.all())
	require.JSONEq(t, `{"v":2}`, string(plain.settings))
	require.Equal(t, int32(1), changes.Load())
}

func TestReconcileFallsBackToReactivatingWhenReconfigureFails(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	var changes atomic.Int32
	stubborn := &reconfigurablePlugin{fixturePlugin: newFixture(log, "stubborn", true), reconfigureErr: errors.New("cannot")}
	host := activateForReconcile(t, &changes, stubborn)

	host.Reconcile(context.Background(), map[string]pluginhost.Settings{"stubborn": {Settings: json.RawMessage(`{"v":2}`)}})
	require.Equal(t, []string{
		"activate:stubborn", `reconfigure:stubborn:{"v":2}`, "deactivate:stubborn", "activate:stubborn",
	}, log.all())
	require.Equal(t, pluginhost.StateActive, host.Statuses()[0].State)
}

func TestReconcileRetriesAFailedPluginOnlyWhenItsSettingsChange(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	var changes atomic.Int32
	failing := newFixture(log, "failing", true)
	failing.activateErr = errors.New("bad settings")
	host := activateForReconcile(t, &changes, failing)
	require.Equal(t, pluginhost.StateFailed, host.Statuses()[0].State)

	host.Reconcile(context.Background(), map[string]pluginhost.Settings{})
	require.Equal(t, []string{"activate:failing", "deactivate:failing"}, log.all(), "the same settings are not retried")

	failing.activateErr = nil
	host.Reconcile(context.Background(), map[string]pluginhost.Settings{"failing": {Settings: json.RawMessage(`{"fixed":true}`)}})
	require.Equal(t, pluginhost.StateActive, host.Statuses()[0].State, "new settings are tried")
	require.Equal(t, int32(1), changes.Load())
}

func TestReconcileIgnoresUnknownPluginsAndStopsAfterClose(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	var changes atomic.Int32
	optional := newFixture(log, "optional", false)
	host := activateForReconcile(t, &changes, optional)

	host.Reconcile(context.Background(), map[string]pluginhost.Settings{"gone": {Enable: boolPointer(true)}})
	require.Empty(t, log.all(), "saved settings for a plugin no longer compiled in are ignored")

	require.NoError(t, host.Close(context.Background()))
	host.Reconcile(context.Background(), map[string]pluginhost.Settings{"optional": {Enable: boolPointer(true)}})
	require.Empty(t, log.all(), "a closed host activates nothing")
	require.Equal(t, int32(0), changes.Load())
}

// validatingPlugin refuses settings without a mode.
type validatingPlugin struct {
	*fixturePlugin
	panics bool
}

func (p *validatingPlugin) ValidateSettings(_ context.Context, settings json.RawMessage) error {
	if p.panics {
		panic("validator exploded")
	}
	var document struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(settings, &document); err != nil || document.Mode == "" {
		return errors.New("mode is required")
	}
	return nil
}

func TestValidateSettingsAsksThePluginAndContainsAPanic(t *testing.T) {
	t.Parallel()

	log := &callLog{}
	strict := &validatingPlugin{fixturePlugin: newFixture(log, "strict", false)}
	explosive := &validatingPlugin{fixturePlugin: newFixture(log, "explosive", false), panics: true}
	lenient := newFixture(log, "lenient", false)
	host, err := pluginhost.Activate(context.Background(), pluginhost.Dependencies{
		Plugins: []plugin.Plugin{strict, explosive, lenient},
		Logger:  discardLogger(),
	})
	require.NoError(t, err)

	require.NoError(t, host.ValidateSettings(context.Background(), "strict", json.RawMessage(`{"mode":"observe"}`)))
	require.EqualError(t, host.ValidateSettings(context.Background(), "strict", json.RawMessage(`{}`)), "mode is required")
	require.ErrorIs(t, host.ValidateSettings(context.Background(), "explosive", json.RawMessage(`{}`)), plugin.ErrUnavailable)
	require.NoError(t, host.ValidateSettings(context.Background(), "lenient", json.RawMessage(`{"anything":1}`)),
		"a plugin without a validator accepts any document")
	require.ErrorIs(t, host.ValidateSettings(context.Background(), "missing", json.RawMessage(`{}`)), pluginhost.ErrUnknownPlugin)
}

type validatesActivationSecrets struct{ *fixturePlugin }

func (*validatesActivationSecrets) ValidateSecrets(_ context.Context, raw json.RawMessage) error {
	if string(raw) != `{"key":"valid"}` {
		return errors.New("private validation detail")
	}
	return nil
}
func TestDraftAndActivationCheckTheSamePluginSecrets(t *testing.T) {
	candidate := &validatesActivationSecrets{newFixture(&callLog{}, "strict", true)}
	host, err := pluginhost.Activate(t.Context(), pluginhost.Dependencies{Plugins: []plugin.Plugin{candidate}, Logger: discardLogger(),
		Settings: map[string]pluginhost.Settings{"strict": {Secrets: json.RawMessage(`{"key":"valid"}`)}}})
	require.NoError(t, err)
	defer host.Close(t.Context())
	require.Equal(t, pluginhost.StateActive, host.Statuses()[0].State)
	require.NoError(t, host.ValidateSecrets(t.Context(), "strict", json.RawMessage(`{"key":"valid"}`)))
	err = host.ValidateSecrets(t.Context(), "strict", json.RawMessage(`{"key":"invalid"}`))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private validation detail")
	require.Equal(t, pluginhost.StateActive, host.Statuses()[0].State)
	host.Reconcile(t.Context(), map[string]pluginhost.Settings{"strict": {Secrets: json.RawMessage(`{"key":"invalid"}`)}})
	require.Equal(t, pluginhost.StateFailed, host.Statuses()[0].State)
	require.Error(t, host.ValidateSecrets(t.Context(), "missing", nil))
}
