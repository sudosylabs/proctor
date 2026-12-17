// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sudosylabs/proctor/server/config"

	"github.com/sudosylabs/proctor/server"
)

type serveExecutor func(context.Context, config.Environment) error

func newServeCommand(execute serveExecutor, text commandText) *cobra.Command {
	return &cobra.Command{
		Use:     "server",
		Aliases: []string{"serve"},
		Short:   text.value("cli.serve.short", "Run the Proctor server", nil),
		Args:    noArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			environment := config.ReadEnvironment()
			return execute(command.Context(), environment)
		},
	}
}

func serve(ctx context.Context, environment config.Environment) error {
	var options = []server.Option{server.WithEnvironment(environment)}
	supervisor := newSystemdSupervisor(os.Getenv, os.Getpid())
	if supervisor != nil {
		options = append(options,
			server.WithReadyNotifier(supervisor.ready),
			server.WithMigratingNotifier(supervisor.extendStart),
			server.WithStoppingNotifier(supervisor.beginStopping),
		)
	}
	return serveNode(ctx, supervisor, func(ctx context.Context) (servingNode, error) {
		node, err := server.New(ctx, options...)
		if err != nil {
			return nil, err
		}
		return node, nil
	})
}

// servingNode is the part of *server.Server that serve drives.
type servingNode interface {
	Run(context.Context) error
	ForceStop()
	Live() bool
}

// serveNode registers termination signals before applying migrations.
func serveNode(ctx context.Context, supervisor *systemdSupervisor, construct func(context.Context) (servingNode, error)) error {
	stopSignals := make(chan os.Signal, 3)
	signal.Notify(stopSignals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stopSignals)

	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	var nodeMu sync.Mutex
	var node servingNode
	escalationDone := make(chan struct{})
	served := make(chan struct{})
	go func() {
		defer close(escalationDone)
		escalateStopSignals(served, stopSignals, stopEscalation{
			stop: stopRun,
			force: func() {
				nodeMu.Lock()
				defer nodeMu.Unlock()
				if node != nil {
					node.ForceStop()
				}
			},
			exit: func() { os.Exit(immediateExitCode) },
		})
	}()
	defer func() {
		close(served)
		<-escalationDone
	}()

	constructed, err := construct(runCtx)
	if err != nil {
		return err
	}
	nodeMu.Lock()
	node = constructed
	nodeMu.Unlock()
	keepAliveDone := make(chan struct{})
	keepAliveStopped := make(chan struct{})
	go func() {
		defer close(keepAliveStopped)
		supervisor.keepAlive(keepAliveDone, constructed.Live)
	}()
	defer func() {
		close(keepAliveDone)
		<-keepAliveStopped
	}()
	return constructed.Run(runCtx)
}

// immediateExitCode is the status of a process ended by a third stop signal.
const immediateExitCode = 1

type stopEscalation struct {
	stop func()
	// force ends a graceful drain at once; Run then reports the forced stop.
	force func()
	exit  func()
}

// escalateStopSignals: the first SIGINT or SIGTERM drains gracefully, a second
// forces a bounded close, and a third exits at once.
func escalateStopSignals(done <-chan struct{}, signals <-chan os.Signal, escalation stopEscalation) {
	received := 0
	for {
		select {
		case <-done:
			return
		case <-signals:
			received++
			switch received {
			case 1:
				escalation.stop()
			case 2:
				escalation.force()
			default:
				escalation.exit()
				return
			}
		}
	}
}
