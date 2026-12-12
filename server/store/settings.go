// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
)

// ListenersPerNode counts the dedicated Job and settings connections
// outside the application and control pools.
const ListenersPerNode = 2

// DatabaseCapacity describes the installation-wide connection budget on the main PostgreSQL server.
type DatabaseCapacity struct {
	Nodes    int64 `db:"nodes"`
	Maximum  int64 `db:"maximum"`
	Reserved int64 `db:"reserved"`
}

type SettingsAuthorKind string

const (
	SettingsAuthorUser     SettingsAuthorKind = "user"
	SettingsAuthorOperator SettingsAuthorKind = "operator"
)

type SettingsAuthor struct {
	Kind   SettingsAuthorKind `json:"kind"`
	UserID model.UserID       `json:"user_id,omitempty"`
	OSUser string             `json:"os_user,omitempty"`
}

type SettingsCategory struct {
	Category  string
	Revision  int64
	Value     json.RawMessage
	UpdatedAt time.Time
}

// SettingsHistory reports changes without exposing category values.
type SettingsHistory struct {
	Category     string         `json:"category"`
	Revision     int64          `json:"revision"`
	Author       SettingsAuthor `json:"author"`
	ChangedPaths []string       `json:"changed_paths"`
	CreatedAt    time.Time      `json:"created_at"`
}

type SettingsRevision struct {
	SettingsHistory
	Value json.RawMessage
}

type SettingsSave struct {
	// Ring opens submitted Authentication or Mail documents for the
	// transactional key usage check. It is never persisted with the change.
	Ring *settings.SettingsSealer `json:"-"`
	// RetiringMFAKeyID names the fallback to remove after a proven rekey and a live usage check.
	RetiringMFAKeyID  string
	PendingID         string
	Category          string
	ExpectedRevision  int64
	ExpectedRevisions map[string]int64
	AuditID           model.AuditEventID
	Value             json.RawMessage
	Author            SettingsAuthor
	ChangedPaths      []string
}

// PendingSettings is safe for the status API. Sealed drafts are loaded only by the applying job.
type PendingSettings struct {
	ID        string
	Category  string
	Author    model.UserID
	State     string
	CreatedAt time.Time
	Failure   string
}

// PendingSettingsDraft holds the sealed value and revision fence for the worker.
type PendingSettingsDraft struct {
	PendingSettings
	Value             json.RawMessage
	ExpectedRevisions map[string]int64
	ChangedPaths      []string
	Notify            bool
}

type SettingsKeyCopy struct {
	DataKeyID     string
	Primary       bool
	KeyID         string
	SettingsKeyID string
	Envelope      []byte
	CreatedAt     time.Time
}

type SettingsSeed struct {
	WrappingKey *settings.SettingsKey
	OSUser      string
}

// SettingsKeyRotation supplies the wrapping keys and author for a rollout.
type SettingsKeyRotation struct {
	Current *settings.SettingsKey
	Next    *settings.SettingsKey
	OSUser  string
}

// SettingsDataKeyRotation identifies the wrapping key and author for a data-key change.
type SettingsDataKeyRotation struct {
	Key    *settings.SettingsKey
	OSUser string
}

// SettingsHistoryReseal supplies the key ring used to re-seal history and certificates.
type SettingsHistoryReseal struct {
	Ring *settings.SettingsSealer
}

type SettingsNodeState string

const (
	SettingsNodeOnline  SettingsNodeState = "online"
	SettingsNodeStopped SettingsNodeState = "stopped"
	SettingsNodeOffline SettingsNodeState = "offline"
)

// SettingsNodeRetention keeps the last reported state available after a node stops serving.
const SettingsNodeRetention = 7 * 24 * time.Hour

const SettingsForgetNodeOperation = "settings.forget_node"

type SettingsNodeForget struct {
	Hostname     string
	AuditEventID model.AuditEventID
	AuditAt      time.Time
}

type SettingsNode struct {
	DataKeyID        string             `json:"-"`
	SettingsKeyID    string             `json:"settings_key_id"`
	StartedAt        time.Time          `json:"-"`
	LastSeenAt       time.Time          `json:"-"`
	State            SettingsNodeState  `json:"state"`
	NodeID           string             `json:"id"`
	Hostname         string             `json:"hostname"`
	AdvertiseAddress string             `json:"advertised_address"`
	ApplyErrors      map[string]string  `json:"apply_errors"`
	AppliedRevisions map[string]int64   `json:"applied_revisions"`
	RestartPending   []string           `json:"pending_restarts"`
	Fallbacks        []SettingsFallback `json:"fallbacks"`
}

