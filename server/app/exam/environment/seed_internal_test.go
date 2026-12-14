// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// seedHosts holds seeds on two hosts; one of them does not answer.
type seedHosts struct {
	ownerGrantProbe
	seeds   map[string][]string
	deleted []string
}

func (*seedHosts) Reports(context.Context) []HostReport {
	return []HostReport{{Name: "lab", Revision: 3}, {Name: "offline", Revision: 3}, {Name: "spare", Revision: 3}}
}

func (h *seedHosts) Seeds(_ context.Context, report HostReport) ([]string, error) {
	if report.Name == "offline" {
		return nil, ErrHostUnavailable
	}
	return h.seeds[report.Name], nil
}

func (h *seedHosts) DeleteSeed(_ context.Context, report HostReport, digest string) error {
	h.deleted = append(h.deleted, report.Name+":"+digest)
	return nil
}

// SeedDigest names a tree by its last path, which is enough to tell these
// revisions apart.
func (*seedHosts) SeedDigest(files []SeedFile) (string, error) {
	return "seed-of-" + files[len(files)-1].Path, nil
}

type seedRevisions struct {
	store.AttemptEnvironmentStore
	revisions []model.ExamRevisionID
	files     map[model.ExamRevisionID][]store.ExecutionSeedFile
	reads     int
}

func (s *seedRevisions) ListSeedRevisions(context.Context) ([]model.ExamRevisionID, error) {
	return s.revisions, nil
}

func (s *seedRevisions) RevisionSeedFiles(_ context.Context, revision model.ExamRevisionID) ([]store.ExecutionSeedFile, error) {
	s.reads++
	return s.files[revision], nil
}

func TestSeedCleanupDeletesOnlySeedsNoRevisionInUseNames(t *testing.T) {
	t.Parallel()
	logger, err := logging.New()
	require.NoError(t, err)
	open, empty := model.NewExamRevisionID(), model.NewExamRevisionID()
	revisions := &seedRevisions{revisions: []model.ExamRevisionID{open, empty}, files: map[model.ExamRevisionID][]store.ExecutionSeedFile{
		open: {{Path: "main.py", Kind: model.StarterWorkspaceEntryFile, ObjectID: model.NewStarterWorkspaceObjectID(), Size: 1,
			SHA256: "0000000000000000000000000000000000000000000000000000000000000000"}},
		empty: {{Path: "src", Kind: model.StarterWorkspaceEntryDirectory}},
	}}
	hosts := &seedHosts{seeds: map[string][]string{
		"lab":   {"seed-of-main.py", "seed-of-closed.py"},
		"spare": {"seed-of-older.py"},
	}}
	node := &Node{hosts: hosts, deps: NodeDependencies{Environments: revisions, Logger: logger}}

	require.NoError(t, node.cleanupSeeds(t.Context()))
	require.Equal(t, []string{"lab:seed-of-closed.py", "spare:seed-of-older.py"}, hosts.deleted,
		"the open sitting's seed stays, and an unreachable host is left for the next pass")
	require.Equal(t, 2, revisions.reads)

	hosts.deleted = nil
	hosts.seeds = map[string][]string{"lab": {"seed-of-main.py"}}
	require.NoError(t, node.cleanupSeeds(t.Context()))
	require.Empty(t, hosts.deleted)
	require.Equal(t, 2, revisions.reads, "a sealed revision's seed is read once")

	revisions.revisions = nil
	require.NoError(t, node.cleanupSeeds(t.Context()))
	require.Equal(t, []string{"lab:seed-of-main.py"}, hosts.deleted, "a seed goes once its sittings are over")
}
