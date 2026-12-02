// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package commands is the proctor command tree. Commands only parse input and
// print results: package server builds and runs a node, and package operator
// does the offline reads and migrations.
package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/sudosylabs/proctor/server"
	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/operator"
)

type usageError struct {
	message string
}

func (e *usageError) Error() string {
	return e.message
}

func newUsageError(message string) error {
	return &usageError{message: message}
}

func wrapUsageError(err error) error {
	if err == nil {
		return nil
	}
	return newUsageError(err.Error())
}

func noArgs(command *cobra.Command, args []string) error {
	return wrapUsageError(cobra.NoArgs(command, args))
}

type executors struct {
	serve serveExecutor

	configuration         configurationCommands
	clusterStatus         clusterStatusExecutor
	listJobs              jobListExecutor
	showJob               jobShowExecutor
	migrateUp             migrateUpExecutor
	migrateStatus         migrateStatusExecutor
	planMigrateDown       migrateDownPlanExecutor
	migrateDown           migrateDownExecutor
	recoverAdministrator  administratorRecoveryExecutor
	resetAdministratorMFA administratorMFAResetExecutor
	currentBuildInfo      buildInfoExecutor
	effectiveUID          func() int
}

func productionExecutors() executors {
	return executors{
		serve: serve,

		configuration: configurationCommands{get: operator.GetConfiguration, set: operator.SetConfiguration,
			history: operator.ConfigurationHistory, rollback: operator.RollbackConfiguration},
		clusterStatus:         operator.InspectCluster,
		listJobs:              operator.ListJobs,
		showJob:               operator.ShowJob,
		migrateUp:             operator.MigrateUp,
		migrateStatus:         operator.MigrateStatus,
		planMigrateDown:       operator.PlanMigrateDown,
		migrateDown:           operator.MigrateDown,
		recoverAdministrator:  server.RecoverAdministratorAccess,
		resetAdministratorMFA: server.ResetAdministratorMFA,
		currentBuildInfo:      app.CurrentBuildInfo,
		effectiveUID:          os.Geteuid,
	}
}

// Run executes one proctor command and returns its exit status: 0 on success,
// 2 for a usage error, 1 for any other failure.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runWithText(ctx, args, stdin, stdout, stderr, productionExecutors(), productionCommandText())
}

func runWithText(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, execute executors, text commandText) int {
	if stdout == nil || stderr == nil {
		return 1
	}
	if ctx == nil {
		ctx = context.Background()
	}

	root := newRootCommand(stdin, stdout, stderr, execute, text)
	root.SetArgs(args)
	command, err := root.ExecuteContextC(ctx)
	if err == nil {
		return 0
	}
	if command == nil {
		command = root
	}

	var usage *usageError
	if errors.As(err, &usage) {
		_, _ = fmt.Fprint(stderr, command.UsageString())
		_, _ = fmt.Fprintln(stderr, "proctor:", err)
		return 2
	}
	_, _ = fmt.Fprintln(stderr, "proctor:", err)
	return 1
}

func newRootCommand(stdin io.Reader, stdout, stderr io.Writer, execute executors, text commandText) *cobra.Command {
	root := &cobra.Command{
		Use:           "proctor",
		Short:         text.value("cli.root.short", "Run and maintain a Proctor installation", nil),
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          noArgs,
		RunE: func(*cobra.Command, []string) error {
			return newUsageError(text.value("cli.root.error.command_required", "a command is required", nil))
		},
		PersistentPreRun: func(command *cobra.Command, _ []string) {
			checkForRootUser(command.ErrOrStderr(), execute.effectiveUID, text)
		},
	}
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetFlagErrorFunc(func(command *cobra.Command, err error) error {
		if command.Name() == "set" && command.Parent().Name() == "config" {
			return newUsageError(text.value("cli.config.set.invalid_flag", "invalid flag for config set", nil))
		}
		return wrapUsageError(err)
	})
	root.PersistentFlags().String("database", "", text.value("cli.config.flag.database",
		"PostgreSQL database address (defaults to PROCTOR_DATABASE)", nil))
	root.PersistentFlags().String("settings-key", "", text.value("cli.config.flag.settings_key",
		"key that unlocks settings (defaults to PROCTOR_SETTINGS_KEY)", nil))

	root.AddCommand(
		newServeCommand(execute.serve, text),
		newConfigCommand(execute.configuration, text),
		newMigrateCommand(execute.migrateUp, execute.migrateStatus, execute.planMigrateDown, execute.migrateDown, text),
		newClusterCommand(execute.clusterStatus, text),
		newJobsCommand(execute.listJobs, execute.showJob, text),
		newAdministratorCommand(stdin, execute.recoverAdministrator, execute.resetAdministratorMFA, text),
		newVersionCommand(execute.currentBuildInfo, text),
	)
	return root
}

func checkForRootUser(stderr io.Writer, effectiveUID func() int, text commandText) {
	if stderr == nil || effectiveUID == nil || effectiveUID() != 0 {
		return
	}
	_, _ = fmt.Fprintln(
		stderr,
		text.value(
			"cli.root.warning.root_user",
			"warning: running Proctor as root is not recommended; use a dedicated non-root user",
			nil,
		),
	)
}

func startupEnvironment(command *cobra.Command) config.Environment {
	database, _ := command.Flags().GetString("database")
	key, _ := command.Flags().GetString("settings-key")
	return config.ReadEnvironment(database, key)
}
