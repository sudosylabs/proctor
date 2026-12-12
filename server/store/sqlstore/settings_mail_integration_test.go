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
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/jobs"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestMailSettingsSerializeWithPreparedDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		saveFirst bool
		disable   bool
	}{
		{"enqueue before retirement", false, false},
		{"rotate before enqueue", true, false},
		{"enqueue before disable and clear", false, true},
		{"disable and clear before enqueue", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raceMailSettingsAndDelivery(t, tc.saveFirst, tc.disable)
		})
	}
}

func raceMailSettingsAndDelivery(t *testing.T, saveFirst, disable bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db := openTestStore(t)
	resetTestStore(t, db)
	institution, err := db.SeedInstitution(ctx, &model.Institution{Name: "mail-race", DisplayName: "Mail Race"})
	require.NoError(t, err)
	user := saveIntegrationUser(t, ctx, db, &model.User{Username: "mail-race", Email: "mail-race@example.edu"})
	seed := newSettingsSeed(t)
	_, err = db.Settings().Seed(ctx, seed)
	require.NoError(t, err)
	copies, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(copies, seed.WrappingKey)
	require.NoError(t, err)
	initial, err := runtime.Load(ctx, db.Settings(), ring)
	require.NoError(t, err)
	cfg := initial.Config.Clone()
	cfg.Mail.Enabled = true
	saveInput := func() *store.SettingsSave {
		value, sealErr := ring.SealCategory("Mail", cfg)
		require.NoError(t, sealErr)
		revisions := readSettingsRevisions(t, db.Settings())
		return &store.SettingsSave{Category: "Mail", Ring: ring, Value: value, ExpectedRevision: revisions["Mail"], ExpectedRevisions: revisions,
			Author: store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: seed.OSUser}, ChangedPaths: []string{"Mail.Enabled", "Mail.SecretSealing.EncryptionKey"}}
	}
	_, err = db.Settings().Save(ctx, saveInput())
	require.NoError(t, err)
	old, err := secretseal.NewMailSealer(cfg.Mail)
	require.NoError(t, err)
	at := model.NowUTC()
	prepared := storetest.MailTestEnqueueFixtureForSQLTest(t, user, institution, at)
	seal := func(keys *secretseal.Sealer) {
		envelope, sealErr := keys.Seal(secretseal.Binding{Purpose: "mail-delivery", Owner: prepared.Delivery.ID.String()}, []byte("synthetic delivery"))
		require.NoError(t, sealErr)
		payload, encodeErr := json.Marshal(envelope)
		require.NoError(t, encodeErr)
		prepared.Delivery.EncryptedPayload = payload
	}
	seal(old)
	if disable {
		cfg.Mail.Enabled = false
		cfg.Mail.SecretSealing = config.SecretSealing{}
	} else {
		cfg.Mail.SecretSealing.EncryptionKey, err = settings.GenerateSettingsSecret()
		require.NoError(t, err)
	}
	input := saveInput()

	// Force both lock orders. The settings write and encrypted enqueue
	// cannot both commit if the new ring lacks the key used by the delivery.
	gate, err := db.GetMaster().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = gate.Rollback() }()
	var blockerPID int
	require.NoError(t, gate.Get(ctx, &blockerPID, "SELECT pg_backend_pid() FROM mail_key_state WHERE singleton FOR UPDATE"))
	saved, queued := make(chan error, 1), make(chan error, 1)
	save := func() {
		_, saveErr := db.Settings().Save(ctx, input)
		saved <- saveErr
	}
	enqueue := func() {
		_, enqueueErr := db.Mail().EnqueueTest(ctx, prepared)
		queued <- enqueueErr
	}
	first, second := enqueue, save
	if saveFirst {
		first, second = save, enqueue
	}
	go first()
	firstPID := waitForBlockedQuery(t, ctx, db, blockerPID, "FROM mail_key_state")
	go second()
	waitForBlockedQuery(t, ctx, db, firstPID, "FROM mail_key_state")
	require.NoError(t, gate.Commit())
	saveErr, enqueueErr := <-saved, <-queued
	if !saveFirst {
		require.NoError(t, enqueueErr)
		require.True(t, store.IsSettingsMailKeyConflict(saveErr), "%v", saveErr)
		// Disabling does not require destroying an active read key.
		cfg.Mail.Enabled = false
		cfg.Mail.SecretSealing = initial.Config.Mail.SecretSealing
		_, err = db.Settings().Save(ctx, saveInput())
		require.NoError(t, err)
		return
	}
	require.NoError(t, saveErr)
	var conflict *store.ErrConflict
	require.ErrorAs(t, enqueueErr, &conflict)
	require.Equal(t, "stale_primary_key", conflict.Constraint)
	if !disable {
		keys, openErr := secretseal.NewMailSealer(cfg.Mail)
		require.NoError(t, openErr)
		seal(keys)
		_, err = db.Mail().EnqueueTest(ctx, prepared)
		require.NoError(t, err, "a refreshed enqueue can retry")
		return
	}
	// The three terminal paths may already hold a receipt when mail is
	// disabled. Commit a canceled job and no ciphertext in that case.
	for _, key := range []model.MailTemplateKey{model.MailTemplateExamSubmissionReceived, model.MailTemplateExamSubmissionManagerEnded, model.MailTemplateExamSubmissionAutomaticallySealed} {
		candidate := storetest.MailTestEnqueueFixtureForSQLTest(t, user, institution, at)
		candidate.Delivery.EncryptedPayload = prepared.Delivery.EncryptedPayload
		candidate.Occurrence.Kind = model.MailOccurrenceSubmissionReceipt
		candidate.Occurrence.TemplateKey = key
		candidate.Delivery.TemplateKey = key
		candidate.Delivery.Deadline = at.Add(examSubmissionReceiptMailLifetime)
		notice := &store.PreparedMail{Occurrence: candidate.Occurrence, Delivery: candidate.Delivery, Job: candidate.Job}
		_, err = runSQLTransaction(ctx, db.GetMaster().Begin, "submit during mail disable", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
			receipt, prepareErr := prepareExamSubmissionReceipt(ctx, tx, notice, user, user, model.SubmissionID(notice.Occurrence.ID), at, key)
			if prepareErr != nil {
				return struct{}{}, prepareErr
			}
			return struct{}{}, receipt.insert(ctx, tx)
		})
		require.NoError(t, err)
		require.Equal(t, model.MailDeliveryQueued, notice.Delivery.State, "the original input remains reusable on rollback")
		delivered, loadErr := db.Mail().GetDelivery(ctx, notice.Delivery.ID)
		require.NoError(t, loadErr)
		require.Equal(t, model.MailDeliverySuppressed, delivered.State)
		require.Equal(t, model.MailDeliveryDisabledCode, delivered.PublicFailureCode)
		require.Empty(t, delivered.EncryptedPayload)
		var status string
		require.NoError(t, db.GetMaster().Get(ctx, &status, "SELECT status FROM jobs WHERE id=?", notice.Job.ID.String()))
		require.Equal(t, string(model.JobStatusCanceled), status)
	}
}

