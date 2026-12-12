// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package mail

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/paging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

// An operator may send testRateLimitMaximum test messages in each
// testRateLimitWindow.
const (
	testRateLimitWindow  = time.Hour
	testRateLimitMaximum = 3
)

// DeliveryView is the operator projection of one delivery: never its
// recipient address or content. RecipientDisplayName is present only while
// the viewer can see that user through the directory; an invitation delivery
// has no user and so no name.
type DeliveryView struct {
	ID                                          model.MailDeliveryID
	OccurrenceID                                model.MailOccurrenceID
	TargetUserID                                model.UserID
	TargetInvitationID                          model.InvitationID
	TemplateKey                                 model.MailTemplateKey
	TemplateDigest                              string
	MaskedRecipient                             string
	State                                       model.MailDeliveryState
	CreatedAt, UpdatedAt, MessageDate, Deadline time.Time
	MessageID                                   string
	AttemptCount                                int
	AcceptedAt, FailedAt                        model.OptionalTime
	PublicFailureCode                           string
	RecipientDisplayName                        string
}

// DeliveryPage is one page of mail deliveries; only the first page is
// counted (see paging.Total).
type DeliveryPage struct {
	Items   []DeliveryView
	HasMore bool
	paging.Total
}

// ListDeliveriesQuery lists newest first by Order's instant (last update when
// empty), or oldest first when Ascending. RecipientUserID keeps the
// deliveries addressed to that user; mail history is never searched by
// address.
type ListDeliveriesQuery struct {
	States          []model.MailDeliveryState
	TemplateKeys    []model.MailTemplateKey
	RecipientUserID model.UserID
	CreatedAfter    time.Time
	CreatedBefore   time.Time
	Order           store.MailDeliveryOrder
	Ascending       bool
	BeforeAt        time.Time
	BeforeID        model.MailDeliveryID
	Limit           int
}

// InstitutionAuthorization authorizes a mail operator action on the
// institution. It is not access.Authorizer.AuthorizeInstitution because an
// unreadable institution is reported as mail.unavailable here.
type InstitutionAuthorization struct {
	Authorizer   *access.Authorizer
	Institutions store.InstitutionStore
}

// AuthorizeInstitution reads the institution and authorizes action on it.
func (a InstitutionAuthorization) AuthorizeInstitution(
	ctx context.Context,
	inv invocation.Invocation,
	action model.Action,
) (model.Resource, error) {
	if a.Authorizer == nil || a.Institutions == nil {
		return model.Resource{}, apperror.New("mail.unavailable")
	}

	institution, err := a.Institutions.GetSingleton(ctx)
	if err != nil || institution == nil || !institution.ID.IsValid() {
		return model.Resource{}, apperror.New("mail.unavailable").Wrap(err)
	}

	resource := model.Resource{Type: model.ResourceInstitution, ID: institution.ID.String()}
	if err = a.Authorizer.Authorize(ctx, inv, action, resource); err != nil {
		return model.Resource{}, err
	}

	return resource, nil
}

// GrantedUserVisibility reports the users the principal can see now, as the
// user directory applies it, without recording a decision.
func (a InstitutionAuthorization) GrantedUserVisibility(ctx context.Context, principal model.Principal) (store.UserVisibilityScope, error) {
	if a.Authorizer == nil {
		return store.UserVisibilityScope{}, apperror.New("mail.unavailable")
	}
	return a.Authorizer.GrantedUserVisibility(ctx, principal)
}

// testLimiter reports whether a user has now sent more than maximum test
// mails within window. Production passes the identity area's attempt
// accounting, which this package cannot import.
type testLimiter interface {
	AccountMailTest(ctx context.Context, userID model.UserID, window time.Duration, maximum int) (bool, error)
}

// OperationsDependencies are the collaborators of Operations, validated once
// by NewOperations. Without RekeyJobs and Wake, payload-key rotation and the
// post-queue job wake answer that mail is unavailable.
type OperationsDependencies struct {
	CurrentPreparation      CurrentPreparation
	Mail                    store.MailStore
	Users                   store.UserStore
	Authorization           InstitutionAuthorization
	Audit                   *access.Auditor
	Attempts                testLimiter
	Renderer                *TemplateRenderer
	Sender                  Sender
	Metrics                 MetricsReader
	Sealer                  *secretseal.Sealer
	RecentAuthenticationTTL time.Duration
	CurrentRecentTTL        func() time.Duration
	Now                     func() time.Time
	InstitutionName         func() string
	RekeyJobs               store.JobStore
	Wake                    func()
}

