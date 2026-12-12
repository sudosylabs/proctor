// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// SQLMailStore implements store.MailStore over mail_deliveries,
// mail_occurrences and mail_payload_keys; queuing a delivery also enqueues its
// job.
type SQLMailStore struct{ *SQLStore }

type mailDeliveryRow struct {
	ID                 string         `db:"id"`
	OccurrenceID       string         `db:"occurrence_id"`
	JobID              string         `db:"job_id"`
	TargetUserID       sql.NullString `db:"target_user_id"`
	TargetInvitationID sql.NullString `db:"target_invitation_id"`
	TemplateKey        string         `db:"template_key"`
	TemplateDigest     string         `db:"template_digest"`
	MaskedRecipient    string         `db:"masked_recipient"`
	State              string         `db:"state"`
	CreatedAt          time.Time      `db:"created_at"`
	UpdatedAt          time.Time      `db:"updated_at"`
	MessageDate        time.Time      `db:"message_date"`
	Deadline           time.Time      `db:"deadline"`
	MessageID          string         `db:"message_id"`
	AttemptCount       int            `db:"attempt_count"`
	AcceptedAt         sql.NullTime   `db:"accepted_at"`
	FailedAt           sql.NullTime   `db:"failed_at"`
	PublicFailureCode  string         `db:"public_failure_code"`
	PayloadKeyID       sql.NullString `db:"payload_key_id"`
	EncryptedPayload   jsonValue      `db:"encrypted_payload"`
	Revision           int64          `db:"revision"`
}

const mailDeliveryColumns = `id, occurrence_id, job_id, target_user_id, target_invitation_id,
		template_key, template_digest, masked_recipient, state, created_at, updated_at,
		message_date, deadline, message_id, attempt_count, accepted_at, failed_at,
		public_failure_code, payload_key_id, encrypted_payload, revision`

func newSQLMailStore(sqlStore *SQLStore) store.MailStore { return &SQLMailStore{SQLStore: sqlStore} }

