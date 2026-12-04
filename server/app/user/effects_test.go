// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package user

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
)

func TestProfilePictureRealtimeEffectContainsOnlySafeChangeMetadata(t *testing.T) {
	publisher := &realtimetest.Publisher{}
	service := &Service{publisher: publisher}
	changed := &model.User{
		ID:                      model.NewUserID(),
		Revision:                4,
		ProfilePictureChangedAt: model.OptionalTime{Time: time.UnixMilli(500), Valid: true},
	}
	changed.CustomProfilePictureFileID = model.NewFileEntryID()
	require.NoError(t, service.publishProfilePictureChanged(context.Background(), changed))
	calls := publisher.Calls()
	require.Len(t, calls, 2, "the picture change, then user.changed for the User's viewers")
	require.Equal(t, "user.changed", calls[1].Event.Name)
	require.Equal(t, realtimetest.Publish, calls[0].Method)
	require.Equal(t, "user_profile_picture_changed", calls[0].Event.Name)
	require.Equal(t, changed.ID, calls[0].Event.UserID)
	require.Empty(t, calls[0].Event.Action)
	require.Empty(t, calls[0].Event.Resource)
	var data map[string]any
	require.NoError(t, json.Unmarshal(calls[0].Event.Data, &data))
	require.Len(t, data, 3)
	require.Equal(t, "custom", data["profile_picture_kind"])
	require.Equal(t, float64(4), data["revision"])
	require.Equal(t, "1970-01-01T00:00:00.5Z", data["changed_at"])
}
