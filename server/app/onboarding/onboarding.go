// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package onboarding owns bringing people into the installation: invitations,
// public self-registration, academic administration batches, onboarding
// imports and student progression.
//
// Imports are optional: a store catalog without the academic administration
// stores builds a Service whose import use cases refuse with
// onboarding_import.unavailable. Ports holds trusted entry points that only
// composition receives; they stay off Service so no transport can reach them.
package onboarding

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/sudosylabs/proctor/server/app/academic"
	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/administration"
	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/app/paging"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/user"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// OnboardingImportFiles stores the private uploaded files of onboarding imports.
type OnboardingImportFiles interface {
	StageOnboardingImport(context.Context, model.OnboardingImportID, io.Reader, int64) (string, int64, error)
	IsOnboardingImportTooLarge(error) bool
	OpenOnboardingImport(context.Context, model.OnboardingImportID) (io.ReadCloser, error)
	RemoveOnboardingImport(context.Context, model.OnboardingImportID) error
	ListOnboardingImportFiles(context.Context, string, int, time.Time) ([]model.OnboardingImportID, string, error)
}

// AccountOperations revalidates saved import principals and applies account rows.
type AccountOperations interface {
	ValidatePrincipal(context.Context, model.Principal) error
	SetUserEnabled(context.Context, invocation.Invocation, identity.SetUserEnabledCommand) (*model.User, error)
	RevokeUserSessions(context.Context, invocation.Invocation, identity.RevokeUserSessionsCommand) error
}

// AcademicOperations applies membership and affiliation rows through the
// academic area's audited commands.
type AcademicOperations interface {
	CreateAffiliation(context.Context, invocation.Invocation, academic.CreateAffiliationCommand) (*model.Affiliation, error)
	EndAffiliation(context.Context, invocation.Invocation, academic.EndAffiliationCommand) (*model.Affiliation, error)
	CreateAcademicUnitMember(context.Context, invocation.Invocation, academic.CreateAcademicUnitMemberCommand) (*model.AcademicUnitMember, error)
	EndAcademicUnitMember(context.Context, invocation.Invocation, academic.EndAcademicUnitMemberCommand) (*model.AcademicUnitMember, error)
	EnrollClassMember(context.Context, invocation.Invocation, academic.EnrollClassMemberCommand) (*model.ClassEnrollment, error)
	EndClassMember(context.Context, invocation.Invocation, academic.EndClassMemberCommand) (*model.ClassMember, error)
}

// RoleBindingOperations applies role-binding rows through administration.
type RoleBindingOperations interface {
	CreateRoleBinding(context.Context, invocation.Invocation, administration.CreateRoleBindingCommand) (*model.RoleBinding, error)
	EndRoleBinding(context.Context, invocation.Invocation, administration.EndRoleBindingCommand) (*model.RoleBinding, error)
}

// UserDirectory reads the authorized user pages used by filter previews.
type UserDirectory interface {
	SearchUserPage(context.Context, invocation.Invocation, user.SearchUsersQuery) (paging.Page[*model.User], error)
}

// Dependencies are the collaborators New wires into the Service. Hasher and
// Attempts are shared with every other password flow.
type Dependencies struct {
	LiveAuthentication *identity.LiveAuthentication
	Store              store.Catalog
	Content            OnboardingImportFiles
	Authorizer         *access.Authorizer
	Auditor            *access.Auditor
	Mail               *mail.Composer
	Hasher             *identity.PasswordHasher
	Attempts           *identity.AttemptAccounting
	Identity           AccountOperations
	Academic           AcademicOperations
	Administration     RoleBindingOperations
	// Users may be nil; filter previews are then unavailable.
	Users         UserDirectory
	Publisher     realtime.Publisher
	Authorization access.AuthorizationInvalidator
	Wake          func()

	NodeID                  string
	PublicURL               string
	AccountRecovery         identity.AccountRecoveryPolicy
	RecentAuthenticationTTL time.Duration
}