// Operations holds the operator mail use cases. A nil Operations answers that
// mail operations are unavailable.
type Operations struct {
	deps OperationsDependencies

	audit access.MailAuditAdapter
	// rekeyAudit fails the attempt of a rotation that does not commit; the
	// store completes a committed one.
	rekeyAudit access.MutationAuditAdapter
	rekeyJobs  store.JobStore

	composer *Composer

	wake func()
}

// NewOperations also builds the Composer test mail is prepared with. It
// refuses a missing collaborator, and an enabled sender without secret
// sealing.
func NewOperations(deps OperationsDependencies) (*Operations, error) {
	if deps.Mail == nil ||
		deps.Users == nil ||
		deps.Authorization.Authorizer == nil ||
		deps.Authorization.Institutions == nil ||
		deps.Audit == nil ||
		deps.Attempts == nil ||
		deps.Renderer == nil ||
		deps.Sender == nil ||
		deps.Metrics == nil ||
		deps.Now == nil ||
		deps.RecentAuthenticationTTL <= 0 {
		return nil, errors.New("mail service dependencies are invalid")
	}

	if deps.Sender.Enabled() && deps.Sealer == nil {
		return nil, errors.New("enabled mail requires secret sealing")
	}

	composer, err := NewComposer(ComposerDependencies{
		Current:     deps.CurrentPreparation,
		Renderer:    deps.Renderer,
		Sender:      deps.Sender,
		Sealer:      deps.Sealer,
		Institution: deps.InstitutionName,
	})
	if err != nil {
		return nil, err
	}

	return &Operations{
		deps:       deps,
		audit:      deps.Audit.MailAudit(),
		rekeyAudit: deps.Audit.MutationAudit(),
		rekeyJobs:  deps.RekeyJobs,
		composer:   composer,
		wake:       deps.Wake,
	}, nil
}

// GetMailMetrics returns the current delivery metrics snapshot.
func (s *Operations) GetMailMetrics(ctx context.Context, inv invocation.Invocation) (MetricsSnapshot, error) {
	if s == nil {
		return MetricsSnapshot{}, apperror.New("mail.unavailable")
	}
	if _, err := s.deps.Authorization.AuthorizeInstitution(ctx, inv, model.ActionMailView); err != nil {
		return MetricsSnapshot{}, err
	}
	return s.deps.Metrics.Snapshot(), nil
}

// SendTestMail queues a rate-limited test message to the recently
// authenticated caller's own verified address, with audit.
func (s *Operations) SendTestMail(ctx context.Context, inv invocation.Invocation) (DeliveryView, error) {
	if s == nil {
		return DeliveryView{}, apperror.New("mail.unavailable")
	}

	principal := inv.Principal()
	if err := access.RequireRecentSession(principal, s.deps.Now(), s.currentRecentTTL()); err != nil {
		return DeliveryView{}, err
	}

	institutionResource, err := s.deps.Authorization.AuthorizeInstitution(ctx, inv, model.ActionMailManage)
	if err != nil {
		return DeliveryView{}, err
	}
	if err = s.checkTestRateLimit(ctx, principal.UserID); err != nil {
		return DeliveryView{}, err
	}
	if !s.deps.Sender.Enabled() || s.deps.Sealer == nil {
		return DeliveryView{}, apperror.New("mail.unavailable")
	}

	user, err := s.deps.Users.Get(ctx, principal.UserID)
	if err != nil {
		return DeliveryView{}, storeErrors.Translate(err)
	}
	if user == nil || user.Validate() != nil || user.ID != principal.UserID {
		return DeliveryView{}, apperror.New("mail.unavailable")
	}
	if !user.EmailVerified {
		return DeliveryView{}, apperror.New("mail.recipient_unverified")
	}
	if !user.IsActive() {
		return DeliveryView{}, apperror.New("mail.recipient_ineligible")
	}

	now := model.TimeUTC(s.deps.Now())
	prepared, err := s.composer.PrepareOperatorTest(NoticePreparation{Recipient: user, At: now})
	if err != nil {
		return DeliveryView{}, apperror.New("mail.unavailable").Wrap(err)
	}
	if prepared.Delivery.State != model.MailDeliveryQueued {
		return DeliveryView{}, apperror.New("mail.unavailable")
	}

	audit, err := s.audit.PrepareTest(ctx, inv, institutionResource, prepared.Delivery.ID)
	if err != nil {
		return DeliveryView{}, err
	}

	created, err := s.deps.Mail.EnqueueTest(ctx, &store.MailTestEnqueue{
		Occurrence: prepared.Occurrence,
		Delivery:   prepared.Delivery,
		Job:        prepared.Job,
		AuditEvent: audit,
	})
	if err != nil {
		return DeliveryView{}, storeErrors.Translate(err)
	}
	if s.wake != nil {
		s.wake()
	}

	return deliveryView(created), nil
}

