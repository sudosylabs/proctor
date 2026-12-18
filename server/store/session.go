// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// SessionRevocation revokes one session and completes its recorded audit
// attempt in the same commit. The UserSession and UserLogout reasons forbid the
// notice mail; every other reason requires it. UserLogout of an absent or
// revoked session succeeds as an audited no-op; any other reason returns
// ErrNotFound for an inactive or another user's session.
type SessionRevocation struct {
	SessionID model.SessionID
	UserID    model.UserID
	// ActorSessionID is the session that asked; the user hears of a session
	// ended from another one, but not of signing a session out itself.
	ActorSessionID model.SessionID
	Occurrence     *model.MailOccurrence
	Delivery       *model.MailDelivery
	DeliveryJob    *model.Job
	RevokedAt      time.Time
	Reason         model.SessionRevocationReason
	AuditEventID   model.AuditEventID
	AuditAt        time.Time
}

// Validate checks the revocation reason before preparing the mutation.
func (in *SessionRevocation) Validate() error {
	_, err := in.ValidatedReason()
	return err
}

// ValidatedReason returns the normalized reason used by the Store's notice and state checks.
func (in *SessionRevocation) ValidatedReason() (model.SessionRevocationReason, error) {
	return validateSessionRevocationReason(in.Reason)
}

func validateSessionRevocationReason(reason model.SessionRevocationReason) (model.SessionRevocationReason, error) {
	reason = model.SessionRevocationReason(model.SanitizeUnicode(string(reason)))
	if !reason.IsValid() {
		return "", NewErrInvalidInput("session", "revocation_reason", nil)
	}
	return reason, nil
}

// SessionRevocationResult is what post-commit realtime invalidation needs.
// Session is nil for a UserLogout no-op, which needs none.
type SessionRevocationResult struct {
	FencedAttempts []model.SessionFencedAttempt
	Session        *model.Session
}

// SessionRename renames a user's browser or CLI session. DeviceName must
// already be normalized with model.NormalizeSessionDeviceName.
type SessionRename struct {
	SessionID    model.SessionID
	UserID       model.UserID
	DeviceName   string
	AuditEventID model.AuditEventID
	AuditAt      time.Time
}

// Validate normalizes the requested name before the mutation is prepared.
func (in *SessionRename) Validate() error {
	name, err := model.NormalizeSessionDeviceName(in.DeviceName)
	if err != nil {
		return err
	}
	in.DeviceName = name
	return nil
}

// ValidateCanonical protects Store callers that bypass the application.
func (in SessionRename) ValidateCanonical() error {
	name := in.DeviceName
	if err := in.Validate(); err != nil || in.DeviceName != name {
		return NewErrInvalidInput("session", "device_name", nil)
	}
	return nil
}

// SessionExpiryEnforcementResult is a session checked against both its
// deadlines. Expired is true only when this call committed the revocation.
type SessionExpiryEnforcementResult struct {
	FencedAttempts []model.SessionFencedAttempt
	Session        *model.Session
	Expired        bool
}

// UserSessionsRevocation revokes every active session of one user. The
// UserAllSessions and UserOtherSessions reasons forbid the notice mail and
// Command; other reasons require the notice. KeepSessionID is required with
// UserOtherSessions and forbidden otherwise; it must name a live session of
// the user at RevokedAt (else ErrNotFound) and that session stays live. With
// nothing to revoke the audit still succeeds and no notice is sent.
type UserSessionsRevocation struct {
	UserID        model.UserID
	KeepSessionID model.SessionID
	Occurrence    *model.MailOccurrence
	Delivery      *model.MailDelivery
	DeliveryJob   *model.Job
	RevokedAt     time.Time
	Reason        model.SessionRevocationReason
	AuditEventID  model.AuditEventID
	AuditAt       time.Time
	Command       *CommandIdempotency
	Replayed      bool
	NoOp          bool
}

// Validate checks the revocation reason before preparing the mutation.
func (in *UserSessionsRevocation) Validate() error {
	_, err := in.ValidatedReason()
	return err
}

// ValidatedReason returns the normalized reason used by the Store's scope and notice checks.
func (in *UserSessionsRevocation) ValidatedReason() (model.SessionRevocationReason, error) {
	return validateSessionRevocationReason(in.Reason)
}

