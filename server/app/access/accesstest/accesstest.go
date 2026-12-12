// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package accesstest builds a real access.Authorizer and access.Auditor over
// in-memory stores. Tests grant a caller roles instead of faking the
// decision, so they exercise the same code production runs.
package accesstest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// Grant gives a user the actions at one scope. A zero ScopeType grants them
// institution-wide.
type Grant struct {
	UserID    model.UserID
	Actions   []model.Action
	ScopeType model.RoleScopeType
	ScopeID   string
}

// Options describe the records the authorizer decides over.
type Options struct {
	Grants []Grant
	// InstitutionLookupError fails the singleton lookup before authorization.
	InstitutionLookupError error
	// Units are the academic units grants and resources may name. The
	// fixture keeps its own copies, so parallel tests may share them: a copy
	// with no institution joins the fixture's, and Fixture.Units returns the
	// copies for the test's own Store. A grant at an unlisted unit creates it
	// as a root.
	Units []*model.AcademicUnit
	// Users should be the test's own user store, so the authorizer and the
	// service under test see the same users; nil means no user resolves.
	Users store.UserStore
	// These should be the test's own stores as well. A nil Classes or AcademicPeriods
	// resolves nothing; a nil Programmes or ProgrammeLevels leaves those
	// resources unavailable, as production does without them.
	Classes         store.ClassStore
	AcademicPeriods store.AcademicPeriodStore
	Programmes      store.ProgrammeStore
	ProgrammeLevels store.ProgrammeLevelStore
	// Exams, Sittings and Submissions resolve through their Resolve methods;
	// nil resolves nothing.
	Exams       store.ExamAuthoringStore
	Sittings    store.ExamSittingStore
	Submissions store.ExamSubmissionStore
	// Now is the decision clock; nil means time.Now.
	Now func() time.Time
	// Observe, when set, is told what the authorizer and auditor do, in
	// order, so a test can place them in the log its other fakes share:
	//   "grants"                    the caller's role bindings were read
	//   "decision:<action>:<status>" a decision was recorded
	//   "audit-begin:<action>"       a mutation attempt was recorded
	//   "audit-<status>"             an attempt was completed
	Observe func(string)
}

// Fixture is a ready authorizer and the auditor recording its decisions.
type Fixture struct {
	Institution *model.Institution
	Authorizer  *access.Authorizer
	Auditor     *access.Auditor
	Audits      *Audits
	units       *academicUnits
}

// Units returns the fixture's copies of Options.Units, in their institution.
// A test whose Store also holds the units should hold these, so the Store and
// the authorizer see one value.
func (f *Fixture) Units(given []*model.AcademicUnit) []*model.AcademicUnit {
	copies := make([]*model.AcademicUnit, 0, len(given))
	for _, unit := range given {
		copies = append(copies, f.units.units[unit.ID])
	}
	return copies
}

