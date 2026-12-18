// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment_test

import (
	"bytes"
	"context"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// seedStarter gives the rig a starter of src/ and src/main.py holding the
// body its workspace starts with, so the file needs no upload.
func seedStarter(r *rig) {
	main := model.NewStarterWorkspaceObjectID()
	body := []byte("print(1)\n")
	r.starter = &starterFake{bodies: map[model.StarterWorkspaceObjectID][]byte{main: body}}
	r.environments.seedFiles = []store.ExecutionSeedFile{
		{Path: "src", Kind: model.StarterWorkspaceEntryDirectory},
		{Path: "src/main.py", Kind: model.StarterWorkspaceEntryFile, ObjectID: main, Size: int64(len(body)), SHA256: digest(body)},
	}
}

// uploadHosts records every body uploaded to a machine, and can refuse the
// first initialization for missing content.
type uploadHosts struct {
	environment.Hosts
	mu      sync.Mutex
	bodies  []string
	missing []string
}

func (h *uploadHosts) Ensure(ctx context.Context, grant environment.GrantRef, spec environment.MachineSpec) (environment.Machine, error) {
	machine, err := h.Hosts.Ensure(ctx, grant, spec)
	if err != nil {
		return nil, err
	}
	return &uploadMachine{Machine: machine, hosts: h}, nil
}

func (h *uploadHosts) uploaded() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.bodies)
}

type uploadMachine struct {
	environment.Machine
	hosts *uploadHosts
}

func (m *uploadMachine) UploadContent(ctx context.Context, fence environment.Fence, body io.Reader) (environment.ContentRef, error) {
	read, err := io.ReadAll(body)
	if err != nil {
		return environment.ContentRef{}, err
	}
	m.hosts.mu.Lock()
	m.hosts.bodies = append(m.hosts.bodies, string(read))
	m.hosts.mu.Unlock()
	return m.Machine.UploadContent(ctx, fence, bytes.NewReader(read))
}

func (m *uploadMachine) InitializeProjection(ctx context.Context, request environment.ProjectionInit) (environment.ProjectionReceipt, error) {
	m.hosts.mu.Lock()
	missing := m.hosts.missing
	m.hosts.missing = nil
	m.hosts.mu.Unlock()
	if len(missing) > 0 {
		return environment.ProjectionReceipt{}, &environment.MissingContentError{Paths: missing}
	}
	return m.Machine.InitializeProjection(ctx, request)
}

func (r *rig) seeds() []string {
	seeds, err := r.host.Seeds(context.Background())
	require.NoError(r.t, err)
	digests := []string{}
	for _, seed := range seeds {
		digests = append(digests, seed.Digest)
	}
	return digests
}

func TestOwnerPutsTheSeedAndUploadsOnlyWhatItLacks(t *testing.T) {
	uploads := &uploadHosts{}
	r := newPreparedRig(t, environment.OwnerTiming{}, seedStarter, func(hosts environment.Hosts) environment.Hosts {
		uploads.Hosts = hosts
		return uploads
	})
	r.running()
	row := r.environments.snapshot()
	require.NotEmpty(t, row.Seed, "the machine names its seed")
	require.Equal(t, []string{row.Seed}, r.seeds(), "the host keeps the seed for later machines")
	require.Equal(t, 1, r.starter.opened(), "the starter file is read once, to build the seed")
	require.Equal(t, "print(1)\n", r.guest("src/main.py"))
	require.Equal(t, []string{string(environment.DefaultIgnoreFile())}, uploads.uploaded(),
		"only the file the seed lacks is uploaded")
}

func TestOwnerReusesASeedTheHostHolds(t *testing.T) {
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		seedStarter(r)
		other := &starterFake{bodies: r.starter.bodies}
		files := []environment.SeedFile{{Path: "src", Directory: true},
			{Path: "src/main.py", Size: r.environments.seedFiles[1].Size, SHA256: r.environments.seedFiles[1].SHA256}}
		reports := r.hosts.Reports(context.Background())
		require.Len(t, reports, 1)
		require.NoError(t, r.hosts.PutSeed(context.Background(), reports[0], files,
			func(ctx context.Context, _ string) (io.ReadCloser, error) {
				return other.OpenStarterWorkspaceObject(ctx, r.environments.seedFiles[1].ObjectID)
			}))
	})
	r.running()
	require.Len(t, r.seeds(), 1)
	require.Equal(t, r.seeds()[0], r.environments.snapshot().Seed)
	require.Zero(t, r.starter.opened(), "a seed the host holds is not built again")
}

func TestOwnerUploadsAFileTheCandidateChangedBeforeTheMachine(t *testing.T) {
	uploads := &uploadHosts{}
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		seedStarter(r)
		r.workspace.edit("src/main.py", "print(2)\n")
	}, func(hosts environment.Hosts) environment.Hosts {
		uploads.Hosts = hosts
		return uploads
	})
	r.running()
	require.Equal(t, "print(2)\n", r.guest("src/main.py"), "the candidate's edit replaces the seed's body")
	require.ElementsMatch(t, []string{string(environment.DefaultIgnoreFile()), "print(2)\n"}, uploads.uploaded())
}

func TestOwnerUploadsWhatTheSeedTurnsOutToLack(t *testing.T) {
	uploads := &uploadHosts{missing: []string{"src/main.py"}}
	r := newPreparedRig(t, environment.OwnerTiming{}, seedStarter, func(hosts environment.Hosts) environment.Hosts {
		uploads.Hosts = hosts
		return uploads
	})
	r.running()
	require.Equal(t, "print(1)\n", r.guest("src/main.py"))
	require.ElementsMatch(t, []string{string(environment.DefaultIgnoreFile()), "print(1)\n"}, uploads.uploaded(),
		"the refused file is uploaded and the initialization repeated")
}

func TestOwnerStartsWithoutASeedWhenTheStarterHasNoFile(t *testing.T) {
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		r.starter = &starterFake{}
		r.environments.seedFiles = []store.ExecutionSeedFile{{Path: "src", Kind: model.StarterWorkspaceEntryDirectory}}
	})
	r.running()
	require.Empty(t, r.environments.snapshot().Seed)
	require.Empty(t, r.seeds())
	require.Equal(t, "print(1)\n", r.guest("src/main.py"))
}

// What the attempt asks of its environment can change while a machine is
// placed. The machine's seed must be recorded all the same: whoever reaches
// the machine names it, and the host refuses another.
func TestOwnerRecordsTheSeedWhenTheRowMovesDuringPlacement(t *testing.T) {
	hosts := &hookedHosts{}
	r := newPreparedRig(t, environment.OwnerTiming{}, func(r *rig) {
		seedStarter(r)
		hosts.placed.Store(new(func() { r.environments.requestSettle() }))
	}, func(inner environment.Hosts) environment.Hosts {
		hosts.Hosts = inner
		return hosts
	})
	r.running()
	placed := r.environments.snapshot()
	require.NotEmpty(t, placed.Seed)

	r.cancel()
	require.NoError(t, <-r.done)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		r.done <- r.newOwner(r.attemptID).Run(ctx, store.AttemptRuntimeLease{
			AttemptID: r.attemptID, NodeID: "node-b", Fence: 8, ExpiresAt: time.Now().Add(time.Minute),
		}, r.wake)
	}()
	defer func() { cancel(); require.NoError(t, <-r.done) }()
	require.Eventually(t, func() bool { return r.environments.snapshot().ControlFence > placed.ControlFence }, eventually, tick)
	require.Equal(t, placed.GrantID, r.environments.snapshot().GrantID, "the next owner keeps the machine")
}
