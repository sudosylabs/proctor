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
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type examSummaryRow struct {
	ID                      string         `db:"id"`
	AcademicUnitID          string         `db:"academic_unit_id"`
	AcademicUnitDisplayName string         `db:"academic_unit_display_name"`
	CreatorUserID           string         `db:"creator_user_id"`
	OwnerUserID             string         `db:"owner_user_id"`
	Title                   string         `db:"title"`
	UpdatedAt               time.Time      `db:"updated_at"`
	ArchivedAt              sql.NullTime   `db:"archived_at"`
	Revision                int64          `db:"revision"`
	ManagerCount            int            `db:"manager_count"`
	SittingCount            int            `db:"sitting_count"`
	MatchingSittingCount    int            `db:"matching_sitting_count"`
	SittingID               sql.NullString `db:"sitting_id"`
	SittingExamRevisionID   sql.NullString `db:"sitting_exam_revision_id"`
	SittingClassID          sql.NullString `db:"sitting_class_id"`
	SittingClassDisplayName sql.NullString `db:"sitting_class_display_name"`
	SittingScheduledStartAt sql.NullTime   `db:"sitting_scheduled_start_at"`
	SittingScheduledEndAt   sql.NullTime   `db:"sitting_scheduled_end_at"`
	SittingState            sql.NullString `db:"sitting_state"`
	SittingRevision         sql.NullInt64  `db:"sitting_revision"`
	// Selected only under store.ExamListBySitting.
	SittingOrderGroup sql.NullInt64 `db:"sitting_order_group"`
	SittingOrderKey   sql.NullInt64 `db:"sitting_order_key"`
}

type examCatalogReader interface {
	Select(context.Context, any, string, ...any) error
}

func (s SQLExamAuthoringStore) List(ctx context.Context, options store.ExamListOptions) ([]store.ExamSummary, error) {
	if err := validateExamListOptions(options); err != nil {
		return nil, err
	}
	query, args := examCatalogQuery(options, false)
	reader := s.catalogReader
	if reader == nil {
		reader = s.GetMaster()
	}
	rows, err := list[examSummaryRow](ctx, reader, "exam", "", query, args...)
	if err != nil {
		return nil, fmt.Errorf("list Exam catalog: %w", err)
	}
	result := make([]store.ExamSummary, 0, len(rows))
	for _, row := range rows {
		summary, err := row.model()
		if err != nil {
			return nil, err
		}
		result = append(result, summary)
	}
	return result, nil
}