// Service holds every onboarding use case.
type Service struct {
	live                  *identity.LiveAuthentication
	invitations           store.InvitationStore
	browserAuthentication store.BrowserAuthenticationStore
	institutions          store.InstitutionStore
	academicUnits         store.AcademicUnitStore
	programmes            store.ProgrammeStore
	levels                store.ProgrammeLevelStore
	periods               store.AcademicPeriodStore
	classes               store.ClassStore
	roles                 store.RoleStore
	users                 store.UserStore
	accessPolicies        store.AccessPolicyStore
	commandOutcomes       store.CommandOutcomeStore
	tokens                store.PersonalAccessTokenStore
	affiliations          store.AffiliationStore
	unitMembers           store.AcademicUnitMemberStore
	classMembers          store.ClassMemberStore
	roleBindings          store.RoleBindingStore

	// imports is nil when the catalog has no onboarding imports; every
	// import use case then refuses (see requireImports).
	imports store.OnboardingImportStore
	content OnboardingImportFiles

	// authorizer may be nil; every authorization then refuses with
	// invitation.unavailable.
	authorizer *access.Authorizer
	auditor    access.MutationAuditAdapter
	mail       *mail.Composer
	hasher     *identity.PasswordHasher
	// hashHook is set only by tests, to reach hashing failures the real
	// derivation never returns.
	hashHook       func(context.Context, string) (string, error)
	attempts       *identity.AttemptAccounting
	publisher      realtime.Publisher
	authorization  access.AuthorizationInvalidator
	academic       AcademicOperations
	administration RoleBindingOperations
	identity       AccountOperations
	// directory may be nil; filter previews then refuse.
	directory UserDirectory
	wake      func()

	nodeID    string
	publicURL string
	// rateLimit bounds invitation claim and public registration attempts.
	rateLimit               identity.LoginRateLimitPolicy
	emailVerificationTTL    time.Duration
	recentAuthenticationTTL time.Duration
	newToken                func() string
	now                     func() time.Time
}

// Ports are trusted entry points for composition only. None authorizes a
// transport caller, so none may be exposed on Service.
type Ports struct {
	// CountOpenImports and ImportJobs are nil when the Service has no
	// onboarding imports.
	CountPendingInvitations func(context.Context, invocation.Invocation, int) (int, error)
	CountOpenImports        func(context.Context, invocation.Invocation, int) (int, error)
	ImportJobs              jobs.OnboardingImportService
}