func (s SQLMailStore) EnqueueTest(ctx context.Context, input *store.MailTestEnqueue) (*model.MailDelivery, error) {
	if err := validateMailTestEnqueue(input); err != nil {
		return nil, err
	}

	payloadKeyID, err := mailPayloadKeyID(input.Delivery.EncryptedPayload)
	if err != nil {
		return nil, store.NewErrInvalidInput("mail_delivery", "encrypted_payload", err)
	}

	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.MailDelivery](true, func(
		_ *model.MailDelivery,
		err error,
	) error {
		return fmt.Errorf("commit test mail enqueue: %w", err)
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.MailDelivery, error) {
		if err := requireMailPayloadPrimary(ctx, tx, payloadKeyID); err != nil {
			return nil, err
		}

		if _, err := tx.Exec(
			ctx,
			`INSERT INTO mail_occurrences (id, kind, template_key, actor_user_id, created_at)
			VALUES (?, ?, ?, ?, ?)`,
			input.Occurrence.ID.String(),
			string(input.Occurrence.Kind),
			string(input.Occurrence.TemplateKey),
			input.Occurrence.ActorUserID.String(),
			input.Occurrence.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("insert mail occurrence: %w", translateError("mail_occurrence", input.Occurrence.ID.String(), err))
		}

		if _, err := insertQueuedJob(ctx, tx, input.Job, false); err != nil {
			return nil, fmt.Errorf("insert mail delivery job: %w", translateError("job", input.Job.ID.String(), err))
		}

		if _, err := tx.Exec(
			ctx,
			`INSERT INTO mail_deliveries (`+mailDeliveryColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, NULL, NULL, '', ?, ?, 1)`,
			input.Delivery.ID.String(),
			input.Delivery.OccurrenceID.String(),
			input.Delivery.JobID.String(),
			nullableID(input.Delivery.TargetUserID.String()),
			nullableID(input.Delivery.TargetInvitationID.String()),
			string(input.Delivery.TemplateKey),
			input.Delivery.TemplateDigest,
			input.Delivery.MaskedRecipient,
			string(input.Delivery.State),
			input.Delivery.CreatedAt,
			input.Delivery.UpdatedAt,
			input.Delivery.MessageDate,
			input.Delivery.Deadline,
			input.Delivery.MessageID,
			payloadKeyID,
			input.Delivery.EncryptedPayload,
		); err != nil {
			return nil, fmt.Errorf("insert mail delivery: %w", translateError("mail_delivery", input.Delivery.ID.String(), err))
		}

		if err := incrementMailPayloadKeyReference(ctx, tx, payloadKeyID); err != nil {
			return nil, err
		}
		if _, err := insertAuditEvent(ctx, tx, input.AuditEvent); err != nil {
			return nil, fmt.Errorf("insert test mail audit: %w", err)
		}

		return input.Delivery.Clone(), nil
	})
}

// Hold the shared settings fence until commit. Retirement takes it exclusively
// before checking references, so it sees every earlier fallback write.
func requireMailPayloadPrimary(ctx context.Context, tx *sqlxTxWrapper, payloadKeyID string) error {
	if payloadKeyID == "" {
		// A validated suppressed delivery has no ciphertext or key reference.
		return nil
	}
	disabled, err := lockMailPayloadPrimary(ctx, tx, payloadKeyID)
	if disabled {
		return store.NewErrConflict("mail_delivery", "stale_primary_key", nil)
	}
	return err
}

// lockMailPayloadPrimary reports a concurrent disable separately so that
// sealing can persist a suppressed receipt without retaining ciphertext.
func lockMailPayloadPrimary(ctx context.Context, tx *sqlxTxWrapper, payloadKeyID string) (disabled bool, err error) {
	var fence struct {
		Required sql.NullString `db:"required_primary_key_id"`
		Settings sql.NullString `db:"settings_primary_key_id"`
		Fallback bool           `db:"fallback"`
	}
	if err = tx.Get(ctx, &fence, `SELECT required_primary_key_id, settings_primary_key_id,
		? = ANY(settings_fallback_key_ids) AS fallback
		FROM mail_key_state WHERE singleton = TRUE FOR SHARE`, payloadKeyID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, invalidPersistedState("mail_rekey", "key_state", errors.New("mail primary-key fence is missing"))
		}
		return false, fmt.Errorf("lock mail primary-key fence: %w", err)
	}
	if fence.Settings.Valid {
		if fence.Settings.String == "" {
			return true, nil
		}
		// During a rotation even a node awaiting reload can write a
		// receipt, provided the persisted ring can still decrypt it.
		if fence.Settings.String == payloadKeyID || fence.Fallback {
			return false, nil
		}
		return false, store.NewErrConflict("mail_delivery", "stale_primary_key", nil)
	}
	if fence.Required.Valid && fence.Required.String != payloadKeyID {
		return false, store.NewErrConflict("mail_delivery", "stale_primary_key", nil)
	}
	return false, nil
}

// insertPreparedMailJob persists either claimable mail work or the exact
// terminal canceled job paired with a disabled, ciphertext-free delivery.
func insertPreparedMailJob(ctx context.Context, executor sqlxExecutor, job *model.Job) error {
	if job.Status == model.JobStatusQueued {
		_, err := insertQueuedJob(ctx, executor, job, false)
		return err
	}
	if job.Status != model.JobStatusCanceled || !job.CompletedAt.Valid {
		return store.NewErrInvalidInput("job", "prepared_mail", nil)
	}
	_, err := executor.Exec(
		ctx,
		`INSERT INTO jobs (`+jobColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?, NULL, NULL, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, ?, ?)`,
		job.ID.String(),
		string(job.Type),
		string(job.Status),
		job.CreatedAt,
		job.UpdatedAt,
		job.AvailableAt,
		job.CompletedAt.Time,
		job.Command,
		job.PublicErrorCode,
		job.DedupeKey,
		string(job.DedupePolicy),
		job.AttemptCount,
		job.MaximumAttempts,
		job.WorkReserved,
		job.Revision,
		jobInitiator(job),
	)
	return err
}

func validateMailTestEnqueue(input *store.MailTestEnqueue) error {
	if input == nil || input.Occurrence == nil || input.Delivery == nil || input.Job == nil || input.AuditEvent == nil {
		return store.NewErrInvalidInput("mail_test", "value", nil)
	}
	if err := input.Occurrence.Validate(); err != nil {
		return store.NewErrInvalidInput("mail_occurrence", "value", err)
	}
	if err := input.Delivery.Validate(); err != nil {
		return store.NewErrInvalidInput("mail_delivery", "value", err)
	}
	if err := input.Job.Validate(); err != nil {
		return store.NewErrInvalidInput("job", "value", err)
	}

	if !input.AuditEvent.ID.IsZero() ||
		input.AuditEvent.Status != model.AuditStatusSuccess ||
		input.AuditEvent.ActorID != input.Occurrence.ActorUserID ||
		input.AuditEvent.Action != string(model.ActionMailManage) ||
		input.AuditEvent.Resource.Type != model.ResourceMailDelivery ||
		input.AuditEvent.Resource.ID != input.Delivery.ID.String() ||
		input.AuditEvent.ScopeType != model.RoleScopeInstitution ||
		!model.InstitutionID(input.AuditEvent.ScopeID).IsValid() {
		return store.NewErrInvalidInput("audit_event", "value", nil)
	}

	command, err := model.DecodeMailDeliveryCommand(input.Job.Command)
	if err != nil ||
		input.Occurrence.Kind != model.MailOccurrenceOperatorTest ||
		input.Delivery.State != model.MailDeliveryQueued ||
		input.Job.Type != model.JobTypeMailDeliver ||
		input.Job.Status != model.JobStatusQueued ||
		input.Job.AttemptCount != 0 ||
		input.Job.Revision != 1 ||
		input.Job.DedupePolicy != model.JobDedupeActive ||
		input.Job.MaximumAttempts != model.MailMaximumAttempts ||
		input.Job.StartedAt.Valid ||
		input.Job.CompletedAt.Valid ||
		input.Job.PublicErrorCode != "" ||
		len(input.Job.Checkpoint) != 0 ||
		len(input.Job.Result) != 0 ||
		input.Job.Progress != nil ||
		input.Job.WorkReserved != 0 ||
		input.Delivery.AttemptCount != 0 ||
		input.Delivery.Revision != 1 ||
		input.Delivery.PublicFailureCode != "" ||
		input.Delivery.AcceptedAt.Valid ||
		input.Delivery.FailedAt.Valid ||
		len(input.Delivery.EncryptedPayload) == 0 ||
		input.Delivery.OccurrenceID != input.Occurrence.ID ||
		input.Delivery.JobID != input.Job.ID ||
		input.Delivery.TargetUserID != input.Occurrence.ActorUserID ||
		input.Delivery.TemplateKey != input.Occurrence.TemplateKey ||
		!input.Occurrence.CreatedAt.Equal(input.Delivery.CreatedAt) ||
		!input.Delivery.UpdatedAt.Equal(input.Delivery.CreatedAt) ||
		!input.Delivery.MessageDate.Equal(input.Delivery.CreatedAt) ||
		!input.Job.CreatedAt.Equal(input.Delivery.CreatedAt) ||
		!input.Job.UpdatedAt.Equal(input.Delivery.CreatedAt) ||
		!input.Job.AvailableAt.Equal(input.Delivery.CreatedAt) ||
		command.DeliveryID != input.Delivery.ID ||
		input.Job.DedupeKey != input.Delivery.ID.String() {
		return store.NewErrInvalidInput("mail_test", "relationship", err)
	}

	return nil
}

func (s SQLMailStore) GetDelivery(ctx context.Context, id model.MailDeliveryID) (*model.MailDelivery, error) {
	row, err := getOne[mailDeliveryRow](ctx, s.GetMaster(), "mail_delivery", id.String(),
		`SELECT `+mailDeliveryColumns+` FROM mail_deliveries WHERE id = ?`, id.String())
	if err != nil {
		return nil, err
	}
	return row.model()
}

func (s SQLMailStore) ListDeliveries(ctx context.Context, options store.MailDeliveryListOptions) ([]*model.MailDelivery, error) {
	if options.Limit < 1 ||
		options.Limit > 201 ||
		!options.Order.IsValid() ||
		(options.BeforeAt.IsZero() != options.BeforeID.IsZero()) ||
		(!options.BeforeID.IsZero() && !options.BeforeID.IsValid()) {
		return nil, store.NewErrInvalidInput("mail_delivery", "list", nil)
	}

	conditions, arguments, err := mailDeliveryListConditions(options)
	if err != nil {
		return nil, err
	}

	key := "created_at"
	if options.Order == store.MailDeliveryOrderUpdated {
		key = "updated_at"
	}
	order := keysetOrder{first: key, second: "id", descending: !options.Ascending}
	if !options.BeforeAt.IsZero() {
		conditions = append(conditions, order.predicate())
		arguments = append(arguments, model.TimeUTC(options.BeforeAt), options.BeforeID.String())
	}

	query := `SELECT ` + mailDeliveryColumns + ` FROM mail_deliveries`
	if len(conditions) > 0 {
		query += ` WHERE ` + strings.Join(conditions, ` AND `)
	}

	query, arguments = order.appendPage(query, arguments, nil, options.Limit)
	rows, err := list[mailDeliveryRow](ctx, s.GetMaster(), "mail_delivery", "", query, arguments...)
	if err != nil {
		return nil, fmt.Errorf("list mail deliveries: %w", err)
	}

	result := make([]*model.MailDelivery, 0, len(rows))
	for index := range rows {
		delivery, err := rows[index].model()
		if err != nil {
			return nil, err
		}

		result = append(result, delivery)
	}

	return result, nil
}

// CountDeliveries counts through the same filter as ListDeliveries, without
// its keyset, order, or limit, reading at most one row past maximum.
func (s SQLMailStore) CountDeliveries(ctx context.Context, options store.MailDeliveryListOptions, maximum int) (int, error) {
	if !store.ValidCountMaximum(maximum) {
		return 0, store.NewErrInvalidInput("mail_delivery", "count", nil)
	}
	conditions, arguments, err := mailDeliveryListConditions(options)
	if err != nil {
		return 0, err
	}
	query := `SELECT 1 FROM mail_deliveries`
	if len(conditions) > 0 {
		query += ` WHERE ` + strings.Join(conditions, ` AND `)
	}
	return countBoundedSQL(ctx, s.GetMaster(), query, arguments, maximum, "mail deliveries")
}

// mailDeliveryListConditions validates and builds every ListDeliveries filter
// but the keyset: states, templates, recipient user, and the creation range. ListDeliveries
// and CountDeliveries share it so a total always counts the listed rows.
func mailDeliveryListConditions(options store.MailDeliveryListOptions) ([]string, []any, error) {
	if len(options.States) > 6 ||
		len(options.TemplateKeys) > 64 ||
		(options.RecipientUserID != "" && !options.RecipientUserID.IsValid()) ||
		(!options.CreatedAfter.IsZero() && !options.CreatedBefore.IsZero() && !options.CreatedAfter.Before(options.CreatedBefore)) {
		return nil, nil, store.NewErrInvalidInput("mail_delivery", "list", nil)
	}

	conditions := make([]string, 0, 5)
	arguments := make([]any, 0, len(options.States)+len(options.TemplateKeys)+8)
	if len(options.States) > 0 {
		placeholders := make([]string, 0, len(options.States))
		seen := make(map[model.MailDeliveryState]struct{}, len(options.States))
		for _, state := range options.States {
			if _, duplicate := seen[state]; duplicate {
				continue
			}

			seen[state] = struct{}{}
			placeholders = append(placeholders, "?")
			arguments = append(arguments, string(state))
		}

		conditions = append(conditions, "state IN ("+strings.Join(placeholders, ", ")+")")
	}

	if len(options.TemplateKeys) > 0 {
		placeholders := make([]string, 0, len(options.TemplateKeys))
		seen := make(map[model.MailTemplateKey]struct{}, len(options.TemplateKeys))
		for _, key := range options.TemplateKeys {
			if _, duplicate := seen[key]; duplicate {
				continue
			}

			seen[key] = struct{}{}
			placeholders = append(placeholders, "?")
			arguments = append(arguments, string(key))
		}

		conditions = append(conditions, "template_key IN ("+strings.Join(placeholders, ", ")+")")
	}

	if options.RecipientUserID != "" {
		conditions = append(conditions, "target_user_id = ?")
		arguments = append(arguments, options.RecipientUserID.String())
	}

	if !options.CreatedAfter.IsZero() {
		conditions = append(conditions, "created_at >= ?")
		arguments = append(arguments, model.TimeUTC(options.CreatedAfter))
	}

	if !options.CreatedBefore.IsZero() {
		conditions = append(conditions, "created_at < ?")
		arguments = append(arguments, model.TimeUTC(options.CreatedBefore))
	}

	return conditions, arguments, nil
}

// StartDelivery moves a queued delivery at the expected revision to sending at the input instant.
func (s SQLMailStore) StartDelivery(ctx context.Context, input *store.MailDeliveryStart) (*model.MailDelivery, error) {
	if !input.ID.IsValid() || input.ExpectedRevision <= 0 || input.At.IsZero() {
		return nil, store.NewErrInvalidInput("mail_delivery", "start", nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.MailDelivery](true, func(
		_ *model.MailDelivery,
		err error,
	) error {
		return fmt.Errorf("commit mail delivery start: %w", err)
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.MailDelivery, error) {
		return startMailDelivery(ctx, tx, input)
	})
}

// mailDeliveryRouteFences is what a delivery's immutable routing fields
// require a transition to lock and recheck before it applies.
type mailDeliveryRouteFences struct {
	purpose              model.UserTokenPurpose
	credential           bool
	tokenExpiresAt       time.Time
	invitationCredential bool
	sittingFence         *sittingMailDeliveryFence
	retentionMail        bool
	retentionRelevant    bool
}

// startMailDelivery locks the delivery's purpose fences and row, suppresses
// it when it is no longer relevant, and otherwise moves it to sending.
func startMailDelivery(ctx context.Context, tx *sqlxTxWrapper, input *store.MailDeliveryStart) (*model.MailDelivery, error) {
	id := input.ID
	route, err := lockMailDeliveryStartRoute(ctx, tx, id)
	if err != nil {
		return nil, err
	}

	var row mailDeliveryRow
	if getErr := tx.Get(ctx, &row, `SELECT `+mailDeliveryColumns+` FROM mail_deliveries WHERE id = ? FOR UPDATE`, id.String()); getErr != nil {
		return nil, translateError("mail_delivery", id.String(), getErr)
	}

	current, err := row.model()
	if err != nil {
		return nil, err
	}
	if current.Revision != input.ExpectedRevision {
		return nil, store.NewErrConflict("mail_delivery", "stale_revision", nil)
	}

	if route.credential {
		route.tokenExpiresAt, err = lockRecoveryTokenMail(ctx, tx, current, route.purpose)
		if err != nil {
			return nil, err
		}
	}

	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}

	if suppressed, done, suppressErr := suppressIrrelevantMailDeliveryStart(ctx, tx, current, route, databaseNow); suppressErr != nil {
		return nil, suppressErr
	} else if done {
		return suppressed, nil
	}

	// Operator and fenced transitions record PostgreSQL time; the worker's
	// clock never moves the delivery's modification time backwards.
	startAt := latestTime(current.UpdatedAt, input.At)
	if route.credential || route.invitationCredential || route.sittingFence != nil || route.retentionMail {
		startAt = databaseNow
		if startAt.Before(current.UpdatedAt) {
			startAt = current.UpdatedAt
		}
	}

	updated, err := current.Start(startAt)
	if err != nil {
		return nil, store.NewErrConflict("mail_delivery", "invalid_transition", err)
	}
	if err = updateMailDelivery(ctx, tx, current, updated); err != nil {
		return nil, err
	}

	return updated, nil
}

// lockMailDeliveryStartRoute reads the delivery's immutable routing fields
// and takes the token purpose, invitation, sitting and retention locks they
// call for.
func lockMailDeliveryStartRoute(ctx context.Context, tx *sqlxTxWrapper, id model.MailDeliveryID) (mailDeliveryRouteFences, error) {
	var start mailDeliveryRouteFences
	// Read immutable routing fields before taking the purpose advisory lock.
	// Issuance takes the same lock before suppressing superseded deliveries;
	// this ordering prevents Start from deadlocking with or escaping reissue.
	var route struct {
		OccurrenceID       string         `db:"occurrence_id"`
		TargetUserID       sql.NullString `db:"target_user_id"`
		TargetInvitationID sql.NullString `db:"target_invitation_id"`
		TemplateKey        string         `db:"template_key"`
	}
	if err := tx.Get(
		ctx,
		&route,
		`SELECT occurrence_id, target_user_id, target_invitation_id, template_key
		FROM mail_deliveries
		WHERE id = ?`,
		id.String(),
	); err != nil {
		return start, translateError("mail_delivery", id.String(), err)
	}

	templateKey := model.MailTemplateKey(route.TemplateKey)
	start.purpose, start.credential = recoveryTokenPurpose(templateKey)
	if start.credential {
		if !route.TargetUserID.Valid {
			return start, invalidPersistedState("mail_delivery", "target_user_id", errors.New("credential delivery has no user target"))
		}
		if err := lockUserTokenPurpose(ctx, tx, route.TargetUserID.String, start.purpose); err != nil {
			return start, err
		}
	}

	start.invitationCredential = isInvitationCredentialTemplate(templateKey)
	if start.invitationCredential {
		if !route.TargetInvitationID.Valid {
			return start, invalidPersistedState(
				"mail_delivery",
				"target_invitation_id",
				errors.New("invitation credential delivery has no Invitation target"),
			)
		}

		if _, err := lockActiveInvitationMail(ctx, tx, route.TargetInvitationID.String); err != nil {
			return start, err
		}
	}

	if isSittingScheduleMailTemplate(templateKey) {
		if !route.TargetUserID.Valid {
			return start, invalidPersistedState("mail_delivery", "target_user_id", errors.New("Sitting delivery has no user target"))
		}

		fence, fenceErr := lockSittingMailDeliveryFence(ctx, tx, id)
		if fenceErr != nil {
			return start, fenceErr
		}

		start.sittingFence = fence
	}

	start.retentionMail = templateKey == model.MailTemplateExamRetentionScheduled
	start.retentionRelevant = true
	if start.retentionMail {
		var err error
		start.retentionRelevant, err = lockRetentionNoticeMail(ctx, tx, id)
		if err != nil {
			return start, err
		}
	}

	return start, nil
}

// suppressIrrelevantMailDeliveryStart suppresses the delivery as obsolete when
// its retention notice, recovery token, invitation or sitting schedule is no
// longer current, returning nil when the delivery may start.
func suppressIrrelevantMailDeliveryStart(
	ctx context.Context,
	tx *sqlxTxWrapper,
	current *model.MailDelivery,
	route mailDeliveryRouteFences,
	databaseNow time.Time,
) (*model.MailDelivery, bool, error) {
	if route.retentionMail && !route.retentionRelevant {
		transitionAt := databaseNow
		if transitionAt.Before(current.UpdatedAt) {
			transitionAt = current.UpdatedAt
		}

		updated, err := current.Suppress(model.MailDeliveryObsoleteCode, transitionAt)
		if err != nil {
			return nil, false, err
		}
		if err = updateMailDelivery(ctx, tx, current, updated); err != nil {
			return nil, false, err
		}

		return updated, true, nil
	}

	if route.credential && !databaseNow.Before(route.tokenExpiresAt) {
		updated, err := suppressObsoleteMailDelivery(ctx, tx, current, databaseNow)
		return updated, true, err
	}

	if route.invitationCredential {
		relevant, relevanceErr := activeInvitationMail(ctx, tx, current, databaseNow)
		if relevanceErr != nil {
			return nil, false, relevanceErr
		}

		if !relevant {
			updated, err := suppressObsoleteMailDelivery(ctx, tx, current, databaseNow)
			return updated, true, err
		}
	}

	if route.sittingFence != nil {
		relevant, relevanceErr := route.sittingFence.relevant(ctx, tx, current.ID)
		if relevanceErr != nil {
			return nil, false, relevanceErr
		}

		if !relevant {
			transitionAt := route.sittingFence.Now
			if transitionAt.Before(current.UpdatedAt) {
				transitionAt = current.UpdatedAt
			}
			if err := clearExactSittingDesiredDelivery(ctx, tx, route.sittingFence, current.ID, transitionAt); err != nil {
				return nil, false, err
			}

			updated, err := suppressObsoleteMailDelivery(ctx, tx, current, route.sittingFence.Now)
			return updated, true, err
		}
	}

	return nil, false, nil
}

// suppressObsoleteMailDelivery suppresses the delivery as obsolete at the
// later of the instant and its last modification.
func suppressObsoleteMailDelivery(
	ctx context.Context,
	tx *sqlxTxWrapper,
	current *model.MailDelivery,
	at time.Time,
) (*model.MailDelivery, error) {
	transitionAt := at
	if transitionAt.Before(current.UpdatedAt) {
		transitionAt = current.UpdatedAt
	}
	updated, err := current.Suppress(model.MailDeliveryObsoleteCode, transitionAt)
	if err != nil {
		return nil, invalidPersistedState("mail_delivery", "suppression", err)
	}
	if err = updateMailDelivery(ctx, tx, current, updated); err != nil {
		return nil, err
	}
	return updated, nil
}

func recoveryTokenPurpose(key model.MailTemplateKey) (model.UserTokenPurpose, bool) {
	switch key {
	case model.MailTemplateIdentityVerifyEmail:
		return model.UserTokenEmailVerification, true
	case model.MailTemplateIdentityEmailChangeVerifyNew:
		return model.UserTokenEmailVerification, true
	case model.MailTemplateIdentityPasswordReset:
		return model.UserTokenPasswordReset, true
	case model.MailTemplateIdentityEmailChangeWarningOld:
		return model.UserTokenEmailChangeUndo, true
	default:
		return "", false
	}
}

// suppressInvitationCredentialMail terminates recoverable credential delivery
// work while the caller still owns the transaction that made the invitation
// irrelevant. The invitation mutation, ciphertext destruction, payload-key
// reference decrement, and job cancellation therefore commit atomically.
func suppressInvitationCredentialMail(
	ctx context.Context,
	tx *sqlxTxWrapper,
	invitationID model.InvitationID,
	publicCode string,
	at time.Time,
) error {
	if tx == nil || !invitationID.IsValid() || at.IsZero() {
		return store.NewErrInvalidInput("mail_delivery", "target_suppression", nil)
	}

	var rows []mailDeliveryRow
	if err := tx.Select(
		ctx,
		&rows,
		`SELECT `+mailDeliveryColumns+` FROM mail_deliveries
		WHERE target_invitation_id = ?
			AND template_key IN (?, ?, ?, ?)
		ORDER BY id
		FOR UPDATE`,
		invitationID.String(),
		string(model.MailTemplateAccessStudentClassInvitation),
		string(model.MailTemplateAccessTeacherAcademicUnitInvitation),
		string(model.MailTemplateAccessAcademicUnitRoleInvitation),
		string(model.MailTemplateAccessInstitutionRoleInvitation),
	); err != nil {
		return fmt.Errorf("lock target credential deliveries: %w", err)
	}

	for index := range rows {
		current, err := rows[index].model()
		if err != nil {
			return err
		}

		switch current.State {
		case model.MailDeliveryAccepted, model.MailDeliverySuppressed, model.MailDeliveryCanceled:
			continue
		case model.MailDeliveryQueued, model.MailDeliverySending, model.MailDeliveryFailed:
		default:
			return invalidPersistedState("mail_delivery", "state", errors.New("target credential delivery has an unknown lifecycle"))
		}

		job, err := getJob(ctx, tx, current.JobID, true)
		if err != nil {
			return err
		}
		if job.Type != model.JobTypeMailDeliverCredential || job.DedupeKey != current.ID.String() {
			return invalidPersistedState("mail_delivery", "job", errors.New("target credential delivery Job relationship is invalid"))
		}

		transitionAt := model.TimeUTC(at)
		if transitionAt.Before(current.UpdatedAt) {
			transitionAt = current.UpdatedAt
		}
		if transitionAt.Before(job.UpdatedAt) {
			transitionAt = job.UpdatedAt
		}

		updated, err := current.Suppress(publicCode, transitionAt)
		if err != nil {
			return store.NewErrConflict("mail_delivery", "invalid_transition", err)
		}
		if err = updateMailDelivery(ctx, tx, current, updated); err != nil {
			return err
		}

		if job.Status == model.JobStatusQueued || job.Status == model.JobStatusRunning {
			updatedJob, cancelErr := job.RequestCancellation(transitionAt)
			if cancelErr != nil {
				return store.NewErrConflict("job", "invalid_transition", cancelErr)
			}
			if err = updateJob(ctx, tx, updatedJob); err != nil {
				return err
			}
		}
	}

	return nil
}

func lockRecoveryTokenMail(
	ctx context.Context,
	executor sqlxExecutor,
	delivery *model.MailDelivery,
	purpose model.UserTokenPurpose,
) (time.Time, error) {
	var expiresAt time.Time
	if err := executor.Get(
		ctx,
		&expiresAt,
		`
		SELECT t.expires_at
		FROM user_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.id = ?
			AND t.user_id = ?
			AND t.purpose = ?
			AND t.archived_at IS NULL
			AND t.consumed_at IS NULL
			AND u.archived_at IS NULL
			AND u.disabled_at IS NULL
			AND ((t.purpose <> ? AND u.email = t.target) OR (t.purpose = ? AND u.email <> t.target))
		FOR SHARE OF t, u`,
		delivery.OccurrenceID.String(),
		delivery.TargetUserID.String(),
		purpose,
		model.UserTokenEmailChangeUndo,
		model.UserTokenEmailChangeUndo,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, nil
		}
		return time.Time{}, fmt.Errorf("check recovery mail relevance: %w", err)
	}

	return expiresAt, nil
}

