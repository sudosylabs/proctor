//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestMFAEnrollmentRechecksDeadlinesAfterSessionRowLock(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"primary proof", "Session", "access credential"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			f := mfaRecoveryFixture(t, ctx)
			s := f.persistence
			audit, _ := mfaSQLSecurityNoticeFixture(t, ctx, s, f.target, model.MailTemplateIdentityMFAEnabled, storetest.DatabaseNow(t, s))
			input := &store.MFAPendingEnrollment{Principal: mfaSQLPrincipal(f.targetSession, f.targetCredential),
				Credential: &model.MFACredential{UserID: f.target.ID, State: model.MFAStatePending,
					EncryptedSecret: "pending-secret", EncryptionKeyID: "0123456789abcdef0123456789abcdef"},
				Lifetime: time.Minute, RecentAuthenticationTTL: time.Hour, AuditEventID: audit.ID}
			deadline := storetest.DatabaseNow(t, s).Add(time.Minute)
			var err error
			switch name {
			case "primary proof":
				_, err = s.GetMaster().Exec(ctx, `UPDATE sessions SET authenticated_at=? WHERE id=?`, deadline.Add(-time.Hour), f.targetSession.ID.String())
			case "Session":
				_, err = s.GetMaster().Exec(ctx, `UPDATE sessions SET idle_expires_at=? WHERE id=?`, deadline, f.targetSession.ID.String())
			case "access credential":
				_, err = s.GetMaster().Exec(ctx, `UPDATE session_credentials SET expires_at=? WHERE id=?`, deadline, f.targetCredential.ID.String())
			}
			require.NoError(t, err)

			controller, err := s.GetMaster().Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = controller.Rollback() }()
			var id string
			err = controller.Get(ctx, &id, `SELECT id FROM sessions WHERE id=? FOR UPDATE`, f.targetSession.ID.String())
			require.NoError(t, err)
			var blockerPID int
			err = controller.Get(ctx, &blockerPID, `SELECT pg_backend_pid()`)
			require.NoError(t, err)
			finished := make(chan error, 1)
			go func() {
				_, callErr := s.MFA().SavePending(ctx, input)
				finished <- callErr
			}()
			waitForBlockedMailQuery(t, ctx, s, blockerPID, "FROM sessions")
			storetest.AdvanceClock(t, s, 2*time.Minute)

			err = controller.Commit()
			require.NoError(t, err)
			select {
			case err = <-finished:
			case <-ctx.Done():
				require.FailNow(t, fmt.Sprint(ctx.Err()))
			}
			var conflict *store.ErrConflict
			require.ErrorAs(t, err, &conflict, "MFA enrollment did not reject expired %s after waiting for the Session row", name)
			require.Equal(t, "session", conflict.Resource, "MFA enrollment did not reject expired %s after waiting for the Session row", name)
			var count int
			err = s.GetMaster().Get(ctx, &count, `SELECT count(*) FROM mfa_credentials WHERE user_id=?`, f.target.ID.String())
			require.NoError(t, err, "rejected enrollment persisted a factor: count")
			require.Equal(t, 0, count, "rejected enrollment persisted a factor: count")
			storedAudit, err := s.Audit().Get(ctx, audit.ID)
			require.NoError(t, err, "rejected enrollment completed its audit: %#v", storedAudit)
			require.Equal(t, model.AuditStatusAttempt, storedAudit.Status, "rejected enrollment completed its audit: %#v", storedAudit)
		})
	}
}