type mailRotation struct {
	db           *SQLStore
	seed         *store.SettingsSeed
	user         *model.User
	institution  *model.Institution
	cfg          *config.Config
	old, primary *secretseal.Sealer
	save         func() error
	promote      func() *secretseal.Sealer
}

func promoteMailKey(t *testing.T) mailRotation {
	t.Helper()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	institution, err := db.SeedInstitution(ctx, &model.Institution{Name: "mail-proof", DisplayName: "Mail Proof"})
	require.NoError(t, err)
	return promoteMailKeyFor(t, db, institution)
}

func promoteMailKeyFor(t *testing.T, db *SQLStore, institution *model.Institution) mailRotation {
	t.Helper()
	ctx := t.Context()
	user := saveIntegrationUser(t, ctx, db, &model.User{Username: "mail-proof", Email: "mail-proof@example.edu"})
	seed := newSettingsSeed(t)
	_, err := db.Settings().Seed(ctx, seed)
	require.NoError(t, err)
	copies, err := db.Settings().ListKeys(ctx)
	require.NoError(t, err)
	ring, err := store.OpenSettingsKeyRing(copies, seed.WrappingKey)
	require.NoError(t, err)
	initial, err := runtime.Load(ctx, db.Settings(), ring)
	require.NoError(t, err)
	old, err := secretseal.NewMailSealer(initial.Config.Mail)
	require.NoError(t, err)
	cfg := initial.Config.Clone()
	cfg.Mail.Enabled = true
	promote := func() *secretseal.Sealer {
		cfg.Mail.SecretSealing.DecryptionKeys = []string{cfg.Mail.SecretSealing.EncryptionKey}
		next, keyErr := settings.GenerateSettingsSecret()
		require.NoError(t, keyErr)
		cfg.Mail.SecretSealing.EncryptionKey = next
		keys, openErr := secretseal.NewMailSealer(cfg.Mail)
		require.NoError(t, openErr)
		return keys
	}
	save := func() error {
		value, sealErr := ring.SealCategory("Mail", cfg)
		require.NoError(t, sealErr)
		revisions := readSettingsRevisions(t, db.Settings())
		_, saveErr := db.Settings().Save(ctx, &store.SettingsSave{
			Category: "Mail", Ring: ring, Value: value, ExpectedRevision: revisions["Mail"], ExpectedRevisions: revisions,
			Author: store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: seed.OSUser}, ChangedPaths: []string{"Mail.SecretSealing.EncryptionKey"},
		})
		return saveErr
	}
	require.NoError(t, save(), "enable mail with the original primary")
	primary := promote()
	require.NoError(t, save())
	return mailRotation{db: db, seed: seed, user: user, institution: institution, cfg: &cfg,
		old: old, primary: primary, save: save, promote: promote}
}