// examCatalogQuery reads one page, or with count the rows a Count counts:
// the same filters and visibility without the per-row columns.
func examCatalogQuery(options store.ExamListOptions, count bool) (string, []any) {
	bySitting := options.EffectiveSort() == store.ExamListBySitting
	ordinaryRoots := idStrings(options.Visibility.OrdinaryAcademicUnitRootIDs)
	overrideRoots := idStrings(options.Visibility.OverrideAcademicUnitRootIDs)
	hasSittingFilters := len(options.SittingStates) > 0 || !options.EndsAfter.IsZero()
	query := `WITH RECURSIVE ordinary_units AS (
			SELECT id
			FROM academic_units
			WHERE id = ANY(?)
				AND archived_at IS NULL
			UNION ALL
			SELECT child.id
			FROM academic_units child
			JOIN ordinary_units parent ON child.parent_id = parent.id
			WHERE child.archived_at IS NULL
		),
		override_units AS (
			SELECT id
			FROM academic_units
			WHERE id = ANY(?)
				AND archived_at IS NULL
			UNION ALL
			SELECT child.id
			FROM academic_units child
			JOIN override_units parent ON child.parent_id = parent.id
			WHERE child.archived_at IS NULL
		),
		eligible_sittings AS (SELECT s.* FROM exam_sittings s WHERE TRUE`
	args := []any{pq.Array(ordinaryRoots), pq.Array(overrideRoots)}
	if len(options.SittingStates) > 0 {
		states := make([]string, len(options.SittingStates))
		for index, state := range options.SittingStates {
			states[index] = string(state)
		}

		query += ` AND s.state = ANY(?)`
		args = append(args, pq.Array(states))
	}

	if !options.EndsAfter.IsZero() {
		query += ` AND s.scheduled_end_at > ? AND s.scheduled_start_at < ?`
		args = append(args, model.TimeUTC(options.EndsAfter), model.TimeUTC(options.StartsBefore))
	}

	query += `)
`
	if count {
		query += `SELECT 1
` + `		FROM exams e JOIN exam_drafts d ON d.exam_id = e.id
		JOIN academic_units au ON au.id = e.academic_unit_id
`
	} else {
		query += `		SELECT e.id, e.academic_unit_id, au.display_name AS academic_unit_display_name,
			e.creator_user_id, e.owner_user_id, d.title, e.updated_at, e.archived_at, e.revision,
			(
				SELECT COUNT(*)
				FROM exam_managers counted
				WHERE counted.exam_id = e.id
			) AS manager_count,
			(
				SELECT COUNT(*)
				FROM exam_sittings counted
				WHERE counted.exam_id = e.id
			) AS sitting_count,
			(
				SELECT COUNT(*)
				FROM eligible_sittings counted
				WHERE counted.exam_id = e.id
			) AS matching_sitting_count,
			selected.id AS sitting_id, selected.exam_revision_id AS sitting_exam_revision_id,
			selected.class_id AS sitting_class_id,
			selected.class_display_name AS sitting_class_display_name,
			selected.scheduled_start_at AS sitting_scheduled_start_at,
			selected.scheduled_end_at AS sitting_scheduled_end_at, selected.state AS sitting_state,
			selected.revision AS sitting_revision`
		if bySitting {
			query += `,
			sitting_order.sitting_group AS sitting_order_group, sitting_order.sitting_key AS sitting_order_key`
		}
		query += `
		FROM exams e JOIN exam_drafts d ON d.exam_id = e.id
		JOIN academic_units au ON au.id = e.academic_unit_id
		LEFT JOIN LATERAL (
			SELECT s.id, s.exam_revision_id, s.class_id, c.display_name AS class_display_name,
				s.scheduled_start_at, s.scheduled_end_at, s.state, s.revision
			FROM eligible_sittings s
			JOIN classes c ON c.id = s.class_id
			WHERE s.exam_id = e.id
			ORDER BY CASE s.state
				WHEN 'paused' THEN 1
				WHEN 'closing' THEN 2
				WHEN 'open' THEN 3
				WHEN 'scheduled' THEN 4
				ELSE 5
			END,
				CASE WHEN s.state IN ('paused', 'closing', 'open') THEN s.scheduled_end_at END ASC,
				CASE
					WHEN s.state IN ('paused', 'closing', 'open') THEN s.scheduled_start_at
				END ASC,
				CASE WHEN s.state = 'scheduled' THEN s.scheduled_start_at END ASC,
				CASE WHEN s.state IN ('closed', 'canceled') THEN s.scheduled_end_at END DESC,
				CASE WHEN s.state IN ('closed', 'canceled') THEN s.id END DESC, s.id ASC
			LIMIT 1
		) selected ON TRUE
`
		if bySitting {
			query += examSittingOrderJoin
		}
	}
	query += `		WHERE (? = '' OR e.academic_unit_id = ?)
			AND e.copying_until IS NULL
	`
	args = append(args, options.AcademicUnitID.String(), options.AcademicUnitID.String())
	if hasSittingFilters {
		query += ` AND EXISTS (SELECT 1 FROM eligible_sittings matching WHERE matching.exam_id = e.id)`
	}
	if options.HasSittings != nil {
		presence := ` EXISTS`
		if !*options.HasSittings {
			presence = ` NOT EXISTS`
		}
		query += ` AND` + presence + ` (SELECT 1 FROM exam_sittings any_sitting WHERE any_sitting.exam_id = e.id)`
	}

	switch options.ArchiveFilter {
	case store.ExamArchiveActive:
		query += ` AND e.archived_at IS NULL`
	case store.ExamArchiveArchived:
		query += ` AND e.archived_at IS NOT NULL`
	case store.ExamArchiveAll:
	}

	if strings.TrimSpace(options.Query) != "" {
		query += ` AND d.title ILIKE ? ESCAPE '!'`
		args = append(args, directorySearchPattern(options.Query))
	}

	var visibilityPredicates []string
	if options.Visibility.OverrideInstitutionWide {
		visibilityPredicates = append(visibilityPredicates, `TRUE`)
	} else if len(overrideRoots) > 0 {
		visibilityPredicates = append(visibilityPredicates, `e.academic_unit_id IN (SELECT id FROM override_units)`)
	}

	if options.Visibility.OrdinaryInstitutionWide || len(ordinaryRoots) > 0 {
		visibilityPredicates = append(visibilityPredicates, `(
				EXISTS (
					SELECT 1
					FROM exam_managers actor_manager
					WHERE actor_manager.exam_id = e.id
						AND actor_manager.user_id = ?
				)
				AND EXISTS (
					SELECT 1
					FROM academic_unit_members actor_member
					WHERE actor_member.academic_unit_id = e.academic_unit_id
						AND actor_member.user_id = ?
						AND actor_member.archived_at IS NULL
						AND actor_member.start_at <= ?
						AND (actor_member.end_at IS NULL OR actor_member.end_at > ?)
				)
				AND (? OR e.academic_unit_id IN (SELECT id FROM ordinary_units))
			)`)
		membershipAt := model.TimeUTC(options.Visibility.OrdinaryMembershipAt)
		args = append(
			args,
			options.Visibility.ActorUserID.String(),
			options.Visibility.ActorUserID.String(),
			membershipAt,
			membershipAt,
			options.Visibility.OrdinaryInstitutionWide,
		)
	}

	if len(visibilityPredicates) == 0 {
		visibilityPredicates = append(visibilityPredicates, `FALSE`)
	}

	query += ` AND (` + strings.Join(visibilityPredicates, ` OR `) + `)`
	if count {
		return query, args
	}
	var cursor *keysetCursor
	if bySitting {
		if after := options.After; after != nil {
			cursor = &keysetCursor{after.Sitting.Group, after.Sitting.Key, after.ExamID.String()}
		}
		order := keysetOrder{first: "sitting_order.sitting_group", second: "sitting_order.sitting_key", third: "e.id"}
		return order.appendPage(query, args, cursor, options.Limit)
	}
	if after := options.After; after != nil {
		cursor = &keysetCursor{model.TimeUTC(after.UpdatedAt), after.ExamID.String()}
	}
	order := keysetOrder{first: "e.updated_at", second: "e.id", descending: true}
	return order.appendPage(query, args, cursor, options.Limit)
}