// GetMailDelivery returns one delivery.
func (s *Operations) GetMailDelivery(
	ctx context.Context,
	inv invocation.Invocation,
	id model.MailDeliveryID,
) (DeliveryView, error) {
	if s == nil {
		return DeliveryView{}, apperror.New("mail.unavailable")
	}

	principal := inv.Principal()
	if principal.Validate() != nil {
		return DeliveryView{}, access.InvalidTokenAppError()
	}
	if _, err := s.deps.Authorization.AuthorizeInstitution(ctx, inv, model.ActionMailView); err != nil {
		return DeliveryView{}, err
	}
	lookup := store.MailDeliveryLookup{ID: id}
	if validationErr := lookup.Validate(); validationErr != nil {
		return DeliveryView{}, apperror.New("request.invalid")
	}

	delivery, err := s.deps.Mail.GetDelivery(ctx, lookup.ID)
	if err != nil {
		return DeliveryView{}, storeErrors.Translate(err)
	}

	views := []DeliveryView{deliveryView(delivery)}
	if err = s.nameRecipients(ctx, principal, views); err != nil {
		return DeliveryView{}, err
	}
	return views[0], nil
}

// ListMailDeliveries lists one page of deliveries.
func (s *Operations) ListMailDeliveries(
	ctx context.Context,
	inv invocation.Invocation,
	query ListDeliveriesQuery,
) (DeliveryPage, error) {
	if s == nil {
		return DeliveryPage{}, apperror.New("mail.unavailable")
	}
	if inv.Principal().Validate() != nil {
		return DeliveryPage{}, access.InvalidTokenAppError()
	}
	if _, err := s.deps.Authorization.AuthorizeInstitution(ctx, inv, model.ActionMailView); err != nil {
		return DeliveryPage{}, err
	}
	order := query.Order
	if order == "" {
		order = store.MailDeliveryOrderUpdated
	}
	if query.Limit < 1 || query.Limit > paging.MaximumLimit || !order.IsValid() ||
		(query.RecipientUserID != "" && !query.RecipientUserID.IsValid()) {
		return DeliveryPage{}, apperror.New("mail.query.invalid")
	}

	options := store.MailDeliveryListOptions{
		States:          query.States,
		TemplateKeys:    query.TemplateKeys,
		RecipientUserID: query.RecipientUserID,
		CreatedAfter:    query.CreatedAfter,
		CreatedBefore:   query.CreatedBefore,
		Order:           order,
		Ascending:       query.Ascending,
		BeforeAt:        query.BeforeAt,
		BeforeID:        query.BeforeID,
		Limit:           query.Limit + 1,
	}
	if err := options.Validate(); err != nil {
		return DeliveryPage{}, listError(err)
	}
	deliveries, err := s.deps.Mail.ListDeliveries(ctx, options)
	if err != nil {
		return DeliveryPage{}, listError(err)
	}

	page := DeliveryPage{HasMore: len(deliveries) > query.Limit}
	deliveries = deliveries[:min(len(deliveries), query.Limit)]
	page.Items = make([]DeliveryView, 0, len(deliveries))
	for _, delivery := range deliveries {
		page.Items = append(page.Items, deliveryView(delivery))
	}

	total, consistent, err := paging.CountFirst(query.BeforeID.IsZero(), len(page.Items), func(maximum int) (int, error) {
		return s.deps.Mail.CountDeliveries(ctx, options, maximum)
	})
	if err != nil {
		return DeliveryPage{}, listError(err)
	}
	if !consistent {
		return DeliveryPage{}, apperror.New("mail.unavailable")
	}

	page.Total = total
	if err = s.nameRecipients(ctx, inv.Principal(), page.Items); err != nil {
		return DeliveryPage{}, err
	}
	return page, nil
}

