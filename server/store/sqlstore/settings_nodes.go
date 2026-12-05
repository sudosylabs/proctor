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
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

// ListNodes reports the current and last known settings state of servers.
func (s SQLSettingsStore) ListNodes(ctx context.Context) ([]store.SettingsNode, error) {
	db := s.GetMaster()
	at, err := databaseWallTime(ctx, db)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID            string                  `db:"node_id"`
		SettingsKeyID string                  `db:"settings_key_id"`
		Hostname      string                  `db:"hostname"`
		Address       string                  `db:"advertise_address"`
		Revisions     json.RawMessage         `db:"applied_revisions"`
		Pending       pq.StringArray          `db:"restart_pending"`
		ApplyErrors   json.RawMessage         `db:"apply_errors"`
		Fallbacks     json.RawMessage         `db:"fallbacks"`
		State         store.SettingsNodeState `db:"state"`
		StartedAt     time.Time               `db:"started_at"`
		LastSeenAt    time.Time               `db:"last_seen_at"`
	}
	if readErr := db.Select(ctx, &rows, `WITH clock AS (SELECT ?::timestamptz AS at),
		status AS (
			SELECT node.node_id, node.settings_key_id, node.hostname, node.advertise_address,
				node.applied_revisions, node.restart_pending, node.fallbacks, node.apply_errors, node.started_at,
				CASE WHEN lease.expires_at > clock.at THEN 'online'
					WHEN node.stopped_at IS NOT NULL THEN 'stopped' ELSE 'offline' END AS state,
				CASE WHEN lease.expires_at > clock.at THEN clock.at
					ELSE COALESCE(node.stopped_at, GREATEST(node.seen_at, lease.updated_at)) END AS last_seen_at
			FROM node_settings node
			LEFT JOIN serving_node_leases lease ON lease.node_id = node.node_id
			CROSS JOIN clock
		)
		SELECT * FROM status WHERE state = 'online' OR last_seen_at >= ?
		ORDER BY (state = 'online') DESC, last_seen_at DESC, hostname`, at, at.Add(-store.SettingsNodeRetention)); readErr != nil {
		return nil, readErr
	}
	nodes := make([]store.SettingsNode, 0, len(rows))
	for _, row := range rows {
		node := store.SettingsNode{NodeID: row.ID, SettingsKeyID: row.SettingsKeyID, Hostname: row.Hostname, AdvertiseAddress: row.Address,
			RestartPending: append([]string{}, row.Pending...), State: row.State,
			StartedAt: model.TimeUTC(row.StartedAt), LastSeenAt: model.TimeUTC(row.LastSeenAt)}
		if decodeErr := json.Unmarshal(row.Revisions, &node.AppliedRevisions); decodeErr != nil {
			return nil, decodeErr
		}
		if decodeErr := json.Unmarshal(row.Fallbacks, &node.Fallbacks); decodeErr != nil {
			return nil, decodeErr
		}
		if decodeErr := json.Unmarshal(row.ApplyErrors, &node.ApplyErrors); decodeErr != nil {
			return nil, decodeErr
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func (s SQLSettingsStore) UpsertNode(ctx context.Context, node *store.SettingsNode) error {
	if node == nil || !model.IsValidOpaqueID(node.NodeID) || strings.TrimSpace(node.Hostname) == "" ||
		!secretseal.ValidKeyID(node.SettingsKeyID) || !secretseal.ValidKeyID(node.DataKeyID) {
		return store.NewErrInvalidInput("node_settings", "upsert", nil)
	}
	revisions := node.AppliedRevisions
	if revisions == nil {
		revisions = map[string]int64{}
	}
	applied, marshalErr := json.Marshal(revisions)
	if marshalErr != nil {
		return errors.New("encode applied settings revisions")
	}
	fallbacks, marshalErr := json.Marshal(append([]store.SettingsFallback{}, node.Fallbacks...))
	if marshalErr != nil {
		return marshalErr
	}
	applyErrors := node.ApplyErrors
	if applyErrors == nil {
		applyErrors = map[string]string{}
	}
	encodedErrors, marshalErr := json.Marshal(applyErrors)
	if marshalErr != nil {
		return marshalErr
	}
	pending := node.RestartPending
	if pending == nil {
		pending = []string{}
	}
	started, err := runSQLTransaction(ctx, s.GetMaster().Begin, "record settings node", func(ctx context.Context, tx *sqlxTxWrapper) (time.Time, error) {
		if err := lockAdvisoryShared(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
			return time.Time{}, err
		}
		var available bool
		if err := tx.Get(ctx, &available, `SELECT EXISTS (
			SELECT 1 FROM key_settings WHERE settings_key_id = ? AND data_key_id = ?
		)`, node.SettingsKeyID, node.DataKeyID); err != nil {
			return time.Time{}, err
		}
		if !available {
			return time.Time{}, settings.ErrSettingsKeyMismatch
		}
		if err := lockSettingsNodeLeases(ctx, tx, node.Hostname, node.NodeID); err != nil {
			return time.Time{}, err
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return time.Time{}, err
		}
		var live bool
		if liveErr := tx.Get(ctx, &live, `SELECT EXISTS (SELECT 1 FROM serving_node_leases WHERE node_id = ? AND expires_at > ?)`,
			node.NodeID, at); liveErr != nil {
			return time.Time{}, liveErr
		}
		if !live {
			return node.StartedAt, nil
		}
		started := node.StartedAt
		if started.IsZero() {
			started = at
		}
		var persisted time.Time
		err = tx.Get(ctx, &persisted, `INSERT INTO node_settings (node_id, settings_key_id, data_key_id, hostname, advertise_address,
			applied_revisions, restart_pending, fallbacks, apply_errors, started_at, seen_at)
			VALUES (?, ?, ?, ?, ?, ?::jsonb, ?, ?::jsonb, ?::jsonb, ?, ?)
			ON CONFLICT (hostname) DO UPDATE SET node_id = EXCLUDED.node_id,
			settings_key_id = EXCLUDED.settings_key_id, data_key_id = EXCLUDED.data_key_id,
			advertise_address = EXCLUDED.advertise_address,
			applied_revisions = EXCLUDED.applied_revisions, restart_pending = EXCLUDED.restart_pending,
			fallbacks = EXCLUDED.fallbacks, apply_errors = EXCLUDED.apply_errors,
			started_at = CASE WHEN node_settings.node_id = EXCLUDED.node_id
				THEN LEAST(node_settings.started_at, EXCLUDED.started_at) ELSE EXCLUDED.started_at END,
			seen_at = CASE WHEN node_settings.node_id = EXCLUDED.node_id
				THEN GREATEST(node_settings.seen_at, EXCLUDED.seen_at) ELSE EXCLUDED.seen_at END,
			stopped_at = NULL
			WHERE node_settings.node_id = EXCLUDED.node_id OR NOT EXISTS (
				SELECT 1 FROM serving_node_leases lease WHERE lease.node_id = node_settings.node_id AND lease.expires_at > ?
			)
			RETURNING started_at`, node.NodeID, node.SettingsKeyID, node.DataKeyID, node.Hostname, node.AdvertiseAddress,
			string(applied), pq.Array(pending), string(fallbacks), string(encodedErrors), model.TimeUTC(started), at, at)
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, fmt.Errorf("another running node uses hostname %q: %w", node.Hostname,
				store.NewErrConflict("node_settings", "node_settings_hostname", nil))
		}
		return model.TimeUTC(persisted), err
	})
	if err == nil {
		node.StartedAt = started
	}
	return err
}

// lockSettingsNodeLeases serializes writes for the hostname and fences lease
// renewal and withdrawal before sampling the database clock. Lease locks come
// before settings row locks, matching clean shutdown.
func lockSettingsNodeLeases(ctx context.Context, tx *sqlxTxWrapper, hostname, nodeID string) error {
	if err := lockAdvisory(ctx, tx, advisoryLockKey("node-settings-hostname", hostname)); err != nil {
		return err
	}
	var held []string
	return tx.Select(ctx, &held, `SELECT node_id FROM serving_node_leases
		WHERE node_id = ? OR node_id = (SELECT node_id FROM node_settings WHERE hostname = ?)
		ORDER BY node_id FOR SHARE`, nodeID, hostname)
}

func (s SQLSettingsStore) DeleteForgottenNodes(ctx context.Context) error {
	db := s.GetMaster()
	at, err := databaseWallTime(ctx, db)
	if err != nil {
		return err
	}
	// Expired lease rows still fence renewal under the same lease ID.
	_, err = db.Exec(ctx, `DELETE FROM node_settings node WHERE NOT EXISTS (
		SELECT 1 FROM serving_node_leases lease WHERE lease.node_id = node.node_id AND lease.expires_at > ?
	) AND COALESCE(node.stopped_at, GREATEST(node.seen_at, (
		SELECT lease.updated_at FROM serving_node_leases lease WHERE lease.node_id = node.node_id
	))) < ?`, at, at.Add(-store.SettingsNodeRetention))
	return err
}

type settingsNodeForgetOutcome struct {
	Hostname string `json:"hostname"`
}

func (settingsNodeForgetOutcome) outcomeDocument() {}

func (s SQLSettingsStore) ForgetNode(ctx context.Context, input *store.SettingsNodeForget, command *store.CommandIdempotency) error {
	if input == nil || strings.TrimSpace(input.Hostname) == "" || !input.AuditEventID.IsValid() || input.AuditAt.IsZero() ||
		command == nil || command.Operation != store.SettingsForgetNodeOperation {
		return store.NewErrInvalidInput("node_settings", "forget", nil)
	}
	_, err := runIdempotentMutation(ctx, s.SQLStore, "forget settings node", idempotentMutation[settingsNodeForgetOutcome]{
		command:      command,
		auditEventID: input.AuditEventID,
		execute: func(ctx context.Context, tx *sqlxTxWrapper) (settingsNodeForgetOutcome, error) {
			return forgetSettingsNode(ctx, tx, input)
		},
		encode: func(outcome settingsNodeForgetOutcome) ([]byte, error) { return encodeOutcome(outcome) },
		decode: func(data []byte) (settingsNodeForgetOutcome, error) {
			var outcome settingsNodeForgetOutcome
			if err := decodeOutcome(data, &outcome); err != nil {
				return settingsNodeForgetOutcome{}, err
			}
			if outcome.Hostname != input.Hostname {
				return settingsNodeForgetOutcome{}, invalidPersistedState("command_outcome", "hostname", errors.New("hostname changed"))
			}
			return outcome, nil
		},
		completeReplay: func(ctx context.Context, tx *sqlxTxWrapper, outcome settingsNodeForgetOutcome, originalAuditID string) error {
			return completeSettingsNodeForgetAudit(ctx, tx, input, outcome, originalAuditID)
		},
	})
	return err
}

func forgetSettingsNode(ctx context.Context, tx *sqlxTxWrapper, input *store.SettingsNodeForget) (settingsNodeForgetOutcome, error) {
	if err := lockSettingsNodeLeases(ctx, tx, input.Hostname, ""); err != nil {
		return settingsNodeForgetOutcome{}, err
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return settingsNodeForgetOutcome{}, err
	}
	var verdict string
	err = tx.Get(ctx, &verdict, `WITH removed AS (
		DELETE FROM node_settings node WHERE node.hostname = ? AND NOT EXISTS (
			SELECT 1 FROM serving_node_leases lease WHERE lease.node_id = node.node_id AND lease.expires_at > ?
		) RETURNING node.hostname
	)
	SELECT CASE WHEN EXISTS (SELECT 1 FROM removed) THEN 'removed'
		WHEN EXISTS (
			SELECT 1 FROM node_settings node JOIN serving_node_leases lease ON lease.node_id = node.node_id
			WHERE node.hostname = ? AND lease.expires_at > ?
		) THEN 'online' ELSE 'missing' END`, input.Hostname, at, input.Hostname, at)
	if err != nil {
		return settingsNodeForgetOutcome{}, err
	}
	switch verdict {
	case "removed":
		outcome := settingsNodeForgetOutcome{Hostname: input.Hostname}
		return outcome, completeSettingsNodeForgetAudit(ctx, tx, input, outcome, "")
	case "online":
		return settingsNodeForgetOutcome{}, store.NewErrConflict("node_settings", "node_online", nil)
	default:
		return settingsNodeForgetOutcome{}, store.NewErrNotFound("node_settings", "")
	}
}

func completeSettingsNodeForgetAudit(ctx context.Context, tx *sqlxTxWrapper, input *store.SettingsNodeForget,
	outcome settingsNodeForgetOutcome, originalAuditID string,
) error {
	return completeCommandAudit(ctx, tx, input.AuditEventID, input.AuditAt, commandAudit{result: struct {
		Hostname             string `json:"hostname"`
		OriginalAuditEventID string `json:"original_audit_event_id,omitempty"`
	}{outcome.Hostname, originalAuditID}})
}