func lockActiveInvitationMail(ctx context.Context, executor sqlxExecutor, invitationID string) (bool, error) {
	var invitation struct {
		Pending        bool           `db:"pending"`
		Purpose        string         `db:"purpose"`
		AcademicUnitID sql.NullString `db:"academic_unit_id"`
		RoleID         sql.NullString `db:"role_id"`
		RoleActions    pq.StringArray `db:"role_actions"`
	}
	if err := executor.Get(ctx, &invitation, `SELECT state = 'pending' pending, purpose,
			academic_unit_id, role_id, role_actions
		FROM invitations
		WHERE id = ?
		FOR SHARE`, invitationID); err != nil {
		return false, translateError("invitation", invitationID, err)
	}

	expectedPurpose := model.InvitationPurpose(invitation.Purpose)
	if expectedPurpose == model.InvitationPurposeStudentClass {
		return invitation.Pending, nil
	}

	if (expectedPurpose != model.InvitationPurposeTeacherAcademicUnit &&
		expectedPurpose != model.InvitationPurposeAcademicUnitRole &&
		expectedPurpose != model.InvitationPurposeInstitutionRole) ||
		!invitation.RoleID.Valid ||
		(expectedPurpose != model.InvitationPurposeInstitutionRole && !invitation.AcademicUnitID.Valid) {
		return false, invalidPersistedState("invitation", "role_package", errors.New("Role Invitation package is incomplete"))
	}

	// Invitation acceptance takes these locks in the same order. Academic Unit
	// hierarchy changes share the advisory lock, while role updates/archival
	// take an exclusive row lock. Holding the exact package lineage through the
	// delivery transition prevents a credential from starting against a stale
	// unit or permission snapshot.
	packageActive := true
	if expectedPurpose == model.InvitationPurposeInstitutionRole {
		if err := executor.Get(
			ctx,
			&packageActive,
			`SELECT EXISTS(
				SELECT 1
				FROM institutions
				WHERE id = (SELECT scope_id FROM invitations WHERE id = ?)
					AND archived_at IS NULL
				FOR SHARE
			)`,
			invitationID,
		); err != nil {
			return false, fmt.Errorf("lock institution Role Invitation mail lineage: %w", err)
		}
	} else {
		if err := lockAcademicUnitHierarchy(ctx, executor); err != nil {
			return false, err
		}

		if err := executor.Get(ctx, &packageActive, `SELECT EXISTS(
				SELECT 1
				FROM academic_units
				WHERE id = ?
					AND archived_at IS NULL
				FOR SHARE
			)`, invitation.AcademicUnitID.String); err != nil {
			return false, fmt.Errorf("lock Academic Unit Role Invitation mail lineage: %w", err)
		}
	}

	var currentPermissions pq.StringArray
	if err := executor.Get(ctx, &currentPermissions, `SELECT permissions
		FROM roles
		WHERE id = ?
			AND archived_at IS NULL
			AND built_in = FALSE
		FOR SHARE`, invitation.RoleID.String); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("lock teacher Invitation Role mail lineage: %w", err)
	}

	current := append([]string(nil), currentPermissions...)
	slices.Sort(current)
	return invitation.Pending && packageActive && slices.Equal(current, []string(invitation.RoleActions)), nil
}