// UserSessionsRevocationResult is what post-commit realtime invalidation
// needs.
type UserSessionsRevocationResult struct {
	FencedAttempts []model.SessionFencedAttempt
	Sessions       []*model.Session
}

// SessionStore persists sessions. Active reads, activity updates and expiry
// compare at UTC microsecond precision, and a session is inactive at either
// deadline.
type SessionStore interface {
	// DatabaseNow supplies the authoritative clock for authentication decisions.
	DatabaseNow(context.Context) (time.Time, error)
	ReauthenticateExternal(context.Context, *SessionExternalReauthentication) (*SessionReauthenticationResult, error)
	ReauthenticatePassword(context.Context, *SessionPasswordReauthentication) (*SessionReauthenticationResult, error)
	Save(context.Context, *SessionCreation) (*model.Session, []*model.SessionCredential, error)
	Get(context.Context, model.SessionID) (*model.Session, error)
	ListByUser(context.Context, *SessionPageQuery) ([]*model.Session, error)
	ListActiveByUser(context.Context, model.UserID, time.Time) ([]*model.Session, error)
	UpdateActivity(context.Context, *SessionActivityUpdate) error
	EnforceExpiry(context.Context, *SessionExpiryEnforcement) (*SessionExpiryEnforcementResult, error)
	// Withdraw takes back a session the system just issued or refreshed: the
	// Desktop nonce could not be stored after the exchange committed, or the
	// user became inactive at refresh. It is a compensation with no actor and
	// no audit; the revocation reason is the record, and any other reason is
	// rejected.
	Withdraw(context.Context, *SessionWithdrawal) (*SessionWithdrawalResult, error)
	Revoke(context.Context, *SessionRevocation) (*SessionRevocationResult, error)
	RevokeAllForUser(context.Context, *UserSessionsRevocation) (*UserSessionsRevocationResult, error)
	// Rename completes the audit in the same transaction. A missing, another
	// user's, revoked, archived or expired session is ErrNotFound. A Desktop
	// session is ErrConflict, since its name belongs to its registration. The
	// row lock serializes a rename with revocation.
	Rename(context.Context, *SessionRename) (*model.Session, error)
	// PurgeRetired deletes retired sessions and their credentials once past
	// their grace and unreferenced.
	PurgeRetired(context.Context, *SessionPurge) (*SessionPurgeResult, error)
}

// SessionPageQuery pages a user's sessions newest first by creation then ID.
// A non-zero ActiveAt keeps only sessions unrevoked and unexpired at that
// instant.
type SessionPageQuery struct {
	UserID          model.UserID
	ActiveAt        time.Time
	BeforeCreatedAt time.Time
	BeforeID        model.SessionID
	Limit           int
}

// MaximumSessionPageSize is a 200-session page plus the look-ahead row.
const MaximumSessionPageSize = 201

// MaximumSessionPurgeBatch bounds one session or credential purge pass.
const MaximumSessionPurgeBatch = 1000

// SessionPurge examines sessions retired (revoked, expired or idle-expired)
// more than Grace ago on the database clock, oldest first after After, and
// deletes the unreferenced ones with their credentials.
type SessionPurge struct {
	Grace time.Duration
	Limit int
	After SessionPurgePosition
}

// SessionPurgePosition is the last session a purge pass examined.
type SessionPurgePosition struct {
	RetiredAt time.Time
	SessionID model.SessionID
}

// SessionPurgeResult reports one purge pass. Examined below the limit means no
// retired session remains after Next.
type SessionPurgeResult struct {
	Examined    int
	Sessions    int64
	Credentials int64
	Next        SessionPurgePosition
}

// SessionCredentialPurge deletes credentials expired or revoked more than
// Grace ago, including superseded credentials of live sessions.
type SessionCredentialPurge struct {
	Grace time.Duration
	Limit int
}

