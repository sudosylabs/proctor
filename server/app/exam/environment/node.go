// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/attempt/workspace"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Node is this server node's execution environment runtime, inert until
// Start. It is built in two steps, NewNode then Complete, because the
// application needs the waker and settle signals before it exists, and the
// owners need application workspace access and session events.
type Node struct {
	waker   *clusterWaker
	settles *ClusterSettles
	runtime *Runtime
	hosts   NodeHosts
	deps    NodeDependencies
	// seedDigests is the seed cleanup's memory of revisions in use.
	seedDigests map[model.ExamRevisionID]string
}

// NodeHosts are the execution host clients; the Node closes them last.
type NodeHosts interface {
	Hosts
	ListGrants(context.Context, HostReport) ([]string, error)
	Seeds(context.Context, HostReport) ([]string, error)
	DeleteSeed(ctx context.Context, host HostReport, digest string) error
	Close() error
}

// NodeDependencies is what NewNode takes from composition.
type NodeDependencies struct {
	AssistantSessions store.AssistantTranscriptStore
	Cluster           cluster.Transport
	Environments      store.AttemptEnvironmentStore
	Evidence          store.ExamAttemptWorkspaceStore
	Leases            store.AttemptRuntimeLeaseStore
	Hosts             NodeHosts
	NodeID            string
	// Owners bounds how many environments this node owns at once.
	Owners int
	Logger *logging.Logger
}

// NewNode registers the wake and settle signals on the cluster. Nothing is
// dialed until a host is used.
func NewNode(deps NodeDependencies) (*Node, error) {
	logger := deps.Logger
	waker, err := newClusterWaker(deps.Cluster, func(err error) {
		logger.Warn("could not broadcast an attempt environment wake", logging.Err(err))
	})
	if err != nil {
		return nil, fmt.Errorf("construct attempt environment waker: %w", err)
	}
	settles, err := newClusterSettles(deps.Cluster, func(err error) {
		logger.Warn("could not broadcast an attempt environment settle", logging.Err(err))
	})
	if err != nil {
		return nil, err
	}
	return &Node{waker: waker, settles: settles, hosts: deps.Hosts, deps: deps}, nil
}

// Waker wakes an attempt's owner here and on every peer.
func (n *Node) Waker() Waker { return n.waker }

// Settles delivers the settles owners complete, here or on a peer, to the
// seals waiting on them.
func (n *Node) Settles() *ClusterSettles { return n.settles }

// Hosts are the execution host clients, for the terminals.
func (n *Node) Hosts() Hosts { return n.hosts }

// SetOwnerLimit changes the capacity for new leases. Current owners finish normally.
func (n *Node) SetOwnerLimit(limit int) {
	if n.runtime != nil {
		n.runtime.setOwnerLimit(limit)
	} else {
		n.deps.Owners = limit
	}
}

// Report logs an execution environment failure nobody else receives.
func (n *Node) Report(attemptID model.ExamAttemptID, err error) {
	n.deps.Logger.Warn("attempt environment failure",
		logging.String("exam_attempt_id", attemptID.String()), logging.Err(err))
}

// Complete builds the owners and their runtime with access to the attempt
// workspace, the starter files seeds are built from, and assistant session
// events. It must run before Start.
func (n *Node) Complete(workspaces *workspace.Service, content StarterContent, assistantEnded AssistantSessionEnded) error {
	ownersWorkspace, err := newAttemptWorkspace(workspaces)
	if err != nil {
		return fmt.Errorf("construct attempt environment workspace: %w", err)
	}
	owners, err := NewOwners(OwnerDependencies{
		Environments:          n.deps.Environments,
		AssistantSessions:     n.deps.AssistantSessions,
		AssistantSessionEnded: assistantEnded,
		Evidence:              n.deps.Evidence,
		Workspace:             ownersWorkspace,
		Hosts:                 n.hosts,
		Content:               content,
		Settled:               n.settles,
		Report:                n.Report,
	})
	if err != nil {
		return fmt.Errorf("construct attempt environment owners: %w", err)
	}
	runtime, err := NewRuntime(RuntimeDependencies{
		Leases:          n.deps.Leases,
		NodeID:          n.deps.NodeID,
		NewOwner:        owners,
		CleanupGrants:   n.cleanupGrants,
		ReconcileGrants: n.reconcileGrants,
		CleanupSeeds:    n.cleanupSeeds,
		Owners:          n.deps.Owners,
		Report:          n.Report,
	})
	if err != nil {
		return fmt.Errorf("construct attempt environment runtime: %w", err)
	}
	n.waker.attach(runtime)
	n.runtime = runtime
	return nil
}

