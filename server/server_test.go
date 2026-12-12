// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
)

type administratorRecoveryRuntimeFake struct {
	command          identity.AdministratorRecoveryCommand
	result           *identity.AdministratorRecoveryResult
	err              error
	mfaInstitutionID model.InstitutionID
	mfaUserID        model.UserID
	mfaResult        *identity.AdministratorMFAResetResult
	system           invocation.System
}

func (f *administratorRecoveryRuntimeFake) ResetAdministratorMFA(_ context.Context, system invocation.System, institutionID model.InstitutionID, userID model.UserID) (*identity.AdministratorMFAResetResult, error) {
	f.mfaInstitutionID, f.mfaUserID, f.system = institutionID, userID, system
	return f.mfaResult, f.err
}

func (f *administratorRecoveryRuntimeFake) RecoverAdministratorAccess(_ context.Context, system invocation.System, command identity.AdministratorRecoveryCommand) (*identity.AdministratorRecoveryResult, error) {
	f.command, f.system = command, system
	return f.result, f.err
}

func TestInertServerExposesOnlyExplicitAdministratorRecoveryCapability(t *testing.T) {
	t.Parallel()
	fake := &administratorRecoveryRuntimeFake{result: &identity.AdministratorRecoveryResult{PasswordRotated: true}}
	node := &Server{components: runtimeComponents{administratorRecovery: fake}}
	command := AdministratorRecoveryCommand{
		InstitutionID: "institution", UserID: "user", EnableLocalLogin: true, Password: "private",
	}
	result, err := node.RecoverAdministratorAccess(context.Background(), command)
	require.NoError(t, err)
	require.NotNil(t, result, "result/forwarded = %#v / %#v", result, fake.command)
	require.True(t, result.PasswordRotated, "result/forwarded = %#v / %#v", result, fake.command)
	require.Equal(t, "private", fake.command.Password, "result/forwarded = %#v / %#v", result, fake.command)
	require.Equal(t, model.InstitutionID(command.InstitutionID), fake.command.InstitutionID, "result/forwarded = %#v / %#v", result, fake.command)
	require.Equal(t, invocation.Task("administrator-recovery"), fake.system, "host recovery names its actorless task")
	require.Equal(t, model.UserID(command.UserID), fake.command.UserID, "result/forwarded = %#v / %#v", result, fake.command)
	node.state = nodeRunning
	_, err = node.RecoverAdministratorAccess(context.Background(), command)
	require.Error(t, err, "RecoverAdministratorAccess() succeeded on a running server")
}

func TestInertServerFacadeOwnsConstructedRuntime(t *testing.T) {
	t.Parallel()

	events := &lifecycleEvents{}
	readiness := &lifecycleReadiness{}
	components := runtimeComponents{
		settings:  runtimeSettingsFromConfig(config.Default().Server),
		platform:  &lifecyclePlatform{events: events},
		transport: &lifecycleTransport{events: events},
		readiness: readiness,
	}
	facade := &Server{components: components}
	require.False(t, facade.Ready(), "New().Ready() = true before Run()")
	require.NoError(t, facade.Close())
	assertLifecycleEvents(t, events, "transport-close", "platform-close")
}

func TestNewRequiresDatabaseAddress(t *testing.T) {
	t.Parallel()

	_, err := New(context.Background(), WithEnvironment(config.Environment{}))
	require.Error(t, err, "New() error")
	require.Contains(t, err.Error(), "PROCTOR_DATABASE is required", "New() error")
}

func TestWithReadyNotifierRejectsNil(t *testing.T) {
	t.Parallel()

	settings := options{}
	err := WithReadyNotifier(nil)(&settings)
	require.Error(t, err)
	require.Contains(t, err.Error(), "ready notifier is nil")
}

func TestWithStoppingNotifierRejectsNil(t *testing.T) {
	t.Parallel()

	settings := options{}
	err := WithStoppingNotifier(nil)(&settings)
	require.Error(t, err)
	require.Contains(t, err.Error(), "stopping notifier is nil")
}