// examSittingOrderJoin computes each exam's store.ExamSittingOrder from the
// Sitting the catalog selected for it, so that one ascending keyset over
// (group, key, exam ID) gives store.ExamListBySitting. Groups 1 to 4 are
// store.ExamSittingOrderRunning to store.ExamSittingOrderNone. A key is the
// instant in microseconds since the epoch, negated for the groups listed
// latest first. Timestamps are stored to the microsecond, so the key is
// exact and a cursor holding it continues where the page ended.
const examSittingOrderJoin = `		CROSS JOIN LATERAL (
			SELECT CASE
				WHEN selected.state IN ('paused', 'closing', 'open') THEN 1
				WHEN selected.state = 'scheduled' THEN 2
				WHEN selected.state IN ('closed', 'canceled') THEN 3
				ELSE 4
			END AS sitting_group,
			CASE
				WHEN selected.state IN ('paused', 'closing', 'open')
					THEN (EXTRACT(EPOCH FROM selected.scheduled_end_at) * 1000000)::bigint
				WHEN selected.state = 'scheduled'
					THEN (EXTRACT(EPOCH FROM selected.scheduled_start_at) * 1000000)::bigint
				WHEN selected.state IN ('closed', 'canceled')
					THEN -(EXTRACT(EPOCH FROM selected.scheduled_end_at) * 1000000)::bigint
				ELSE -(EXTRACT(EPOCH FROM e.updated_at) * 1000000)::bigint
			END AS sitting_key
		) sitting_order
`

