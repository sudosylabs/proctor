// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

type userSettingsChangedData struct {
	Revision      string `json:"revision"`
	FormatVersion int    `json:"format_version"`
	ChangedAt     string `json:"changed_at"`
}

type collectionInvalidationData struct {
	SchemaVersion int `json:"schema_version"`
}

// NewCandidateExamActivityChangedEvent carries no selector because the
// envelope already targets the candidate.
func NewCandidateExamActivityChangedEvent(candidateID model.UserID) (Event, error) {
	if !candidateID.IsValid() {
		return Event{}, errors.New("candidate Exam activity invalidation requires a valid User identity")
	}
	data, err := json.Marshal(collectionInvalidationData{SchemaVersion: 1})
	if err != nil {
		return Event{}, fmt.Errorf("encode candidate Exam activity invalidation: %w", err)
	}
	return Event{Name: candidateExamActivityChangedMessage.name, UserID: candidateID, Data: data}, nil
}

// NewCurrentUserContextChangedEvent is a content-free refetch signal for the
// user's current-user context.
func NewCurrentUserContextChangedEvent(userID model.UserID) (Event, error) {
	if !userID.IsValid() {
		return Event{}, errors.New("current User context invalidation requires a valid User identity")
	}
	data, err := json.Marshal(collectionInvalidationData{SchemaVersion: 1})
	if err != nil {
		return Event{}, fmt.Errorf("encode current User context invalidation: %w", err)
	}
	return Event{Name: currentUserContextChangedMessage.name, UserID: userID, Data: data}, nil
}

// NewCurrentUserSessionsChangedEvent names no session; the connections of an
// ended session close anyway.
func NewCurrentUserSessionsChangedEvent(userID model.UserID) (Event, error) {
	if !userID.IsValid() {
		return Event{}, errors.New("current User Sessions invalidation requires a valid User identity")
	}
	data, err := json.Marshal(collectionInvalidationData{SchemaVersion: 1})
	if err != nil {
		return Event{}, fmt.Errorf("encode current User Sessions invalidation: %w", err)
	}
	return Event{Name: currentUserSessionsChangedMessage.name, UserID: userID, Data: data}, nil
}

type notificationsChangedData struct {
	SchemaVersion int   `json:"schema_version"`
	SyncCursor    int64 `json:"sync_cursor"`
}

// NewCurrentUserNotificationsChangedEvent tells the user's devices to read
// their inbox changes; it carries the cursor so a device already there skips
// the read.
func NewCurrentUserNotificationsChangedEvent(userID model.UserID, syncCursor int64) (Event, error) {
	if !userID.IsValid() || syncCursor < 0 {
		return Event{}, errors.New("notification inbox change event requires a valid User identity and cursor")
	}
	data, err := json.Marshal(notificationsChangedData{SchemaVersion: 1, SyncCursor: syncCursor})
	if err != nil {
		return Event{}, fmt.Errorf("encode notification inbox change: %w", err)
	}
	return Event{Name: currentUserNotificationsChangedMessage.name, UserID: userID, Data: data}, nil
}

// NewUserSettingsChangedEvent is a content-free refetch hint; no settings or
// client details travel.
func NewUserSettingsChangedEvent(
	userID model.UserID,
	revision model.UserSettingsRevision,
	formatVersion int,
	changedAt time.Time,
) (Event, error) {
	if !userID.IsValid() || !revision.IsValid() || formatVersion <= 0 || changedAt.IsZero() {
		return Event{}, errors.New("User Settings change event requires valid bounded metadata")
	}

	data, err := json.Marshal(userSettingsChangedData{
		Revision:      revision.String(),
		FormatVersion: formatVersion,
		ChangedAt:     model.FormatRFC3339(changedAt),
	})
	if err != nil {
		return Event{}, fmt.Errorf("encode User Settings change event: %w", err)
	}

	return Event{
		Name:   userSettingsChangedMessage.name,
		UserID: userID,
		Data:   data,
	}, nil
}

type userProfilePictureChangedData struct {
	ProfilePictureKind string `json:"profile_picture_kind"`
	Revision           int64  `json:"revision"`
	ChangedAt          string `json:"changed_at"`
}

// NewUserProfilePictureChangedEvent says whether the user now shows a custom
// picture or their default.
func NewUserProfilePictureChangedEvent(
	userID model.UserID,
	custom bool,
	revision int64,
	changedAt time.Time,
) (Event, error) {
	if !userID.IsValid() || revision < 1 || changedAt.IsZero() {
		return Event{}, errors.New("User profile picture event requires valid bounded metadata")
	}

	kind := "default"
	if custom {
		kind = "custom"
	}
	data, err := json.Marshal(userProfilePictureChangedData{
		ProfilePictureKind: kind,
		Revision:           revision,
		ChangedAt:          model.FormatRFC3339(changedAt),
	})
	if err != nil {
		return Event{}, fmt.Errorf("encode User profile picture event: %w", err)
	}

	return Event{Name: userProfilePictureChangedMessage.name, UserID: userID, Data: data}, nil
}

// PublishCurrentUserContextChanged tells a user's clients to refetch their context.
func PublishCurrentUserContextChanged(ctx context.Context, publisher Publisher, userID model.UserID) error {
	event, err := NewCurrentUserContextChangedEvent(userID)
	if err != nil {
		return err
	}
	return publisher.Publish(ctx, event)
}