// nameRecipients names each recipient only while the viewer can see that
// user now: mail.view shows that a delivery exists and its masked address,
// not whose it is. The name never comes from the delivery's own encrypted
// address, and no address is read.
func (s *Operations) nameRecipients(ctx context.Context, principal model.Principal, views []DeliveryView) error {
	var recipients []model.UserID
	for _, view := range views {
		if !view.TargetUserID.IsZero() && !slices.Contains(recipients, view.TargetUserID) {
			recipients = append(recipients, view.TargetUserID)
		}
	}
	if len(recipients) == 0 {
		return nil
	}

	visibility, err := s.deps.Authorization.GrantedUserVisibility(ctx, principal)
	if err != nil {
		return err
	}
	names, err := s.deps.Users.ListVisibleDisplayNames(ctx, recipients, visibility)
	if err != nil {
		return apperror.New("mail.unavailable").Wrap(err)
	}
	byUser := make(map[model.UserID]string, len(names))
	for _, name := range names {
		byUser[name.UserID] = name.DisplayName
	}
	for index := range views {
		views[index].RecipientDisplayName = byUser[views[index].TargetUserID]
	}
	return nil
}

// CountFailedMailDeliveries counts deliveries in the failed terminal state,
// authorized and audited as ListMailDeliveries is, stopping at maximum.
// Suppressed and canceled deliveries are policy and operator outcomes, not
// failures, so they are not counted.
func (s *Operations) CountFailedMailDeliveries(ctx context.Context, inv invocation.Invocation, maximum int) (int, error) {
	if s == nil {
		return 0, apperror.New("mail.unavailable")
	}
	if inv.Principal().Validate() != nil {
		return 0, access.InvalidTokenAppError()
	}
	if _, err := s.deps.Authorization.AuthorizeInstitution(ctx, inv, model.ActionMailView); err != nil {
		return 0, err
	}

	total, err := s.deps.Mail.CountDeliveries(
		ctx,
		store.MailDeliveryListOptions{States: []model.MailDeliveryState{model.MailDeliveryFailed}},
		maximum,
	)
	if err != nil {
		return 0, storeErrors.Translate(err)
	}

	return total, nil
}

// listError reports invalid filters as the caller's query and anything else
// as the mail store's.
func listError(err error) error {
	var invalid *store.ErrInvalidInput
	if errors.As(err, &invalid) {
		return apperror.New("mail.query.invalid").Wrap(err)
	}
	return storeErrors.Translate(err)
}

// CancelMailDelivery cancels one delivery, with audit.
func (s *Operations) CancelMailDelivery(
	ctx context.Context,
	inv invocation.Invocation,
	id model.MailDeliveryID,
) (DeliveryView, error) {
	if s == nil {
		return DeliveryView{}, apperror.New("mail.unavailable")
	}
	return s.mutate(ctx, inv, "cancel", id, false, s.deps.Mail.CancelDelivery)
}

// RetryMailDelivery retries one delivery, with audit. The retry reuses the
// same delivery, recipient and Message-ID; no operator route can create mail
// of its own.
func (s *Operations) RetryMailDelivery(
	ctx context.Context,
	inv invocation.Invocation,
	id model.MailDeliveryID,
) (DeliveryView, error) {
	if s == nil {
		return DeliveryView{}, apperror.New("mail.unavailable")
	}
	return s.mutate(ctx, inv, "retry", id, true, s.deps.Mail.RetryDelivery)
}