// SettingsFallback records which revision a node selected after rejecting a newer one.
type SettingsFallback struct {
	Category        string `json:"category"`
	CurrentRevision int64  `json:"current_revision"`
	AppliedRevision int64  `json:"applied_revision"`
}

type SettingsCertificate struct {
	Name     string
	Envelope []byte
}

// SettingsStore owns the configuration revision and its author record. Values
// crossing this boundary contain only sealed forms of declared secrets.
type SettingsStore interface {
	DatabaseCapacity(context.Context) (DatabaseCapacity, error)
	CheckStorageUpload(context.Context) error
	ListPending(context.Context) ([]PendingSettings, error)
	PendingDraft(context.Context, string) (PendingSettingsDraft, error)
	ScheduleSettings(context.Context, *SettingsSave, bool, *model.Job) (PendingSettings, error)
	FinishPending(ctx context.Context, id, state, failure string, actor model.UserID, mail *PreparedMail) error
	ListCategories(context.Context) ([]SettingsCategory, error)
	Save(context.Context, *SettingsSave) (SettingsCategory, error)
	ListHistory(ctx context.Context, category string) ([]SettingsHistory, error)
	ListHistoryPage(ctx context.Context, category string, before int64, limit int) ([]SettingsHistory, error)
	ListNodes(context.Context) ([]SettingsNode, error)
	GetRevision(ctx context.Context, category string, revision int64) (SettingsRevision, error)
	PreviousRevision(ctx context.Context, category string, before int64) (SettingsRevision, error)
	Seed(context.Context, *SettingsSeed) (bool, error)
	ListKeys(context.Context) ([]SettingsKeyCopy, error)
	RotateSettingsKey(context.Context, SettingsKeyRotation) error
	PromoteSettingsDataKey(context.Context, SettingsDataKeyRotation) error
	ResealSettingsHistoryAndCertificates(context.Context, SettingsHistoryReseal) error
	FinishSettingsDataKey(context.Context, SettingsDataKeyRotation) error
	// UpsertNode fills StartedAt with the first persisted database time.
	UpsertNode(context.Context, *SettingsNode) error
	DeleteForgottenNodes(context.Context) error
	ForgetNode(context.Context, *SettingsNodeForget, *CommandIdempotency) error
	GetCertificate(ctx context.Context, name string) ([]byte, error)
	PutCertificate(context.Context, *SettingsCertificate) error
	DeleteCertificate(ctx context.Context, name string) error
}

// IsSettingsDataKeyConflict identifies a write refused by the primary data-key fence.
func IsSettingsDataKeyConflict(err error) bool {
	conflict, ok := errors.AsType[*ErrConflict](err)
	return ok && conflict.Resource == "settings" && conflict.Constraint == "data key"
}

// IsSettingsMailKeyConflict identifies a ring that cannot cover durable mail state.
func IsSettingsMailKeyConflict(err error) bool {
	conflict, ok := errors.AsType[*ErrConflict](err)
	return ok && conflict.Resource == "settings" && conflict.Constraint == "mail key in use"
}

// IsSettingsMFAKeyConflict identifies a ring that cannot cover durable MFA state.
func IsSettingsMFAKeyConflict(err error) bool {
	conflict, ok := errors.AsType[*ErrConflict](err)
	return ok && conflict.Resource == "settings" && conflict.Constraint == "MFA key in use"
}

// IsSettingsStorageMoveConflict reports that a move would leave stored files behind.
func IsSettingsStorageMoveConflict(err error) bool {
	conflict, ok := errors.AsType[*ErrConflict](err)
	return ok && conflict.Resource == "settings" && conflict.Constraint == "storage move"
}

// OpenSettingsKeyRing opens the data-key copies addressed to the supplied settings key.
func OpenSettingsKeyRing(copies []SettingsKeyCopy, key *settings.SettingsKey) (*settings.SettingsSealer, error) {
	var primary settings.WrappedDataKey
	var fallbacks []settings.WrappedDataKey
	for _, copy := range copies {
		if copy.SettingsKeyID != key.ID() {
			continue
		}
		wrapped := settings.WrappedDataKey{CopyID: copy.KeyID, DataKeyID: copy.DataKeyID, Envelope: copy.Envelope}
		if copy.Primary {
			primary = wrapped
		} else {
			fallbacks = append(fallbacks, wrapped)
		}
	}
	if primary.CopyID == "" {
		return nil, settings.ErrSettingsKeyMismatch
	}
	return key.OpenKeyRing(primary, fallbacks)
}