func activeInvitationMail(ctx context.Context, executor sqlxExecutor, delivery *model.MailDelivery, at time.Time) (bool, error) {
	if delivery == nil || !delivery.TargetInvitationID.IsValid() || !isInvitationCredentialTemplate(delivery.TemplateKey) {
		return false, invalidPersistedState("mail_delivery", "invitation_target", errors.New("invitation credential delivery target is invalid"))
	}

	var active bool
	if delivery.TemplateKey == model.MailTemplateAccessStudentClassInvitation {
		if err := executor.Get(ctx, &active, `SELECT EXISTS(
				SELECT 1
				FROM invitations i
				JOIN classes c ON c.id = i.class_id
					AND c.archived_at IS NULL
				JOIN academic_periods ap ON ap.id = i.academic_period_id
					AND ap.archived_at IS NULL
				WHERE i.id = ?
					AND i.state = 'pending'
					AND i.expires_at > ?
					AND (i.intended_end_at IS NULL OR i.intended_end_at > ?)
					AND ap.end_at > ?
					AND c.academic_period_id = i.academic_period_id
			)`, delivery.TargetInvitationID.String(), model.TimeUTC(at), model.TimeUTC(at), model.TimeUTC(at)); err != nil {
			return false, fmt.Errorf("check student Invitation mail relevance: %w", err)
		}

		return active, nil
	}

	if delivery.TemplateKey == model.MailTemplateAccessInstitutionRoleInvitation {
		if err := executor.Get(ctx, &active, `SELECT EXISTS(
				SELECT 1
				FROM invitations i
				JOIN institutions institution ON institution.id = i.scope_id
					AND institution.archived_at IS NULL
				JOIN roles r ON r.id = i.role_id
					AND r.archived_at IS NULL
					AND r.built_in = FALSE
				WHERE i.id = ?
					AND i.purpose = 'institution_role'
					AND i.state = 'pending'
					AND i.expires_at > ?
					AND (i.intended_end_at IS NULL OR i.intended_end_at > ?)
					AND (SELECT array_agg(value ORDER BY value) FROM unnest(r.permissions) value) = i.role_actions
			)`, delivery.TargetInvitationID.String(), model.TimeUTC(at), model.TimeUTC(at)); err != nil {
			return false, fmt.Errorf("check institution Role Invitation mail relevance: %w", err)
		}

		return active, nil
	}

	purpose := model.InvitationPurposeTeacherAcademicUnit
	if delivery.TemplateKey == model.MailTemplateAccessAcademicUnitRoleInvitation {
		purpose = model.InvitationPurposeAcademicUnitRole
	}

	if err := executor.Get(ctx, &active, `SELECT EXISTS(
			SELECT 1
			FROM invitations i
			JOIN academic_units au ON au.id = i.academic_unit_id
				AND au.archived_at IS NULL
			JOIN roles r ON r.id = i.role_id
				AND r.archived_at IS NULL
				AND r.built_in = FALSE
			WHERE i.id = ?
				AND i.purpose = ?
				AND i.state = 'pending'
				AND i.expires_at > ?
				AND (i.intended_end_at IS NULL OR i.intended_end_at > ?)
				AND (SELECT array_agg(value ORDER BY value) FROM unnest(r.permissions) value) = i.role_actions
		)`, delivery.TargetInvitationID.String(), purpose, model.TimeUTC(at), model.TimeUTC(at)); err != nil {
		return false, fmt.Errorf("check teacher Invitation mail relevance: %w", err)
	}

	return active, nil
}

