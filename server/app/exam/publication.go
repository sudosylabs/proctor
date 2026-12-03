// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package exam

import (
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/operational"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Publication freezes drafts into immutable revisions.
type Publication struct {
	revisions           store.ExamRevisionStore
	exams               store.ExamAuthoringStore
	academicUnitMembers store.AcademicUnitMemberStore
	content             RevisionContent

	authorizer              *access.Authorizer
	auditor                 access.MutationAuditAdapter
	publisher               realtime.Publisher
	now                     func() time.Time
	newID                   func() model.ExamRevisionID
	institutionOrigin       string
	currentExecutionEnabled func() bool
	executionEnabled        bool
	assistantEnabled        bool
	currentAssistant        func() (bool, []string)
	assistantProviders      []string
	operational             operational.Recorder
}

// PublicationDependencies are the collaborators of NewPublication.
type PublicationDependencies struct {
	Persistence       store.ExamRevisionStore
	Access            store.ExamAuthoringStore
	Memberships       store.AcademicUnitMemberStore
	Content           RevisionContent
	Authorizer        *access.Authorizer
	Auditor           *access.Auditor
	Publisher         realtime.Publisher
	Now               func() time.Time
	NewID             func() model.ExamRevisionID
	InstitutionOrigin string
	// ExecutionEnabled is whether the installation allows publishing with an
	// execution environment.
	CurrentExecutionEnabled func() bool
	ExecutionEnabled        bool
	AssistantEnabled        bool
	CurrentAssistant        func() (bool, []string)
	AssistantProviders      []string
	Operational             operational.Recorder
}

// NewPublication returns a Publication service, or an error when a required
// dependency is missing.
func NewPublication(deps PublicationDependencies) (*Publication, error) {
	if deps.Persistence == nil ||
		deps.Access == nil ||
		deps.Memberships == nil ||
		deps.Content == nil ||
		deps.Authorizer == nil ||
		deps.Auditor == nil ||
		deps.Publisher == nil ||
		deps.Now == nil ||
		deps.NewID == nil {
		return nil, errors.New("Exam Revision publication dependencies are required")
	}

	return &Publication{
		revisions:           deps.Persistence,
		exams:               deps.Access,
		academicUnitMembers: deps.Memberships,
		content:             deps.Content,
		authorizer:          deps.Authorizer,
		auditor:             deps.Auditor.MutationAudit(),
		publisher:           deps.Publisher,
		now:                 deps.Now,
		newID:               deps.NewID,
		institutionOrigin:   deps.InstitutionOrigin,
		executionEnabled:    deps.ExecutionEnabled, currentExecutionEnabled: deps.CurrentExecutionEnabled,
		assistantEnabled:   deps.AssistantEnabled,
		currentAssistant:   deps.CurrentAssistant,
		assistantProviders: append([]string(nil), deps.AssistantProviders...),
		operational:        deps.Operational,
	}, nil
}

func (p *Publication) assistantAvailability() (bool, []string) {
	if p.currentAssistant != nil {
		return p.currentAssistant()
	}
	return p.assistantEnabled, p.assistantProviders
}

func (p *Publication) executionAvailable() bool {
	if p.currentExecutionEnabled != nil {
		return p.currentExecutionEnabled()
	}
	return p.executionEnabled
}
