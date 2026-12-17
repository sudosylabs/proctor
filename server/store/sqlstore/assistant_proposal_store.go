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
	"strconv"
	"strings"

	"github.com/sudosylabs/proctor/server/model"
)

type workspaceFileWrite struct {
	path   string
	base   model.WorkspaceContentVersion
	sha256 string
	size   int64
}

// Index only the fingerprint when the proposal is recorded. The transcript
// retains its complete result for the client.
func indexAssistantProposal(ctx context.Context, tx *sqlxTxWrapper, id model.ExamAttemptID, record *model.AssistantRecord) error {
	call := record.Call
	if call.Tool != "propose_edit" || call.Phase != "completed" || call.Outcome != "proposed" {
		return nil
	}
	var fingerprint struct {
		Path   string                        `json:"path"`
		Base   model.WorkspaceContentVersion `json:"base_content_version"`
		SHA256 string                        `json:"sha256"`
		Size   int64                         `json:"size_bytes"`
	}
	if json.Unmarshal([]byte(call.Result), &fingerprint) != nil {
		return nil
	}
	path, err := model.NormalizeAttemptWorkspacePath(fingerprint.Path)
	if err != nil || path != fingerprint.Path || (fingerprint.Base != "" && !fingerprint.Base.IsValid()) ||
		!model.IsValidSHA256Fingerprint("sha256:"+fingerprint.SHA256) || fingerprint.Size < 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO exam_attempt_assistant_proposals
		(exam_attempt_id,call_id,sequence,conversation_id,duration_milliseconds,path,base_content_version,sha256,size_bytes)
		VALUES(?,?,?,?,?,?,?,?,?)`, id.String(), call.CallID.String(), record.Sequence, call.ConversationID.String(),
		call.DurationMilliseconds, path, fingerprint.Base.String(), fingerprint.SHA256, fingerprint.Size)
	return err
}

// AssistantAttributionFailures counts batches with an attribution storage
// failure on this node. It counts attempts: a batch whose transaction runs
// again after a deadlock can count twice.
func (ss *SQLStore) AssistantAttributionFailures() uint64 {
	return ss.assistantAttributionFailures.Load()
}

func (ss *SQLStore) reportAssistantAttributionFailure(ctx context.Context) {
	ss.assistantAttributionFailures.Add(1)
	if ss.settings.Diagnostics != nil {
		// Database errors can include the private proposal path.
		ss.settings.Diagnostics.WarnContext(ctx, "Assistant proposal attribution failed during a workspace write")
	}
}

// Keep successful attribution in the transaction that holds the workspace
// and attempt locks. A savepoint isolates failures from the candidate save.
func (ss *SQLStore) recordAssistantAttribution(ctx context.Context, tx *sqlxTxWrapper, id model.ExamAttemptID,
	author model.AttemptWorkspaceAuthor, files []workspaceFileWrite,
) {
	if author.Kind != model.AttemptWorkspaceAuthorCandidate || len(files) == 0 {
		return
	}
	if err := attributeInSavepoint(ctx, tx, id, files); err != nil {
		ss.reportAssistantAttributionFailure(ctx)
	}
}

func attributeInSavepoint(ctx context.Context, tx *sqlxTxWrapper, id model.ExamAttemptID, files []workspaceFileWrite) error {
	if _, err := tx.Exec(ctx, `SAVEPOINT assistant_attribution`); err != nil {
		return err
	}
	err := appendAppliedAssistantProposals(ctx, tx, id, files)
	if err != nil {
		if _, rollbackErr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT assistant_attribution`); rollbackErr != nil {
			return rollbackErr
		}
	}
	if _, releaseErr := tx.Exec(ctx, `RELEASE SAVEPOINT assistant_attribution`); releaseErr != nil {
		return releaseErr
	}
	return err
}

type assistantProposalMatch struct {
	CallID               model.AssistantCallID         `db:"call_id"`
	TurnID               model.AssistantTurnID         `db:"turn_id"`
	ConversationID       model.AssistantConversationID `db:"conversation_id"`
	DurationMilliseconds int64                         `db:"duration_milliseconds"`
}

func findAppliedAssistantProposals(
	ctx context.Context, tx *sqlxTxWrapper, id model.ExamAttemptID, files []workspaceFileWrite,
) ([]assistantProposalMatch, error) {
	arguments := make([]any, 0, 4*len(files)+1)
	for _, file := range files {
		arguments = append(arguments, file.path, file.base.String(), file.sha256, file.size)
	}
	arguments = append(arguments, id.String())
	slots := strings.TrimSuffix(strings.Repeat("(?, ?, ?, ?::bigint),", len(files)), ",")
	var matches []assistantProposalMatch
	// Take the latest matching proposal per path, even when several versions
	// of the same file were written in one batch.
	err := tx.Select(ctx, &matches, `SELECT latest.call_id,c.turn_id,latest.conversation_id,latest.duration_milliseconds
		FROM (
			SELECT DISTINCT ON (w.path) p.exam_attempt_id,p.call_id,p.sequence,p.conversation_id,p.duration_milliseconds
			FROM (VALUES `+slots+`) AS w(path,base_content_version,sha256,size_bytes)
			JOIN LATERAL (
				SELECT exam_attempt_id,call_id,sequence,conversation_id,duration_milliseconds
				FROM exam_attempt_assistant_proposals
				WHERE exam_attempt_id=? AND path=w.path AND base_content_version=w.base_content_version
					AND sha256=w.sha256 AND size_bytes=w.size_bytes
				ORDER BY sequence DESC LIMIT 1
			) p ON TRUE
			ORDER BY w.path,p.sequence DESC
		) latest
		JOIN exam_attempt_assistant_calls c ON c.exam_attempt_id=latest.exam_attempt_id AND c.sequence=latest.sequence
		ORDER BY latest.sequence DESC`, arguments...)
	return matches, err
}

func appendAppliedAssistantProposals(ctx context.Context, tx *sqlxTxWrapper, id model.ExamAttemptID, files []workspaceFileWrite) error {
	matches, err := findAppliedAssistantProposals(ctx, tx, id, files)
	if err != nil || len(matches) == 0 {
		return err
	}
	inventory, err := lockAssistantInventory(ctx, tx, id)
	if err != nil {
		return err
	}
	for _, match := range matches {
		if inventory.Records >= model.AssistantTranscriptMaximumRecords-32 || inventory.Bytes+4096 > model.AssistantTranscriptMaximumBytes-(64<<10) {
			break
		}
		call := model.AssistantCall{
			ConversationID: match.ConversationID, TurnID: match.TurnID, CallID: match.CallID,
			Tool: "propose_edit", Phase: "applied", Outcome: "applied", Arguments: json.RawMessage(`{}`),
			Result:               "Matched candidate batch at transcript record " + strconv.FormatInt(inventory.Records+1, 10),
			DurationMilliseconds: match.DurationMilliseconds,
		}
		record, err := appendAssistantRecord(ctx, tx, id, model.AssistantRecord{Call: &call}, false)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM exam_attempt_assistant_proposals WHERE exam_attempt_id=? AND call_id=?`,
			id.String(), match.CallID.String()); err != nil {
			return err
		}
		canonical, err := record.Canonical()
		if err != nil {
			return err
		}
		inventory.Records++
		inventory.Bytes += int64(len(canonical))
	}
	return nil
}