func isInvitationCredentialTemplate(key model.MailTemplateKey) bool {
	return key == model.MailTemplateAccessStudentClassInvitation ||
		key == model.MailTemplateAccessTeacherAcademicUnitInvitation ||
		key == model.MailTemplateAccessAcademicUnitRoleInvitation ||
		key == model.MailTemplateAccessInstitutionRoleInvitation
}

func (s SQLMailStore) CompleteDelivery(ctx context.Context, input *store.MailDeliveryCompletion) (*model.MailDelivery, error) {
	if input == nil || !input.DeliveryID.IsValid() || input.ExpectedRevision <= 0 || input.At.IsZero() {
		return nil, store.NewErrInvalidInput("mail_delivery", "complete", nil)
	}
	return s.mutateDelivery(ctx, input.DeliveryID, input.ExpectedRevision, func(current *model.MailDelivery) (*model.MailDelivery, error) {
		// The reporting node's clock never records an outcome before a
		// transition stamped at PostgreSQL time or by another node.
		at := latestTime(current.UpdatedAt, input.At)
		switch input.Kind {
		case store.MailDeliveryCompletionAccepted:
			if input.PublicFailureCode != "" {
				return nil, errors.New("accepted mail has a failure code")
			}
			return current.Accept(at)
		case store.MailDeliveryCompletionRetry:
			return current.Retry(input.PublicFailureCode, at)
		case store.MailDeliveryCompletionFailed:
			return current.Fail(input.PublicFailureCode, at)
		case store.MailDeliveryCompletionExpired:
			if input.PublicFailureCode != "" {
				return nil, errors.New("expired mail completion selects its fixed failure code")
			}
			return current.Expire(at)
		case store.MailDeliveryCompletionSuppress:
			return current.Suppress(input.PublicFailureCode, at)
		default:
			return nil, errors.New("unknown mail completion")
		}
	})
}