// Count counts the exams List would page through, with the same filters and
// visibility and no cursor, stopping at maximum.
func (s SQLExamAuthoringStore) Count(ctx context.Context, options store.ExamListOptions, maximum int) (int, error) {
	options.After, options.Limit = nil, 1
	if err := validateExamListOptions(options); err != nil {
		return 0, err
	}
	if !store.ValidCountMaximum(maximum) {
		return 0, store.NewErrInvalidInput("exam", "count_maximum", nil)
	}
	query, args := examCatalogQuery(options, true)
	query = `SELECT COUNT(*) FROM (` + query + ` LIMIT ?) counted`
	args = append(args, maximum)
	reader := s.catalogReader
	if reader == nil {
		reader = s.GetMaster()
	}
	counts, err := list[int](ctx, reader, "exam", "", query, args...)
	if err != nil {
		return 0, fmt.Errorf("count Exam catalog: %w", err)
	}
	if len(counts) != 1 {
		return 0, invalidPersistedState("exam", "count", errors.New("count returned no row"))
	}
	return counts[0], nil
}

func (s SQLExamAuthoringStore) Archive(
	ctx context.Context,
	input *store.ExamArchive,
	command *store.CommandIdempotency,
) (*store.ExamArchiveCommandResult, error) {
	return s.setExamArchived(ctx, input, command, true)
}

func (s SQLExamAuthoringStore) Unarchive(
	ctx context.Context,
	input *store.ExamArchive,
	command *store.CommandIdempotency,
) (*store.ExamArchiveCommandResult, error) {
	return s.setExamArchived(ctx, input, command, false)
}

func (s SQLExamAuthoringStore) setExamArchived(
	ctx context.Context,
	input *store.ExamArchive,
	command *store.CommandIdempotency,
	archived bool,
) (*store.ExamArchiveCommandResult, error) {
	if input == nil ||
		!input.ExamID.IsValid() ||
		!input.Authority.IsFor(model.ActionExamManage) ||
		input.ExpectedRevision < 1 ||
		!input.AuditEventID.IsValid() ||
		command == nil {
		return nil, store.NewErrInvalidInput("exam", "archive", nil)
	}

	name := "exam archive"
	if !archived {
		name = "exam unarchive"
	}
	result, err := runIdempotentMutation(ctx, s.SQLStore, name, idempotentMutation[*model.Exam]{
		command:      command,
		auditEventID: input.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (*model.Exam, error) {
			return changeExam(ctx, tx, input.ExamID, input.Authority, lockExamToChange, func(exam *lockedExam) (*model.Exam, error) {
				if err := setExamArchived(ctx, tx, input, exam, archived); err != nil {
					return nil, err
				}
				return exam.Exam, completeCommandAudit(ctx, tx, input.AuditEventID, exam.at, commandAudit{
					operation: name,
					result:    map[string]any{"exam_id": exam.ID.String(), "exam_revision": exam.Revision},
				})
			})
		},
		encode: func(exam *model.Exam) ([]byte, error) {
			return encodeOutcome(examArchiveOutcome{Exam: newExamDocument(exam)})
		},
		decode: func(data []byte) (*model.Exam, error) {
			var outcome examArchiveOutcome
			if decodeErr := decodeOutcome(data, &outcome); decodeErr != nil {
				return nil, decodeErr
			}

			return outcome.Exam.model()
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, exam *model.Exam, originalAuditID string) error {
			return completeCommandAuditNow(ctx, tx, input.AuditEventID, commandAudit{result: map[string]any{
				"exam_id":                 exam.ID.String(),
				"exam_revision":           exam.Revision,
				"idempotency_replayed":    true,
				"original_audit_event_id": originalAuditID,
			}})
		},
	})
	if err != nil {
		return nil, err
	}

	return &store.ExamArchiveCommandResult{Value: result.Value, Replayed: result.Replayed}, nil
}