// New builds the Service and its Ports, refusing missing collaborators.
func New(deps Dependencies) (*Service, Ports, error) {
	if deps.Store == nil {
		return nil, Ports{}, errors.New("onboarding store catalog is required")
	}

	catalog := deps.Store
	if catalog.Invitation() == nil ||
		catalog.Class() == nil ||
		catalog.AcademicPeriod() == nil ||
		catalog.AcademicUnit() == nil ||
		catalog.Role() == nil ||
		deps.Auditor == nil ||
		deps.Publisher == nil ||
		deps.NodeID == "" ||
		deps.PublicURL == "" ||
		deps.RecentAuthenticationTTL <= 0 {
		return nil, Ports{}, errors.New("invitation service dependencies are invalid")
	}

	if catalog.BrowserAuthentication() == nil ||
		catalog.Institution() == nil ||
		model.ValidateBrowserAuthenticationIssuer(deps.PublicURL, true) != nil {
		return nil, Ports{}, errors.New("browser invitation dependencies are invalid")
	}

	rateLimit := deps.AccountRecovery.RateLimit
	if catalog.User() == nil ||
		deps.Attempts == nil ||
		rateLimit.Window <= 0 ||
		rateLimit.MaximumAttempts <= 0 ||
		rateLimit.MaximumSourceAttempts <= 0 ||
		deps.AccountRecovery.EmailVerificationTTL <= 0 {
		return nil, Ports{}, errors.New("public registration dependencies are invalid")
	}

	s := &Service{
		live:                  deps.LiveAuthentication,
		invitations:           catalog.Invitation(),
		browserAuthentication: catalog.BrowserAuthentication(),
		institutions:          catalog.Institution(),
		academicUnits:         catalog.AcademicUnit(),
		programmes:            catalog.Programme(),
		levels:                catalog.ProgrammeLevel(),
		periods:               catalog.AcademicPeriod(),
		classes:               catalog.Class(),
		roles:                 catalog.Role(),
		users:                 catalog.User(),
		accessPolicies:        catalog.AccessPolicy(),
		commandOutcomes:       catalog.CommandOutcome(),
		tokens:                catalog.PersonalAccessToken(),
		affiliations:          catalog.Affiliation(),
		unitMembers:           catalog.AcademicUnitMember(),
		classMembers:          catalog.ClassMember(),
		roleBindings:          catalog.RoleBinding(),

		authorizer:              deps.Authorizer,
		auditor:                 deps.Auditor.MutationAudit(),
		mail:                    deps.Mail,
		hasher:                  deps.Hasher,
		attempts:                deps.Attempts,
		publisher:               deps.Publisher,
		authorization:           deps.Authorization,
		academic:                deps.Academic,
		administration:          deps.Administration,
		identity:                deps.Identity,
		directory:               deps.Users,
		nodeID:                  deps.NodeID,
		publicURL:               deps.PublicURL,
		rateLimit:               rateLimit,
		emailVerificationTTL:    deps.AccountRecovery.EmailVerificationTTL,
		recentAuthenticationTTL: deps.RecentAuthenticationTTL,
		newToken:                model.NewCredentialToken,
		now:                     time.Now,
	}
	enabled, err := onboardingImportsEnabled(deps)
	if err != nil {
		return nil, Ports{}, err
	}

	ports := Ports{CountPendingInvitations: s.countPendingInvitations}
	if enabled {
		s.imports = announcingImports{OnboardingImportStore: catalog.OnboardingImport(), service: s}
		s.content, s.wake = deps.Content, deps.Wake
		ports.CountOpenImports, ports.ImportJobs = s.countOpenOnboardingImports, onboardingImportJobs{service: s}
	}

	return s, ports, nil
}

// onboardingImportsEnabled reports false only for a deliberately reduced test
// catalog without the academic stores; a partial production catalog is an error.
func onboardingImportsEnabled(deps Dependencies) (bool, error) {
	catalog := deps.Store
	if catalog.OnboardingImport() == nil {
		return false, errors.New("onboarding import persistence is required")
	}
	if deps.Content == nil {
		return false, errors.New("onboarding import file content is required")
	}
	if catalog.PersonalAccessToken() == nil || catalog.User() == nil {
		return false, errors.New("onboarding import credential stores are required")
	}

	if catalog.Institution() == nil ||
		catalog.AcademicUnit() == nil ||
		catalog.Programme() == nil ||
		catalog.ProgrammeLevel() == nil ||
		catalog.AcademicPeriod() == nil ||
		catalog.Class() == nil ||
		catalog.Role() == nil {
		return false, nil
	}

	if deps.Identity == nil {
		return false, errors.New("onboarding import application collaborators are required")
	}
	if catalog.Affiliation() == nil || catalog.AcademicUnitMember() == nil || catalog.ClassMember() == nil || catalog.RoleBinding() == nil {
		return false, errors.New("onboarding import academic administration stores are required")
	}

	return true, nil
}

func (s *Service) hashPassword(ctx context.Context, password string) (string, error) {
	if s.hashHook != nil {
		return s.hashHook(ctx, password)
	}
	return s.live.Hasher(s.hasher).Hash(ctx, password)
}

func (s *Service) recoveryLimit() identity.LoginRateLimitPolicy {
	if p := s.live.Active(); p != nil {
		return p.Recovery.RateLimit
	}
	return s.rateLimit
}
func (s *Service) verificationTTL() time.Duration {
	if p := s.live.Active(); p != nil {
		return p.Recovery.EmailVerificationTTL
	}
	return s.emailVerificationTTL
}