// New fails t on a setup error.
func New(t testing.TB, options Options) *Fixture {
	t.Helper()

	institution := &model.Institution{ID: model.NewInstitutionID(), Name: "Test Institution"}
	units := &academicUnits{units: map[model.AcademicUnitID]*model.AcademicUnit{}}
	// Each unit is copied: parallel tests share the units they pass in, and
	// filling in the institution on the caller's value is a data race.
	for _, given := range options.Units {
		unit := *given
		if unit.InstitutionID.IsZero() {
			unit.InstitutionID = institution.ID
		}
		units.units[unit.ID] = &unit
	}
	for _, grant := range options.Grants {
		id := model.AcademicUnitID(grant.ScopeID)
		if _, known := units.units[id]; grant.ScopeType == model.RoleScopeAcademicUnit && !known {
			units.units[id] = &model.AcademicUnit{ID: id, InstitutionID: institution.ID, Name: "Unit " + grant.ScopeID}
		}
	}
	users := options.Users
	if users == nil {
		users = noUsers{}
	}
	var classes store.ClassStore = noClasses{}
	if options.Classes != nil {
		classes = options.Classes
	}
	var periods store.AcademicPeriodStore = noAcademicPeriods{}
	if options.AcademicPeriods != nil {
		periods = options.AcademicPeriods
	}
	var exams store.ExamAuthoringStore = noExams{}
	if options.Exams != nil {
		exams = options.Exams
	}
	var sittings store.ExamSittingStore = noSittings{}
	if options.Sittings != nil {
		sittings = options.Sittings
	}
	var submissions store.ExamSubmissionStore = noSubmissions{}
	if options.Submissions != nil {
		submissions = options.Submissions
	}

	roles := &roleStore{roles: map[model.RoleID]*model.Role{}}
	observe := options.Observe
	if observe == nil {
		observe = func(string) {}
	}
	bindings := &roleBindingStore{observe: observe}
	for _, grant := range options.Grants {
		role := &model.Role{ID: model.NewRoleID(), Name: "test-" + string(grant.ScopeType)}
		for _, action := range grant.Actions {
			role.Permissions = append(role.Permissions, string(action))
		}
		roles.roles[role.ID] = role

		scopeType, scopeID := grant.ScopeType, grant.ScopeID
		if scopeType == "" {
			scopeType, scopeID = model.RoleScopeInstitution, institution.ID.String()
		}
		bindings.bindings = append(bindings.bindings, &model.RoleBinding{
			ID: model.NewRoleBindingID(), UserID: grant.UserID, RoleID: role.ID,
			ScopeType: scopeType, ScopeID: scopeID,
		})
	}

	institutions := institutionStore{institution: institution, lookupErr: options.InstitutionLookupError}
	audits := &Audits{observe: observe}
	auditor, err := access.NewAuditor(access.AuditorDependencies{Audits: audits, Institutions: institutions, NodeID: "test-node"})
	require.NoError(t, err)

	resolver, err := access.NewScopeResolver(access.ScopeResolverDependencies{
		Institutions: institutions, AcademicUnits: units, Classes: classes, Users: users,
		ClassMembers: noClassMembers{}, Exams: exams, Sittings: sittings,
		Submissions: submissions, AcademicPeriods: periods,
		Programmes: options.Programmes, ProgrammeLevels: options.ProgrammeLevels,
	})
	require.NoError(t, err)

	authorizer, err := access.NewAuthorizer(access.AuthorizerDependencies{
		Roles: roles, Bindings: bindings, Resolver: resolver, Audit: auditor, Now: options.Now,
	})
	require.NoError(t, err)

	return &Fixture{Institution: institution, Authorizer: authorizer, Auditor: auditor, Audits: audits, units: units}
}

// Audits is an in-memory audit store that keeps every event it is given.
type Audits struct {
	store.AuditStore
	observe func(string)

	mu          sync.Mutex
	events      []*model.AuditEvent
	attempts    map[model.AuditEventID]bool
	attemptErr  error
	decisionErr error
	completeErr error
}

// FailAttempts makes every later save of a mutation attempt return err, as
// an audit store that became unavailable after the decision would.
func (a *Audits) FailAttempts(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attemptErr = err
}

// FailDecisions makes every later save of an authorization decision return
// err, as an audit store that became unavailable would.
func (a *Audits) FailDecisions(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.decisionErr = err
}

// FailCompletions makes every later completion of an attempt return err.
func (a *Audits) FailCompletions(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.completeErr = err
}

// Attempts returns the recorded mutation attempts, completed or not.
func (a *Audits) Attempts() []*model.AuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var attempts []*model.AuditEvent
	for _, event := range a.events {
		if a.attempts[event.ID] {
			attempts = append(attempts, event)
		}
	}
	return attempts
}

// Events returns every recorded event in the order it was saved: attempts,
// decisions and the terminal failures an auditor records directly. An
// attempt shows its outcome once completed.
func (a *Audits) Events() []*model.AuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]*model.AuditEvent(nil), a.events...)
}

// Decisions returns the recorded authorization decisions, in order.
func (a *Audits) Decisions() []*model.AuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var decisions []*model.AuditEvent
	for _, event := range a.events {
		if !a.attempts[event.ID] {
			decisions = append(decisions, event)
		}
	}
	return decisions
}

// Save refuses an attempt after FailAttempts and a decision after
// FailDecisions.
func (a *Audits) Save(_ context.Context, event *model.AuditEvent) (*model.AuditEvent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if event.Status == model.AuditStatusAttempt {
		a.observe("audit-begin:" + event.Action)
		if a.attemptErr != nil {
			return nil, a.attemptErr
		}
	} else {
		a.observe("decision:" + event.Action + ":" + string(event.Status))
		if a.decisionErr != nil {
			return nil, a.decisionErr
		}
	}
	saved := *event
	if saved.ID.IsZero() {
		saved.ID = model.NewAuditEventID()
	}
	a.events = append(a.events, &saved)
	if saved.Status == model.AuditStatusAttempt {
		if a.attempts == nil {
			a.attempts = map[model.AuditEventID]bool{}
		}
		a.attempts[saved.ID] = true
	}
	return &saved, nil
}