func validateExamListOptions(options store.ExamListOptions) error {
	hasOrdinary := options.Visibility.OrdinaryInstitutionWide || len(options.Visibility.OrdinaryAcademicUnitRootIDs) > 0
	if options.Limit < 1 ||
		options.Limit > 201 ||
		!options.Visibility.ActorUserID.IsValid() ||
		hasOrdinary && options.Visibility.OrdinaryMembershipAt.IsZero() ||
		!validVisibilityIDs(options.Visibility.OrdinaryAcademicUnitRootIDs) ||
		!validVisibilityIDs(options.Visibility.OverrideAcademicUnitRootIDs) {
		return store.NewErrInvalidInput("exam", "list_options", nil)
	}

	return options.Validate()
}

func setExamArchived(ctx context.Context, tx *sqlxTxWrapper, input *store.ExamArchive, exam *lockedExam, archived bool) error {
	switch {
	case archived && exam.IsArchived():
		return store.NewErrConflict("exam", "exam_archived", nil)
	case !archived && !exam.IsArchived():
		return store.NewErrConflict("exam", "exam_active", nil)
	}
	if exam.Revision != input.ExpectedRevision {
		return store.NewErrConflict("exam", "exam_revision", nil)
	}
	change, apply := "archive", exam.Archive
	if !archived {
		change, apply = "unarchive", exam.Unarchive
	}
	if err := apply(exam.at); err != nil {
		return store.NewErrInvalidInput("exam", change, nil).Wrap(err)
	}
	return saveExam(ctx, tx, exam.Exam)
}

func (r examSummaryRow) model() (store.ExamSummary, error) {
	id, err := model.ParseExamID(r.ID)
	if err != nil {
		return store.ExamSummary{}, invalidPersistedState("exam", "id", err)
	}

	unitID, err := model.ParseAcademicUnitID(r.AcademicUnitID)
	if err != nil {
		return store.ExamSummary{}, invalidPersistedState("exam", "academic_unit_id", err)
	}

	creatorID, err := model.ParseUserID(r.CreatorUserID)
	if err != nil {
		return store.ExamSummary{}, invalidPersistedState("exam", "creator_user_id", err)
	}

	ownerID, err := model.ParseUserID(r.OwnerUserID)
	if err != nil {
		return store.ExamSummary{}, invalidPersistedState("exam", "owner_user_id", err)
	}

	if r.Title == "" ||
		r.AcademicUnitDisplayName == "" ||
		r.UpdatedAt.IsZero() ||
		r.Revision < 1 ||
		r.ManagerCount < 1 ||
		r.SittingCount < 0 ||
		r.MatchingSittingCount < 0 ||
		r.MatchingSittingCount > r.SittingCount {
		return store.ExamSummary{}, invalidPersistedState("exam", "summary", errors.New("invalid Exam summary"))
	}

	result := store.ExamSummary{
		ID:                      id,
		AcademicUnitID:          unitID,
		AcademicUnitDisplayName: r.AcademicUnitDisplayName,
		CreatorUserID:           creatorID,
		OwnerUserID:             ownerID,
		Title:                   r.Title,
		UpdatedAt:               model.TimeUTC(r.UpdatedAt),
		ArchivedAt:              OptionalTimeFromNullTime(r.ArchivedAt),
		Revision:                r.Revision,
		ManagerCount:            r.ManagerCount,
		SittingCount:            r.SittingCount,
		MatchingSittingCount:    r.MatchingSittingCount,
	}
	if r.SittingOrderGroup.Valid != r.SittingOrderKey.Valid {
		return store.ExamSummary{}, invalidPersistedState("exam", "sitting_order", errors.New("partial Sitting order"))
	}
	if r.SittingOrderGroup.Valid {
		result.SittingOrder = store.ExamSittingOrder{Group: int(r.SittingOrderGroup.Int64), Key: r.SittingOrderKey.Int64}
	}
	if r.SittingID.Valid {
		if !r.SittingExamRevisionID.Valid ||
			!r.SittingClassID.Valid ||
			!r.SittingClassDisplayName.Valid ||
			!r.SittingScheduledStartAt.Valid ||
			!r.SittingScheduledEndAt.Valid ||
			!r.SittingState.Valid ||
			!r.SittingRevision.Valid {
			return store.ExamSummary{}, invalidPersistedState("exam", "sitting_summary", errors.New("partial Sitting summary"))
		}

		sittingID, parseErr := model.ParseExamSittingID(r.SittingID.String)
		if parseErr != nil {
			return store.ExamSummary{}, invalidPersistedState("exam", "sitting_id", parseErr)
		}

		revisionID, parseErr := model.ParseExamRevisionID(r.SittingExamRevisionID.String)
		if parseErr != nil {
			return store.ExamSummary{}, invalidPersistedState("exam", "sitting_exam_revision_id", parseErr)
		}

		classID, parseErr := model.ParseClassID(r.SittingClassID.String)
		state := model.ExamSittingState(r.SittingState.String)
		if parseErr != nil {
			return store.ExamSummary{}, invalidPersistedState("exam", "sitting_class_id", parseErr)
		}

		if !state.IsValid() ||
			r.SittingClassDisplayName.String == "" ||
			r.SittingRevision.Int64 < 1 ||
			!r.SittingScheduledEndAt.Time.After(r.SittingScheduledStartAt.Time) {
			return store.ExamSummary{}, invalidPersistedState("exam", "sitting_summary", errors.New("invalid Sitting summary"))
		}

		result.SittingSummary = &store.ExamCatalogSittingSummary{
			ID:               sittingID,
			ExamRevisionID:   revisionID,
			ClassID:          classID,
			ClassDisplayName: r.SittingClassDisplayName.String,
			ScheduledStartAt: model.TimeUTC(r.SittingScheduledStartAt.Time),
			ScheduledEndAt:   model.TimeUTC(r.SittingScheduledEndAt.Time),
			State:            state,
			Revision:         r.SittingRevision.Int64,
		}
	} else if r.SittingExamRevisionID.Valid ||
		r.SittingClassID.Valid ||
		r.SittingClassDisplayName.Valid ||
		r.SittingScheduledStartAt.Valid ||
		r.SittingScheduledEndAt.Valid ||
		r.SittingState.Valid ||
		r.SittingRevision.Valid {
		return store.ExamSummary{}, invalidPersistedState("exam", "sitting_summary", errors.New("orphan Sitting summary fields"))
	}

	return result, nil
}