func (r mailRotation) startRekey(t *testing.T) {
	t.Helper()
	start := clusteredMailRekeyStart(t, t.Context(), r.db, r.user, r.institution, r.primary.PrimaryKeyID(), r.old.PrimaryKeyID(), model.NowUTC())
	_, err := r.db.Mail().StartRekey(t.Context(), start)
	require.NoError(t, err)
}

func (r mailRotation) completeRekey(t *testing.T) {
	t.Helper()
	ctx, db := t.Context(), r.db
	token := clusteredMailRekeyClaimToken(t)
	claim, err := db.Job().ClaimNext(ctx, &store.JobClaimRequest{Types: []model.JobType{model.JobTypeMailRekey}, NodeID: "mail-proof", ClaimToken: token, LeaseDuration: time.Minute})
	require.NoError(t, err)
	execution := job.NewExecution(claim.Job, claim.Attempt, func(ctx context.Context, value job.CheckpointValue) error {
		_, checkpointErr := db.Job().Checkpoint(ctx, &store.JobCheckpoint{
			AttemptID: claim.Attempt.ID, ClaimToken: token, Progress: value.Progress, Checkpoint: value.Document,
		})
		return checkpointErr
	}, nil)
	outcome := jobs.NewMailRekey(db.Mail(), r.primary).Descriptor.Handler.Run(ctx, execution)
	require.Equal(t, job.OutcomeSucceeded, outcome.Kind, "%v", outcome.Err)
	result := outcome.Result
	proof, err := mail.DecodeRekeyResult(result)
	require.NoError(t, err)
	require.True(t, proof.RetirementSafe)
	require.Zero(t, proof.NonPrimaryReferences)
	_, err = db.Job().Complete(ctx, &store.JobCompletion{AttemptID: claim.Attempt.ID, ClaimToken: token, Kind: store.JobCompletionSucceeded, Result: result})
	require.NoError(t, err)
}