// Complete records the outcome of a kept attempt.
func (a *Audits) Complete(_ context.Context, completion *store.AuditCompletion) (*model.AuditEvent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.observe("audit-" + string(completion.Status))
	if a.completeErr != nil {
		return nil, a.completeErr
	}
	for _, event := range a.events {
		if event.ID == completion.ID {
			event.Status = completion.Status
			event.ErrorCode = completion.ErrorCode
			event.Result = completion.Result
			return event, nil
		}
	}
	return nil, store.NewErrNotFound("audit_event", completion.ID.String())
}

type institutionStore struct {
	store.InstitutionStore
	institution *model.Institution
	lookupErr   error
}

func (s institutionStore) Get(context.Context, model.InstitutionID) (*model.Institution, error) {
	return s.institution, nil
}

func (s institutionStore) GetSingleton(context.Context) (*model.Institution, error) {
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	return s.institution, nil
}

type academicUnits struct {
	store.AcademicUnitStore
	units map[model.AcademicUnitID]*model.AcademicUnit
}

func (s *academicUnits) Get(_ context.Context, id model.AcademicUnitID) (*model.AcademicUnit, error) {
	unit, ok := s.units[id]
	if !ok {
		return nil, store.NewErrNotFound("academic_unit", id.String())
	}
	return unit, nil
}

// ListAncestors returns the unit and its parents, nearest first.
func (s *academicUnits) ListAncestors(_ context.Context, id model.AcademicUnitID) ([]*model.AcademicUnit, error) {
	var chain []*model.AcademicUnit
	for unit, ok := s.units[id]; ok; unit, ok = s.units[unit.ParentID] {
		chain = append(chain, unit)
		if unit.ParentID.IsZero() {
			break
		}
	}
	return chain, nil
}

type roleStore struct {
	store.RoleStore
	roles map[model.RoleID]*model.Role
}

func (s *roleStore) GetByIDs(_ context.Context, ids []model.RoleID) ([]*model.Role, error) {
	roles := make([]*model.Role, 0, len(ids))
	for _, id := range ids {
		if role, ok := s.roles[id]; ok {
			roles = append(roles, role)
		}
	}
	return roles, nil
}

type roleBindingStore struct {
	store.RoleBindingStore
	observe  func(string)
	bindings []*model.RoleBinding
}

// ListCurrentGrants returns the fixture's active grants.
func (s *roleBindingStore) ListCurrentGrants(_ context.Context, userID model.UserID, _ store.RoleGrantQuery) ([]*model.RoleBinding, error) {
	s.observe("grants")
	var bindings []*model.RoleBinding
	for _, binding := range s.bindings {
		if binding.UserID == userID {
			bindings = append(bindings, binding)
		}
	}
	return bindings, nil
}

type noUsers struct{ store.UserStore }

func (noUsers) Get(_ context.Context, id model.UserID) (*model.User, error) {
	return nil, store.NewErrNotFound("user", id.String())
}

type noClasses struct{ store.ClassStore }

func (noClasses) Get(_ context.Context, id model.ClassID) (*model.Class, error) {
	return nil, store.NewErrNotFound("class", id.String())
}

type noExams struct{ store.ExamAuthoringStore }

func (noExams) Resolve(_ context.Context, id model.ExamID) (*model.Exam, error) {
	return nil, store.NewErrNotFound("exam", id.String())
}

type noSittings struct{ store.ExamSittingStore }

func (noSittings) Resolve(_ context.Context, id model.ExamSittingID) (*store.ExamSittingSnapshot, error) {
	return nil, store.NewErrNotFound("exam_sitting", id.String())
}

type noSubmissions struct{ store.ExamSubmissionStore }

func (noSubmissions) Resolve(_ context.Context, id model.SubmissionID) (*store.ExamSubmissionAuthorization, error) {
	return nil, store.NewErrNotFound("submission", id.String())
}

type (
	noClassMembers    struct{ store.ClassMemberStore }
	noAcademicPeriods struct{ store.AcademicPeriodStore }
)