func (s SQLMailStore) CancelDelivery(ctx context.Context, input *store.MailDeliveryMutation) (*model.MailDelivery, error) {
	return s.mutateOperatorDelivery(ctx, input, "cancel", func(
		delivery *model.MailDelivery,
		job *model.Job,
		at time.Time,
	) (*model.MailDelivery, *model.Job, error) {
		if job.Status != model.JobStatusQueued {
			return nil, nil, errors.New("mail delivery job is not queued")
		}
		updatedDelivery, err := delivery.Cancel(at)
		if err != nil {
			return nil, nil, err
		}
		updatedJob, err := job.RequestCancellation(at)
		return updatedDelivery, updatedJob, err
	})
}

func (s SQLMailStore) RetryDelivery(ctx context.Context, input *store.MailDeliveryMutation) (*model.MailDelivery, error) {
	return s.mutateOperatorDelivery(ctx, input, "retry", func(
		delivery *model.MailDelivery,
		job *model.Job,
		at time.Time,
	) (*model.MailDelivery, *model.Job, error) {
		if job.Status != model.JobStatusFailed {
			return nil, nil, errors.New("mail delivery job is not failed")
		}
		updatedDelivery, err := delivery.OperatorRetry(at)
		if err != nil {
			return nil, nil, err
		}
		updatedJob, err := job.ExplicitRetry(at)
		return updatedDelivery, updatedJob, err
	})
}

func (s SQLMailStore) mutateOperatorDelivery(
	ctx context.Context,
	input *store.MailDeliveryMutation,
	operation string,
	transition func(*model.MailDelivery, *model.Job, time.Time) (*model.MailDelivery, *model.Job, error),
) (*model.MailDelivery, error) {
	if input == nil || !input.ID.IsValid() || input.ExpectedRevision <= 0 || !input.AuditEventID.IsValid() || input.AuditAt.IsZero() {
		return nil, store.NewErrInvalidInput("mail_delivery", operation, nil)
	}
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.MailDelivery](true, func(
		_ *model.MailDelivery,
		err error,
	) error {
		return err
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.MailDelivery, error) {
		return applyOperatorMailDeliveryTransition(ctx, tx, input, operation, transition)
	})
}

// applyOperatorMailDeliveryTransition locks the delivery's purpose fences,
// row, attempted audit and job, applies the operator transition at
// PostgreSQL time, and completes the audit.
func applyOperatorMailDeliveryTransition(
	ctx context.Context,
	tx *sqlxTxWrapper,
	input *store.MailDeliveryMutation,
	operation string,
	transition func(*model.MailDelivery, *model.Job, time.Time) (*model.MailDelivery, *model.Job, error),
) (*model.MailDelivery, error) {
	route, err := lockOperatorMailDeliveryRoute(ctx, tx, input.ID, operation)
	if err != nil {
		return nil, err
	}

	var row mailDeliveryRow
	if getErr := tx.Get(ctx, &row, `SELECT `+mailDeliveryColumns+` FROM mail_deliveries WHERE id = ? FOR UPDATE`, input.ID.String()); getErr != nil {
		return nil, translateError("mail_delivery", input.ID.String(), getErr)
	}

	current, err := row.model()
	if err != nil {
		return nil, err
	}
	if current.Revision != input.ExpectedRevision {
		return nil, store.NewErrConflict("mail_delivery", "stale_revision", nil)
	}
	if operation == "retry" && route.credential {
		route.tokenExpiresAt, err = lockRecoveryTokenMail(ctx, tx, current, route.purpose)
		if err != nil {
			return nil, err
		}
	}

	databaseNow, err := databaseWallTime(ctx, tx)
	if err != nil {
		return nil, err
	}

	if err = requireRelevantOperatorMailDelivery(ctx, tx, current, route, operation, databaseNow); err != nil {
		return nil, err
	}
	if err = validateMailMutationAudit(ctx, tx, input.AuditEventID, current.ID); err != nil {
		return nil, err
	}

	job, err := getJob(ctx, tx, current.JobID, true)
	if err != nil {
		return nil, err
	}
	if !isMailDeliveryJobType(job.Type) || job.DedupeKey != current.ID.String() {
		return nil, store.NewErrConflict("mail_delivery", "job_mismatch", nil)
	}

	// Delivery outcomes carry the reporting node's clock; an operator
	// transition at PostgreSQL time never records an instant before them.
	at := latestTime(latestTime(databaseNow, current.UpdatedAt), job.UpdatedAt)
	updated, updatedJob, err := transition(current, job, at)
	if err != nil {
		return nil, store.NewErrConflict("mail_delivery", "invalid_transition", err)
	}
	if err = updateMailDelivery(ctx, tx, current, updated); err != nil {
		return nil, err
	}
	if err = updateJob(ctx, tx, updatedJob); err != nil {
		return nil, err
	}

	result, err := model.EncodeAuditData(updated.Auditable())
	if err != nil {
		return nil, err
	}
	if _, err = completeAuditEvent(ctx, tx, input.AuditEventID, model.AuditStatusSuccess, "", result, input.AuditAt); err != nil {
		return nil, fmt.Errorf("complete mail %s audit: %w", operation, err)
	}

	return updated, nil
}

