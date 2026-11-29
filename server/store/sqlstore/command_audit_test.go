// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestCommandAuditKeepsFailureClassification(t *testing.T) {
	t.Parallel()

	id := model.NewAuditEventID()
	value := make(chan struct{})
	var validation *model.ValidationError
	var invalid *store.ErrInvalidInput
	unclassified := completeCommandAudit(t.Context(), nil, id, model.NowUTC(), commandAudit{result: value})
	require.ErrorAs(t, unclassified, &validation)
	require.NotErrorAs(t, unclassified, &invalid)

	classified := completeCommandAudit(t.Context(), nil, id, model.NowUTC(), commandAudit{
		result: value, encodingResource: "assistant_profile", operation: "assistant profile",
	})
	require.ErrorAs(t, classified, &validation)
	require.ErrorAs(t, classified, &invalid)
	require.Equal(t, "assistant_profile", invalid.Entity)
	require.Equal(t, "audit", invalid.Field)

	completion := completeCommandAudit(t.Context(), nil, id, time.Time{}, commandAudit{operation: "Exam Sitting"})
	require.ErrorContains(t, completion, "complete Exam Sitting audit:")
	require.ErrorAs(t, completion, &invalid)
	require.Equal(t, "audit_event", invalid.Entity)
	require.Equal(t, "completion", invalid.Field)
}
