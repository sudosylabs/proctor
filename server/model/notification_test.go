// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNotificationParamsHoldOnlyMachineValues(t *testing.T) {
	t.Parallel()

	at := time.Unix(1, 0)
	valid := func(params map[string]string) error {
		return (&Notification{ID: NewNotificationID(), Kind: NotificationJobFailed, GroupKey: "job:1", SubjectID: "1",
			Params: params, CreatedAt: at, UpdatedAt: at}).Validate()
	}
	require.NoError(t, valid(map[string]string{"count": "3", "host": "gpu-1", "at": "2026-12-07T10:00:00Z"}))
	for name, params := range map[string]map[string]string{
		"line break":     {"name": "Ada\nLovelace"},
		"padded":         {"name": " Ada"},
		"empty value":    {"name": ""},
		"capital name":   {"Name": "x"},
		"too many":       {"a": "1", "b": "1", "c": "1", "d": "1", "e": "1", "f": "1", "g": "1", "h": "1", "i": "1"},
		"oversize value": {"name": string(make([]byte, NotificationParamValueMaxLength+1))},
	} {
		require.Error(t, valid(params), name)
	}
}

func TestEveryNotificationKindHasASeverityAndSubject(t *testing.T) {
	t.Parallel()

	for _, kind := range NotificationKinds() {
		require.NotEmpty(t, kind.Severity(), kind)
		require.NotEmpty(t, kind.Subject(), kind)
	}
}