// lockOperatorMailDeliveryRoute reads the delivery's immutable routing fields
// and takes the token purpose and invitation locks they call for, plus the
// sitting fence for a retry.
func lockOperatorMailDeliveryRoute(
	ctx context.Context,
	tx *sqlxTxWrapper,
	id model.MailDeliveryID,
	operation string,
) (mailDeliveryRouteFences, error) {
	var fences mailDeliveryRouteFences
	var route struct {
		TargetUserID       sql.NullString `db:"target_user_id"`
		TargetInvitationID sql.NullString `db:"target_invitation_id"`
		TemplateKey        string         `db:"template_key"`
	}
	if err := tx.Get(
		ctx,
		&route,
		`SELECT target_user_id, target_invitation_id, template_key
		FROM mail_deliveries
		WHERE id = ?`,
		id.String(),
	); err != nil {
		return fences, translateError("mail_delivery", id.String(), err)
	}

	templateKey := model.MailTemplateKey(route.TemplateKey)
	fences.purpose, fences.credential = recoveryTokenPurpose(templateKey)
	if fences.credential {
		if !route.TargetUserID.Valid {
			return fences, invalidPersistedState("mail_delivery", "target_user_id", errors.New("credential delivery has no user target"))
		}
		if err := lockUserTokenPurpose(ctx, tx, route.TargetUserID.String, fences.purpose); err != nil {
			return fences, err
		}
	}

	fences.invitationCredential = isInvitationCredentialTemplate(templateKey)
	if fences.invitationCredential {
		if !route.TargetInvitationID.Valid {
			return fences, invalidPersistedState(
				"mail_delivery",
				"target_invitation_id",
				errors.New("invitation credential delivery has no Invitation target"),
			)
		}

		if _, err := lockActiveInvitationMail(ctx, tx, route.TargetInvitationID.String); err != nil {
			return fences, err
		}
	}

	if operation == "retry" && isSittingScheduleMailTemplate(templateKey) {
		fence, fenceErr := lockSittingMailDeliveryFence(ctx, tx, id)
		if fenceErr != nil {
			return fences, fenceErr
		}

		fences.sittingFence = fence
	}

	return fences, nil
}

// requireRelevantOperatorMailDelivery rejects a retry whose recovery token,
// invitation or sitting schedule is no longer current.
func requireRelevantOperatorMailDelivery(
	ctx context.Context,
	tx *sqlxTxWrapper,
	current *model.MailDelivery,
	route mailDeliveryRouteFences,
	operation string,
	databaseNow time.Time,
) error {
	if operation == "retry" && route.credential && !databaseNow.Before(route.tokenExpiresAt) {
		return store.NewErrConflict("mail_delivery", "obsolete", nil)
	}
	if operation == "retry" && route.invitationCredential {
		relevant, relevanceErr := activeInvitationMail(ctx, tx, current, databaseNow)
		if relevanceErr != nil {
			return relevanceErr
		}
		if !relevant {
			return store.NewErrConflict("mail_delivery", "obsolete", nil)
		}
	}
	if route.sittingFence != nil {
		relevant, relevanceErr := route.sittingFence.relevant(ctx, tx, current.ID)
		if relevanceErr != nil {
			return relevanceErr
		}
		if !relevant {
			return store.NewErrConflict("mail_delivery", "obsolete", nil)
		}
	}
	return nil
}

func isMailDeliveryJobType(jobType model.JobType) bool {
	return jobType == model.JobTypeMailDeliver || jobType == model.JobTypeMailDeliverCredential
}

func validateMailMutationAudit(ctx context.Context, tx *sqlxTxWrapper, auditID model.AuditEventID, deliveryID model.MailDeliveryID) error {
	var audit struct {
		Action       string             `db:"action"`
		ResourceType model.ResourceType `db:"resource_type"`
		ResourceID   string             `db:"resource_id"`
		Status       model.AuditStatus  `db:"status"`
	}
	if err := tx.Get(
		ctx,
		&audit,
		`SELECT action, resource_type, resource_id, status
		FROM audit_events
		WHERE id = ?
		FOR UPDATE`,
		auditID,
	); err != nil {
		return translateError("audit_event", auditID.String(), err)
	}
	if audit.Action != string(model.ActionMailManage) ||
		audit.ResourceType != model.ResourceMailDelivery ||
		audit.ResourceID != deliveryID.String() ||
		audit.Status != model.AuditStatusAttempt {
		return store.NewErrConflict("mail_delivery", "audit_mismatch", nil)
	}
	return nil
}

func (s SQLMailStore) mutateDelivery(
	ctx context.Context,
	id model.MailDeliveryID,
	expectedRevision int64,
	transition func(*model.MailDelivery) (*model.MailDelivery, error),
) (*model.MailDelivery, error) {
	return executeSQLTransaction(ctx, s.GetMaster().Begin, rawSQLTransactionPolicy[*model.MailDelivery](true, func(
		_ *model.MailDelivery,
		err error,
	) error {
		return fmt.Errorf("commit mail delivery transition: %w", err)
	}), func(ctx context.Context, tx *sqlxTxWrapper) (*model.MailDelivery, error) {
		var route struct {
			TemplateKey string `db:"template_key"`
		}
		if err := tx.Get(ctx, &route, `SELECT template_key
			FROM mail_deliveries
			WHERE id = ?`, id.String()); err != nil {
			return nil, translateError("mail_delivery", id.String(), err)
		}

		var sittingFence *sittingMailDeliveryFence
		if isSittingScheduleMailTemplate(model.MailTemplateKey(route.TemplateKey)) {
			fence, err := lockSittingMailDeliveryFence(ctx, tx, id)
			if err != nil {
				return nil, err
			}

			sittingFence = fence
		}

		var row mailDeliveryRow
		if err := tx.Get(ctx, &row, `SELECT `+mailDeliveryColumns+` FROM mail_deliveries WHERE id = ? FOR UPDATE`, id.String()); err != nil {
			return nil, translateError("mail_delivery", id.String(), err)
		}

		current, err := row.model()
		if err != nil {
			return nil, err
		}
		if current.Revision != expectedRevision {
			return nil, store.NewErrConflict("mail_delivery", "stale_revision", nil)
		}

		updated, err := transition(current)
		if err != nil {
			return nil, store.NewErrConflict("mail_delivery", "invalid_transition", err)
		}
		if err = updateMailDelivery(ctx, tx, current, updated); err != nil {
			return nil, err
		}
		if err = insertMailFailedEvent(ctx, tx, current, updated); err != nil {
			return nil, err
		}

		if sittingFence != nil && updated.State == model.MailDeliveryAccepted {
			if err = markSittingMailCommunicated(ctx, tx, sittingFence, updated.UpdatedAt); err != nil {
				return nil, fmt.Errorf("record communicated Sitting mail: %w", err)
			}
		}

		return updated, nil
	})
}