// SessionCreation creates a session and its credentials atomically. Password
// sign-in requires PasswordProof; external sign-in forbids it. Creation and
// password reset or removal share the per-user lock: either creation commits
// first and the reset revokes it, or the stale proof fails with
// ErrPasswordCredentialChanged. The login audit completes in the same commit,
// so no session exists without its success record.
//
// Save issues the session at the database's time, read after every lock the
// issuance waits for, so a wait never dates the session before it was
// decided. The caller measures every
// deadline (the session's idle and absolute expiry, each credential's expiry)
// from the session's LastActivityAt, the instant it issued the session by its
// own clock. When that instant is ahead of the database's, Save pulls every
// deadline in by the difference, so no lifetime outlasts what the caller
// granted from issuance; a caller behind the database, or an issuance that
// waited, loses that moment. The
// saved credentials carry the deadlines as stored.
type SessionCreation struct {
	ExternalLoginStateID model.ExternalLoginStateID
	Session              *model.Session
	Credentials          []*model.SessionCredential
	MaximumActive        int
	PasswordProof        PasswordCredentialProof
	// MFAEnforceable says the deployment enables MFA, so the access policy's
	// role holder rule applies. Save decides the rule itself, under the policy
	// row lock and after locking the user's row, at the session's issuing
	// instant, the database's time read once nothing more can wait: a role
	// granted or ended while the issuance waited counts. A single-factor web
	// session it covers is restricted to MFA enrollment, and any other
	// single-factor client is refused with ErrMFAEnrollmentRequired.
	// Session.MFAEnrollmentRequired is ignored.
	MFAEnforceable bool
	AuditEventID   model.AuditEventID
	AuditAt        time.Time
}

type SessionRotation struct {
	FencedAttempts    []model.SessionFencedAttempt
	Session           *model.Session
	AccessCredential  *model.SessionCredential
	RefreshCredential *model.SessionCredential
	ReplayDetected    bool
	Expired           bool
	InactiveUser      bool
}

// SessionCredentialStore resolves bearer credentials and rotates refresh
// credentials with replay detection. Rotation uses the Store clock after
// locking the Session and credential to check and set the deadlines.
type SessionCredentialStore interface {
	GetSessionByTokenHash(
		context.Context,
		string,
		model.SessionCredentialKind,
	) (*model.SessionCredential, *model.Session, error)
	RotateRefresh(context.Context, *SessionRefreshRotation) (*SessionRotation, error)
	// PurgeRetired also deletes superseded credentials of live sessions once
	// their grace has passed.
	PurgeRetired(context.Context, *SessionCredentialPurge) (int64, error)
}

// SessionRefreshRotation is the input to SessionCredentialStore.RotateRefresh.
type SessionRefreshRotation struct {
	TokenHash  string
	Access     *model.SessionCredential
	Refresh    *model.SessionCredential
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	IdleTTL    time.Duration
	// MFAEnforceable says the deployment enables MFA, so the access policy's
	// role holder rule applies. RotateRefresh decides the rule itself, after
	// locking the user's row and session, at the database's time read then:
	// a role granted or ended before the rotation counts, whatever the
	// caller's clock says. A single-factor web session it covers is
	// restricted to MFA enrollment as it rotates, and any other single-factor
	// session is refused with ErrMFAEnrollmentRequired. A multi-factor
	// session is unchanged, and a restriction already set is kept.
	MFAEnforceable bool
	// RetryGrace, when positive, answers a refresh token presented again
	// within this long of its rotation as a retry of a lost reply rather than
	// as reuse, provided nothing it was rotated into has been used. The retry
	// supersedes the replacement the client never received and issues a new
	// one; presenting a superseded token is reuse. Set it only for a session
	// whose tokens are bound to a key the caller has just proven, so
	// presenting the token again proves the same holder.
	RetryGrace time.Duration
}

// SessionExpiryEnforcement is the input to SessionStore.EnforceExpiry.
type SessionExpiryEnforcement struct {
	ID     model.SessionID
	UserID model.UserID
	At     time.Time
}

// SessionActivityUpdate is the input to SessionStore.UpdateActivity.
type SessionActivityUpdate struct {
	ID             model.SessionID
	LastActivityAt time.Time
	IdleExpiresAt  time.Time
}

// SessionWithdrawal is the input to SessionStore.Withdraw.
type SessionWithdrawal struct {
	ID        model.SessionID
	UserID    model.UserID
	RevokedAt time.Time
	Reason    model.SessionRevocationReason
}

// SessionWithdrawalResult carries the post-commit realtime invalidations.
type SessionWithdrawalResult struct {
	FencedAttempts []model.SessionFencedAttempt
}