// reconcileGrants only submits observations for verification. A grant
// missing from an inventory or the database is never a reason to revoke.
func (n *Node) reconcileGrants(ctx context.Context) error {
	for _, report := range n.hosts.Reports(ctx) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		ids, err := n.hosts.ListGrants(probe, report)
		cancel()
		if err != nil {
			n.Report("", err)
			continue
		}
		for batch := range slices.Chunk(ids, store.MaximumObservedGrants) {
			observed := store.ObservedExecutionGrants{Host: report.Name, HostRevision: report.Revision, GrantIDs: batch}
			if err = n.deps.Environments.QueueSupersededGrants(ctx, &observed); err != nil {
				return err
			}
		}
	}
	return nil
}

// cleanupGrants does not need a live Attempt or access to a Workspace.
func (n *Node) cleanupGrants(ctx context.Context) error {
	grants, err := n.deps.Environments.ClaimRetiredGrants(ctx)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := revokeRetiredGrant(ctx, n.hosts, n.deps.Environments, grant); err != nil {
			n.Report(grant.AttemptID, err)
		}
	}
	return nil
}

// retiredGrantRevokeTimeout bounds one revoke of a grant the owner has let go.
const retiredGrantRevokeTimeout = 3 * time.Second

func revokeRetiredGrant(ctx context.Context, hosts Hosts, environments store.AttemptEnvironmentStore, grant store.RetiredExecutionGrant) error {
	ctx, cancel := context.WithTimeout(ctx, retiredGrantRevokeTimeout)
	defer cancel()
	ref := GrantRef{Revision: grant.HostRevision, Host: grant.Host, GrantID: grant.GrantID}
	if err := hosts.Revoke(ctx, ref); err != nil && !errors.Is(err, ErrMachineRevoked) {
		return err
	}
	return environments.ConfirmGrantRevoked(ctx, grant)
}

// Start begins broadcasting wakes and settles and owning environments.
func (n *Node) Start(ctx context.Context) error {
	if err := n.waker.Start(ctx); err != nil {
		return err
	}
	if err := n.settles.Start(ctx); err != nil {
		return err
	}
	return n.runtime.Start(ctx)
}

// Close stops the owners, then the cluster senders, then the host clients.
// Machines keep running on their hosts for the next owner.
func (n *Node) Close(ctx context.Context) error {
	return errors.Join(n.runtime.Close(ctx), n.waker.Close(ctx), n.settles.Close(ctx), n.hosts.Close())
}

// KillSealedAssistantSessions signals only the PTYs the committed seal ended.
func (n *Node) KillSealedAssistantSessions(ctx context.Context, id model.ExamAttemptID, tags []string) error {
	row, err := n.deps.Environments.Get(ctx, id)
	if store.IsNotFound(err) {
		return nil
	}
	if err != nil || row.GrantID == "" {
		return err
	}
	machine, err := n.hosts.Ensure(ctx, grantOf(row), machineSpec(row))
	if errors.Is(err, ErrMachineLost) || errors.Is(err, ErrMachineRevoked) {
		return nil
	}
	if err != nil {
		return err
	}
	if machine.Epoch() != row.Epoch {
		return machine.Revoke(ctx)
	}
	at := reached{row: row, machine: machine}
	var joined error
	for _, tag := range tags {
		if !model.ValidAssistantProcessTag(tag) {
			continue
		}
		err := machine.SignalProcess(ctx, at.fence(), model.AttemptEnvironmentProcessTag(tag), SignalKill)
		if !errors.Is(err, ErrMachineNotFound) && !errors.Is(err, ErrProcessExited) && !errors.Is(err, ErrMachineRevoked) {
			joined = errors.Join(joined, err)
		}
	}
	return joined
}
