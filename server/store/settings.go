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
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
)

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
	Category          string
	ExpectedRevision  int64
	ExpectedRevisions map[string]int64
	AuditID           model.AuditEventID
	Value             json.RawMessage
	Author            SettingsAuthor
	ChangedPaths      []string
}

type SettingsKeyCopy struct {
	KeyID         string
	SettingsKeyID string
	Envelope      []byte
	CreatedAt     time.Time
}

type SettingsSeed struct {
	WrappingKey *settings.SettingsKey
	OSUser      string
}

type SettingsKeyRotation struct {
	Current *settings.SettingsKey
	Next    *settings.SettingsKey
	OSUser  string
}

type SettingsNode struct {
	SettingsKeyID    string             `json:"settings_key_id"`
	StartedAt        time.Time          `json:"-"`
	NodeID           string             `json:"id"`
	Hostname         string             `json:"hostname"`
	AdvertiseAddress string             `json:"advertised_address"`
	AppliedRevisions map[string]int64   `json:"applied_revisions"`
	RestartPending   []string           `json:"pending_restarts"`
	Fallbacks        []SettingsFallback `json:"fallbacks"`
}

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
	ListCategories(context.Context) ([]SettingsCategory, error)
	Save(context.Context, *SettingsSave) (SettingsCategory, error)
	ListHistory(ctx context.Context, category string) ([]SettingsHistory, error)
	ListHistoryPage(ctx context.Context, category string, before int64, limit int) ([]SettingsHistory, error)
	ListLiveNodes(context.Context) ([]SettingsNode, error)
	GetRevision(ctx context.Context, category string, revision int64) (SettingsRevision, error)
	PreviousRevision(ctx context.Context, category string, before int64) (SettingsRevision, error)
	Seed(context.Context, *SettingsSeed) (bool, error)
	ListKeys(context.Context) ([]SettingsKeyCopy, error)
	RotateSettingsKey(context.Context, SettingsKeyRotation) error
	// UpsertNode fills StartedAt with the first persisted database time.
	UpsertNode(context.Context, *SettingsNode) error
	DeleteInactiveNodes(context.Context) error
	GetCertificate(ctx context.Context, name string) ([]byte, error)
	PutCertificate(context.Context, *SettingsCertificate) error
	DeleteCertificate(ctx context.Context, name string) error
}