func TestMailSettingsMovePrimaryOnlyAfterRekeyProof(t *testing.T) {
	t.Parallel()
	r := promoteMailKey(t)
	r.startRekey(t)
	next := r.promote()
	require.True(t, store.IsSettingsMailKeyConflict(r.save()), "a running rekey keeps its primary")
	r.completeRekey(t)
	require.NoError(t, r.save(), "verified completion permits the next promotion")
	ctx, db, user, institution := t.Context(), r.db, r.user, r.institution
	stale := clusteredMailRekeyStart(t, ctx, db, user, institution, r.primary.PrimaryKeyID(), r.old.PrimaryKeyID(), model.NowUTC())
	_, err := db.Mail().StartRekey(ctx, stale)
	require.True(t, store.IsConflict(err), "a stale node must not restore the retired primary")
	fresh := clusteredMailRekeyStart(t, ctx, db, user, institution, next.PrimaryKeyID(), r.primary.PrimaryKeyID(), model.NowUTC())
	_, err = db.Mail().StartRekey(ctx, fresh)
	require.NoError(t, err)
}

func TestMailSeedCannotRestoreRetiredKey(t *testing.T) {
	t.Parallel()
	r := promoteMailKey(t)
	r.startRekey(t)
	r.completeRekey(t)
	r.cfg.Mail.SecretSealing.DecryptionKeys = nil
	require.NoError(t, r.save())

	ctx := t.Context()
	_, err := r.db.GetMaster().Exec(ctx, "DELETE FROM category_settings WHERE category = 'Mail'")
	require.NoError(t, err)
	_, err = r.db.Settings().Seed(ctx, r.seed)
	require.True(t, store.IsSettingsMailKeyConflict(err), "restoring a K1-only seed would lose K2: %v", err)
	var count int
	require.NoError(t, r.db.GetMaster().Get(ctx, &count, "SELECT count(*) FROM category_settings WHERE category = 'Mail'"))
	require.Zero(t, count)
}

func TestSubmissionReceiptDuringMailRotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTestStore(t)
	resetTestStore(t, db)
	input, command := storetest.NewSubmissionSealFixture(t, ctx, db)
	// Finish the fixture announcement before installing the receipt key ring.
	var occurrence string
	require.NoError(t, db.GetMaster().Get(ctx, &occurrence, "SELECT id FROM mail_fanout_bundles"))
	_, err := db.ExamSitting().CompleteMailExpansion(ctx, &store.ExamSittingMailExpansionCompletion{OccurrenceID: model.MailOccurrenceID(occurrence)})
	require.NoError(t, err)
	institution, err := db.Institution().GetSingleton(ctx)
	require.NoError(t, err)
	r := promoteMailKeyFor(t, db, institution)
	r.startRekey(t)

	// A node awaiting reload prepares the receipt with the previous primary.
	delivery := input.Notice.Delivery
	binding := secretseal.Binding{Purpose: mail.DeliverySealingPurpose, Owner: delivery.ID.String()}
	envelope, err := r.old.Seal(binding, []byte("synthetic receipt"))
	require.NoError(t, err)
	delivery.EncryptedPayload, err = json.Marshal(envelope)
	require.NoError(t, err)
	sealed, err := r.db.ExamSubmission().Seal(ctx, input, command)
	require.NoError(t, err)
	require.Equal(t, input.SubmissionID, sealed.Receipt.SubmissionID)
	read := func() secretseal.Envelope {
		t.Helper()
		stored, loadErr := r.db.Mail().GetDelivery(ctx, delivery.ID)
		require.NoError(t, loadErr)
		require.Equal(t, model.MailDeliveryQueued, stored.State)
		var payload secretseal.Envelope
		require.NoError(t, json.Unmarshal(stored.EncryptedPayload, &payload))
		return payload
	}
	require.Equal(t, r.old.PrimaryKeyID(), read().KeyID)
	r.cfg.Mail.SecretSealing.DecryptionKeys = nil
	require.True(t, store.IsSettingsMailKeyConflict(r.save()), "the receipt still needs K1")
	r.completeRekey(t)
	require.NoError(t, r.save())
	rotated := read()
	require.Equal(t, r.primary.PrimaryKeyID(), rotated.KeyID)
	remaining, err := secretseal.NewMailSealer(r.cfg.Mail)
	require.NoError(t, err)
	plaintext, err := remaining.Open(binding, rotated)
	require.NoError(t, err)
	require.Equal(t, "synthetic receipt", string(plaintext))
}