func (s *Operations) mutate(
	ctx context.Context,
	inv invocation.Invocation,
	operation string,
	id model.MailDeliveryID,
	retry bool,
	apply func(context.Context, *store.MailDeliveryMutation) (*model.MailDelivery, error),
) (DeliveryView, error) {
	if err := access.RequireRecentSession(inv.Principal(), s.deps.Now(), s.currentRecentTTL()); err != nil {
		return DeliveryView{}, err
	}

	institutionResource, err := s.deps.Authorization.AuthorizeInstitution(ctx, inv, model.ActionMailManage)
	if err != nil {
		return DeliveryView{}, err
	}
	lookup := store.MailDeliveryLookup{ID: id}
	if validationErr := lookup.Validate(); validationErr != nil {
		return DeliveryView{}, apperror.New("request.invalid")
	}

	delivery, err := s.deps.Mail.GetDelivery(ctx, lookup.ID)
	if err != nil {
		return DeliveryView{}, storeErrors.Translate(err)
	}

	now := model.TimeUTC(s.deps.Now())
	if retry {
		relevance, relevanceErr := evaluateDeliveryRelevance(ctx, delivery)
		if relevanceErr != nil || relevance != deliveryRelevant {
			return DeliveryView{}, apperror.New("mail.conflict").Wrap(relevanceErr)
		}
		if _, transitionErr := delivery.OperatorRetry(now); transitionErr != nil {
			return DeliveryView{}, apperror.New("mail.conflict").Wrap(transitionErr)
		}
	}

	updated, err := access.RunAudited(ctx, s.deps.Audit.MutationAudit(), access.Mutation{
		Invocation: inv,
		Action:     model.ActionMailManage,
		Resource:   model.Resource{Type: model.ResourceMailDelivery, ID: delivery.ID.String()},
		ScopeType:  model.RoleScopeInstitution,
		ScopeID:    institutionResource.ID,
		Operation:  operation,
		Value:      delivery.Auditable(),
		Prior:      delivery.Auditable(),
		At:         now,
	}, func(ctx context.Context, audit access.MutationReference) (*model.MailDelivery, error) {
		return apply(ctx, &store.MailDeliveryMutation{
			ID:               delivery.ID,
			ExpectedRevision: delivery.Revision,
			AuditEventID:     audit.ID,
			AuditAt:          audit.MutationAt,
		})
	}, storeErrors.Translate)
	if err != nil {
		return DeliveryView{}, err
	}

	if retry && s.wake != nil {
		s.wake()
	}

	return deliveryView(updated), nil
}

func (s *Operations) checkTestRateLimit(ctx context.Context, userID model.UserID) error {
	limited, err := s.deps.Attempts.AccountMailTest(ctx, userID, testRateLimitWindow, testRateLimitMaximum)
	if err != nil {
		return apperror.New("mail.unavailable").Wrap(err)
	}
	if limited {
		return apperror.New("mail.test.rate_limited")
	}

	return nil
}

func deliveryView(delivery *model.MailDelivery) DeliveryView {
	if delivery == nil {
		return DeliveryView{}
	}
	return DeliveryView{
		ID:                 delivery.ID,
		OccurrenceID:       delivery.OccurrenceID,
		TargetUserID:       delivery.TargetUserID,
		TargetInvitationID: delivery.TargetInvitationID,
		TemplateKey:        delivery.TemplateKey,
		TemplateDigest:     delivery.TemplateDigest,
		MaskedRecipient:    delivery.MaskedRecipient,
		State:              delivery.State,
		CreatedAt:          delivery.CreatedAt,
		UpdatedAt:          delivery.UpdatedAt,
		MessageDate:        delivery.MessageDate,
		Deadline:           delivery.Deadline,
		MessageID:          delivery.MessageID,
		AttemptCount:       delivery.AttemptCount,
		AcceptedAt:         delivery.AcceptedAt,
		FailedAt:           delivery.FailedAt,
		PublicFailureCode:  delivery.PublicFailureCode,
	}
}

var storeErrors = apperror.StoreTable{
	NotFound:    "resource.not_found",
	Conflict:    "mail.conflict",
	Unavailable: "mail.unavailable",
}

func (s *Operations) currentRecentTTL() time.Duration {
	if s.deps.CurrentRecentTTL != nil {
		return s.deps.CurrentRecentTTL()
	}
	return s.deps.RecentAuthenticationTTL
}
