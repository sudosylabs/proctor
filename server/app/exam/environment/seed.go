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
	"io"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// StarterContent opens the starter files a seed is built from.
type StarterContent interface {
	OpenStarterWorkspaceObject(context.Context, model.StarterWorkspaceObjectID) (io.ReadCloser, error)
}

// attemptSeed is the seed an attempt's machines start from: the starter
// files of its admission revision, which every attempt on that revision
// shares. A host keeps it, so each machine copies the files locally instead
// of receiving them. A revision is sealed, so an owner reads it once.
type attemptSeed struct {
	loaded bool
	// digest is empty when the attempt has no seed: its revision has no
	// starter file, or files no seed can hold.
	digest  string
	files   []SeedFile
	byPath  map[string]SeedFile
	objects map[string]model.StarterWorkspaceObjectID
}

// holds reports whether the seed has this body at this path.
func (s *attemptSeed) holds(path, sha256 string, size int64) bool {
	file, ok := s.byPath[path]
	return ok && !file.Directory && file.SHA256 == sha256 && file.Size == size
}

// loadSeed reads the attempt's seed once. Without starter content the owner
// seeds nothing.
func (o *owner) loadSeed(ctx context.Context) error {
	if o.seed.loaded || o.deps.Content == nil {
		return nil
	}
	files, err := o.deps.Environments.AttemptSeedFiles(ctx, o.attemptID)
	if err != nil {
		return fmt.Errorf("read the execution seed: %w", err)
	}
	o.seed = seedOf(o.deps.Hosts, files)
	return nil
}

// seedOf is the seed of a revision's starter files.
func seedOf(hosts Hosts, files []store.ExecutionSeedFile) attemptSeed {
	seed := attemptSeed{loaded: true, byPath: map[string]SeedFile{}, objects: map[string]model.StarterWorkspaceObjectID{}}
	for _, item := range files {
		file := SeedFile{Path: item.Path, Directory: item.Kind == model.StarterWorkspaceEntryDirectory}
		if !file.Directory {
			file.Size, file.SHA256 = item.Size, item.SHA256
			seed.objects[item.Path] = item.ObjectID
		}
		seed.files = append(seed.files, file)
		seed.byPath[item.Path] = file
	}
	if len(seed.objects) > 0 {
		// A tree no seed can hold is refused the same way every time, so
		// every owner ensures the same spec.
		if digest, err := hosts.SeedDigest(seed.files); err == nil {
			seed.digest = digest
		}
	}
	return seed
}

// ensureSeeded places a new machine, first putting the seed on a host that
// lacks it. Hosts that share a seed with other attempts keep it until no
// sitting needs it.
func (o *owner) ensureSeeded(ctx context.Context, host HostReport, grant GrantRef, spec MachineSpec) (Machine, error) {
	machine, err := o.deps.Hosts.Ensure(ctx, grant, spec)
	if !errors.Is(err, ErrSeedMissing) {
		return machine, err
	}
	if err = o.deps.Hosts.PutSeed(ctx, host, o.seed.files, o.openSeedFile); err != nil {
		o.report(fmt.Errorf("put the execution seed: %w", err))
		return nil, err
	}
	return o.deps.Hosts.Ensure(ctx, grant, spec)
}

func (o *owner) openSeedFile(ctx context.Context, path string) (io.ReadCloser, error) {
	object, ok := o.seed.objects[path]
	if !ok {
		return nil, errors.New("the execution seed has no such file")
	}
	return o.deps.Content.OpenStarterWorkspaceObject(ctx, object)
}

// cleanupSeeds deletes the seeds no revision in use names. Every node runs
// it; deleting a seed twice is harmless, and so is deleting one a machine
// was just created from: the machine keeps its copy, and the next placement
// that needs it puts it again.
func (n *Node) cleanupSeeds(ctx context.Context) error {
	var keep map[string]bool
	for _, report := range n.hosts.Reports(ctx) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		seeds, err := n.hosts.Seeds(ctx, report)
		if err != nil {
			n.Report("", err)
			continue
		}
		if len(seeds) > 0 && keep == nil {
			if keep, err = n.seedsInUse(ctx); err != nil {
				return err
			}
		}
		for _, digest := range seeds {
			if !keep[digest] {
				if err := n.hosts.DeleteSeed(ctx, report, digest); err != nil {
					n.Report("", err)
				}
			}
		}
	}
	return nil
}

// seedsInUse names the seeds of the revisions in use. A sealed revision's
// seed never changes, so its digest is remembered while it stays in use.
func (n *Node) seedsInUse(ctx context.Context) (map[string]bool, error) {
	revisions, err := n.deps.Environments.ListSeedRevisions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the revisions that keep execution seeds: %w", err)
	}
	keep := map[string]bool{}
	digests := make(map[model.ExamRevisionID]string, len(revisions))
	for _, revision := range revisions {
		digest, known := n.seedDigests[revision]
		if !known {
			files, err := n.deps.Environments.RevisionSeedFiles(ctx, revision)
			if err != nil {
				return nil, fmt.Errorf("read an execution seed: %w", err)
			}
			digest = seedOf(n.hosts, files).digest
		}
		digests[revision] = digest
		keep[digest] = true
	}
	n.seedDigests = digests
	return keep, nil
}
