// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// The Seed methods write test fixtures directly, without the audit, mail or
// idempotency a production write carries. They live on the SQL store, not on
// the Store contract, so application code and the store layers can't reach
// them. Tests that need them hold the SQL store, or receive a storetest.Seeder.

// SeedInstitution saves an institution.
func (ss *SQLStore) SeedInstitution(ctx context.Context, institution *model.Institution) (*model.Institution, error) {
	return ss.stores.institution.(interface {
		Save(context.Context, *model.Institution) (*model.Institution, error)
	}).Save(ctx, institution)
}

// SeedAffiliation saves an affiliation.
func (ss *SQLStore) SeedAffiliation(ctx context.Context, affiliation *model.Affiliation) (*model.Affiliation, error) {
	return ss.stores.affiliation.(interface {
		Save(context.Context, *model.Affiliation) (*model.Affiliation, error)
	}).Save(ctx, affiliation)
}

// SeedAcademicUnitMember saves an academic unit membership.
func (ss *SQLStore) SeedAcademicUnitMember(ctx context.Context, member *model.AcademicUnitMember) (*model.AcademicUnitMember, error) {
	return ss.stores.academicUnitMember.(interface {
		Save(context.Context, *model.AcademicUnitMember) (*model.AcademicUnitMember, error)
	}).Save(ctx, member)
}

// SeedClassEnrollment enrolls a class member.
func (ss *SQLStore) SeedClassEnrollment(ctx context.Context, member *model.ClassMember) (*store.ClassEnrollmentResult, error) {
	return ss.stores.classMember.(interface {
		SeedEnroll(context.Context, *model.ClassMember) (*store.ClassEnrollmentResult, error)
	}).SeedEnroll(ctx, member)
}

// SeedClassEnrollmentEnd ends a class membership.
func (ss *SQLStore) SeedClassEnrollmentEnd(ctx context.Context, end *store.ClassMemberSeedEnd) (*model.ClassMember, error) {
	return ss.stores.classMember.(interface {
		SeedEnd(context.Context, *store.ClassMemberSeedEnd) (*model.ClassMember, error)
	}).SeedEnd(ctx, end)
}

// SeedPendingMFA saves a pending second-factor credential.
func (ss *SQLStore) SeedPendingMFA(ctx context.Context, credential *model.MFACredential) (*model.MFACredential, error) {
	return ss.stores.mfa.(interface {
		SeedPending(context.Context, *model.MFACredential) (*model.MFACredential, error)
	}).SeedPending(ctx, credential)
}

// SeedProgrammeUpdate rewrites a programme in place.
func (ss *SQLStore) SeedProgrammeUpdate(ctx context.Context, programme *model.Programme) (*model.Programme, error) {
	return ss.stores.programme.(interface {
		SeedUpdate(context.Context, *model.Programme) (*model.Programme, error)
	}).SeedUpdate(ctx, programme)
}

// SeedProgrammeLevelUpdate rewrites a programme level in place.
func (ss *SQLStore) SeedProgrammeLevelUpdate(ctx context.Context, level *model.ProgrammeLevel) (*model.ProgrammeLevel, error) {
	return ss.stores.programmeLevel.(interface {
		SeedUpdate(context.Context, *model.ProgrammeLevel) (*model.ProgrammeLevel, error)
	}).SeedUpdate(ctx, level)
}

// SeedRoleUpdate rewrites a custom role in place.
func (ss *SQLStore) SeedRoleUpdate(ctx context.Context, role *model.Role) (*model.Role, error) {
	return ss.stores.role.(interface {
		SeedUpdate(context.Context, *model.Role) (*model.Role, error)
	}).SeedUpdate(ctx, role)
}

// SeedBuiltInRole inserts a built-in role, which production creates only
// through the installation bootstrap.
func (ss *SQLStore) SeedBuiltInRole(ctx context.Context, role *model.Role) (*model.Role, error) {
	return ss.stores.role.(interface {
		SeedBuiltIn(context.Context, *model.Role) (*model.Role, error)
	}).SeedBuiltIn(ctx, role)
}

// SeedPasswordCredential saves a password credential.
func (ss *SQLStore) SeedPasswordCredential(ctx context.Context, credential *model.PasswordCredential) (*model.PasswordCredential, error) {
	return ss.stores.passwordCredential.(interface {
		Save(context.Context, *model.PasswordCredential) (*model.PasswordCredential, error)
	}).Save(ctx, credential)
}

// SeedExternalIdentity saves an external identity link.
func (ss *SQLStore) SeedExternalIdentity(ctx context.Context, identity *model.ExternalIdentity) (*model.ExternalIdentity, error) {
	return ss.stores.externalIdentity.(interface {
		Save(context.Context, *model.ExternalIdentity) (*model.ExternalIdentity, error)
	}).Save(ctx, identity)
}