// examDocument spells model.Exam inside persisted command outcomes.
type examDocument struct {
	ID                model.ExamID         `json:"id"`
	AcademicUnitID    model.AcademicUnitID `json:"academic_unit_id"`
	CreatorUserID     model.UserID         `json:"creator_user_id"`
	OwnerUserID       model.UserID         `json:"owner_user_id"`
	DefaultRevisionID model.ExamRevisionID `json:"default_revision_id,omitempty"`
	CreatedAt         time.Time            `json:"created_at"`
	UpdatedAt         time.Time            `json:"updated_at"`
	ArchivedAt        model.OptionalTime   `json:"archived_at"`
	Revision          int64                `json:"revision"`
}

func newExamDocument(exam *model.Exam) examDocument {
	return examDocument{
		ID:                exam.ID,
		AcademicUnitID:    exam.AcademicUnitID,
		CreatorUserID:     exam.CreatorUserID,
		OwnerUserID:       exam.OwnerUserID,
		DefaultRevisionID: exam.DefaultRevisionID,
		CreatedAt:         exam.CreatedAt,
		UpdatedAt:         exam.UpdatedAt,
		ArchivedAt:        exam.ArchivedAt,
		Revision:          exam.Revision,
	}
}

func (d examDocument) model() (*model.Exam, error) {
	exam := &model.Exam{
		ID:                d.ID,
		AcademicUnitID:    d.AcademicUnitID,
		CreatorUserID:     d.CreatorUserID,
		OwnerUserID:       d.OwnerUserID,
		DefaultRevisionID: d.DefaultRevisionID,
		CreatedAt:         d.CreatedAt,
		UpdatedAt:         d.UpdatedAt,
		ArchivedAt:        d.ArchivedAt,
		Revision:          d.Revision,
	}
	if err := validatePersistedModel("exam", exam); err != nil {
		return nil, err
	}

	return exam, nil
}

// examArchiveOutcome is the persisted outcome of an exam archive.
type examArchiveOutcome struct {
	Exam examDocument `json:"exam"`
}

func (examArchiveOutcome) outcomeDocument() {}