func updateMailDelivery(ctx context.Context, tx *sqlxTxWrapper, current, updated *model.MailDelivery) error {
	if current == nil || updated == nil || current.ID != updated.ID {
		return invalidPersistedState("mail_delivery", "transition", errors.New("mail delivery transition snapshots are invalid"))
	}

	currentPayloadKeyID, err := mailPayloadKeyID(current.EncryptedPayload)
	if err != nil {
		return invalidPersistedState("mail_delivery", "encrypted_payload", err)
	}

	payloadKeyID, err := mailPayloadKeyID(updated.EncryptedPayload)
	if err != nil {
		return invalidPersistedState("mail_delivery", "encrypted_payload", err)
	}

	result, err := tx.Exec(
		ctx,
		`UPDATE mail_deliveries
		SET state = ?, updated_at = ?, attempt_count = ?, accepted_at = ?, failed_at = ?,
			public_failure_code = ?, payload_key_id = ?, encrypted_payload = ?, revision = ?
		WHERE id = ?
			AND revision = ?`,
		string(updated.State),
		updated.UpdatedAt,
		updated.AttemptCount,
		optionalTimeValue(updated.AcceptedAt),
		optionalTimeValue(updated.FailedAt),
		updated.PublicFailureCode,
		nullableMailPayloadKeyID(payloadKeyID),
		mailNullableJSON(updated.EncryptedPayload),
		updated.Revision,
		updated.ID.String(),
		updated.Revision-1,
	)
	if err != nil {
		return fmt.Errorf("update mail delivery: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return store.NewErrConflict("mail_delivery", "stale_revision", nil)
	}

	if updated.TemplateKey == model.MailTemplateExamRetentionScheduled {
		if _, err = tx.Exec(
			ctx,
			`UPDATE retention_notices
			SET delivery_state = ?, delivery_error_code = ?
			WHERE mail_delivery_id = ?`,
			string(updated.State),
			updated.PublicFailureCode,
			updated.ID.String(),
		); err != nil {
			return err
		}
	}

	if currentPayloadKeyID != payloadKeyID {
		if currentPayloadKeyID == "" || payloadKeyID != "" {
			return invalidPersistedState("mail_delivery", "payload_key_id", errors.New("mail delivery transition changed an active payload key"))
		}
		if err := decrementMailPayloadKeyReference(ctx, tx, currentPayloadKeyID); err != nil {
			return err
		}
	}

	return nil
}

func incrementMailPayloadKeyReference(ctx context.Context, tx *sqlxTxWrapper, keyID string) error {
	if keyID == "" {
		return invalidPersistedState("mail_delivery", "payload_key_id", errors.New("active payload key id is missing"))
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `INSERT INTO mail_payload_keys(key_id, active_references, created_at)
		VALUES(?, 1, ?)
		ON CONFLICT(key_id) DO UPDATE
		SET active_references = mail_payload_keys.active_references+1`, keyID, at); err != nil {
		return fmt.Errorf("increment mail payload key reference: %w", err)
	}
	return nil
}

func decrementMailPayloadKeyReference(ctx context.Context, tx *sqlxTxWrapper, keyID string) error {
	var remaining int64
	if err := tx.Get(ctx, &remaining, `UPDATE mail_payload_keys
		SET active_references = active_references-1
		WHERE key_id = ?
			AND active_references > 0
		RETURNING active_references`, keyID); err != nil {
		return invalidPersistedState("mail_delivery", "payload_key_id", fmt.Errorf("decrement mail payload key reference: %w", err))
	}
	if remaining == 0 {
		result, err := tx.Exec(ctx, `DELETE FROM mail_payload_keys WHERE key_id = ? AND active_references = 0`, keyID)
		if err != nil {
			return fmt.Errorf("delete unused mail payload key reference: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil || affected != 1 {
			return invalidPersistedState("mail_delivery", "payload_key_id", errors.New("unused payload key reference was not deleted"))
		}
	}
	return nil
}

func (row mailDeliveryRow) model() (*model.MailDelivery, error) {
	delivery := &model.MailDelivery{
		ID:                 model.MailDeliveryID(row.ID),
		OccurrenceID:       model.MailOccurrenceID(row.OccurrenceID),
		JobID:              model.JobID(row.JobID),
		TargetUserID:       model.UserID(row.TargetUserID.String),
		TargetInvitationID: model.InvitationID(row.TargetInvitationID.String),
		TemplateKey:        model.MailTemplateKey(row.TemplateKey),
		TemplateDigest:     row.TemplateDigest,
		MaskedRecipient:    row.MaskedRecipient,
		State:              model.MailDeliveryState(row.State),
		CreatedAt:          model.TimeUTC(row.CreatedAt),
		UpdatedAt:          model.TimeUTC(row.UpdatedAt),
		MessageDate:        model.TimeUTC(row.MessageDate),
		Deadline:           model.TimeUTC(row.Deadline),
		MessageID:          row.MessageID,
		AttemptCount:       row.AttemptCount,
		AcceptedAt:         optionalTime(row.AcceptedAt),
		FailedAt:           optionalTime(row.FailedAt),
		PublicFailureCode:  row.PublicFailureCode,
		EncryptedPayload:   append(json.RawMessage(nil), row.EncryptedPayload...),
		Revision:           row.Revision,
	}
	if err := delivery.Validate(); err != nil {
		return nil, invalidPersistedState("mail_delivery", "value", err)
	}

	payloadKeyID, err := mailPayloadKeyID(delivery.EncryptedPayload)
	if err != nil || row.PayloadKeyID.Valid != (payloadKeyID != "") || (row.PayloadKeyID.Valid && row.PayloadKeyID.String != payloadKeyID) {
		return nil, invalidPersistedState("mail_delivery", "payload_key_id", errors.New("payload key reference does not match encrypted payload"))
	}

	return delivery, nil
}

func mailPayloadKeyID(payload json.RawMessage) (string, error) {
	if len(payload) == 0 {
		return "", nil
	}
	var reference struct {
		KeyID string `json:"key_id"`
	}
	if err := json.Unmarshal(payload, &reference); err != nil {
		return "", errors.New("encrypted payload envelope is invalid")
	}
	decoded, err := hex.DecodeString(reference.KeyID)
	if err != nil || len(decoded) != 16 || len(reference.KeyID) != 32 || strings.ToLower(reference.KeyID) != reference.KeyID {
		return "", errors.New("encrypted payload key id is invalid")
	}
	return reference.KeyID, nil
}

func nullableMailPayloadKeyID(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func optionalTimeValue(value model.OptionalTime) any {
	if !value.Valid {
		return nil
	}
	return value.Time
}
func mailNullableJSON(value json.RawMessage) any {
	if len(value) == 0 {
		return nil
	}
	return value
}

// insertMailFailedEvent records a delivery that failed for good. Accepted
// deliveries record nothing, so ordinary mail adds nothing to the outbox.
func insertMailFailedEvent(ctx context.Context, tx *sqlxTxWrapper, current, updated *model.MailDelivery) error {
	if current.State == updated.State || updated.State != model.MailDeliveryFailed {
		return nil
	}
	return insertDomainEventAt(ctx, tx, model.DomainEventTopicMailDeliveryFailed, updated.UpdatedAt,
		model.MailDeliveryOutcome{DeliveryID: updated.ID})
}