// SeedLastLogin advances a user's last login and activity times, which
// production stamps when it issues a session.
func (ss *SQLStore) SeedLastLogin(ctx context.Context, update *store.UserLastLoginUpdate) error {
	return ss.stores.user.(interface {
		UpdateLastLogin(context.Context, *store.UserLastLoginUpdate) error
	}).UpdateLastLogin(ctx, update)
}

// SeedExpiredSession moves a fixture's validity interval into the past.
func (ss *SQLStore) SeedExpiredSession(ctx context.Context, id model.SessionID) error {
	_, err := ss.GetMaster().Exec(ctx, `UPDATE sessions SET
		created_at=created_at-interval '90 days', updated_at=updated_at-interval '90 days',
		authenticated_at=authenticated_at-interval '90 days', last_activity_at=last_activity_at-interval '90 days',
		idle_expires_at=idle_expires_at-interval '90 days',expires_at=expires_at-interval '90 days' WHERE id=?`, id.String())
	return err
}

// SeedExamSittingState moves one sitting straight to state, with the
// lifecycle timestamps and reason that state requires, so a test can hold a
// sitting in any state without running its jobs. The schedule is unchanged.
func (ss *SQLStore) SeedExamSittingState(ctx context.Context, id model.ExamSittingID, state model.ExamSittingState) error {
	if !state.IsValid() {
		return errors.New("unknown Sitting state")
	}
	result, err := ss.GetMaster().Exec(ctx, `UPDATE exam_sittings SET state = $1::text,
		opened_at = CASE WHEN $1::text IN ('open', 'paused', 'closing', 'closed') THEN updated_at END,
		paused_at = CASE WHEN $1::text = 'paused' THEN updated_at END,
		closing_at = CASE WHEN $1::text IN ('closing', 'closed') THEN updated_at END,
		closed_at = CASE WHEN $1::text = 'closed' THEN updated_at END,
		canceled_at = CASE WHEN $1::text = 'canceled' THEN updated_at END,
		reason_code = CASE WHEN $1::text IN ('closing', 'closed') THEN 'manager_closed'
			WHEN $1::text = 'canceled' THEN 'manager_canceled' END
		WHERE id = $2`, string(state), id.String())
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return errors.Join(errors.New("no such Sitting"), err)
	}
	return nil
}

// SeedLateEvidenceDeadline shortens one test attempt's late execution
// evidence window, so a test need not move the clock past it.
func (ss *SQLStore) SeedLateEvidenceDeadline(ctx context.Context, attemptID model.ExamAttemptID, deadline time.Time) error {
	if ss.settings.ClockOffset == nil {
		return errors.New("late evidence fixture requires a test clock")
	}
	_, err := ss.GetMaster().Exec(ctx, `UPDATE exam_attempt_evidence_inventories SET late_until = ?
		WHERE exam_attempt_id = ? AND late_until > ?`, model.TimeUTC(deadline), attemptID.String(), model.TimeUTC(deadline))
	return err
}

// SeedDeliveryUploadDeadline shortens one test attempt's closed upload
// windows. Expiry itself still runs through the normal audited Store.
func (ss *SQLStore) SeedDeliveryUploadDeadline(ctx context.Context, attemptID model.ExamAttemptID, deadline time.Time) error {
	if ss.settings.ClockOffset == nil {
		return errors.New("delivery fixture requires a test clock")
	}
	targets := []struct{ read, write string }{
		{
			`SELECT participation_id AS id, closure_canonical AS closure FROM exam_attempt_security_owners
				WHERE exam_attempt_id = ? AND NOT upload_expired AND closure_canonical IS NOT NULL`,
			`UPDATE exam_attempt_security_owners SET closure_canonical = ?, upload_expires_at = ? WHERE participation_id = ?`,
		},
		{
			`SELECT id, closure_canonical AS closure FROM browser_activity_sources
				WHERE exam_attempt_id = ? AND NOT upload_expired AND closure_canonical IS NOT NULL`,
			`UPDATE browser_activity_sources SET closure_canonical = ?, upload_expires_at = ? WHERE id = ?`,
		},
	}
	_, err := runSQLTransaction(ctx, ss.GetMaster().Begin, "seed delivery upload deadline", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		for _, target := range targets {
			var rows []struct {
				ID      string
				Closure []byte
			}
			if err := tx.Select(ctx, &rows, target.read, attemptID.String()); err != nil {
				return struct{}{}, err
			}
			for _, row := range rows {
				var closure model.DeliveryClosure
				if err := json.Unmarshal(row.Closure, &closure); err != nil {
					return struct{}{}, err
				}
				closure.UploadExpiresAt = &deadline
				raw, err := canonicalPreflightValue(closure)
				if err != nil {
					return struct{}{}, err
				}
				if _, err = tx.Exec(ctx, target.write, raw, deadline, row.ID); err != nil {
					return struct{}{}, err
				}
			}
		}
		return struct{}{}, nil
	})
	return err
}
