//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/store/storetest"
)

func TestExecutionEnabledSittingLifecycleFactorySchedulesSealing(t *testing.T) {
	persistence := openClusteredJobIntegrationStore(t)
	factory := sittingLifecycleJobs(Dependencies{ExecutionEnabled: true})
	require.Equal(t, 5*time.Second, factory.SettleBudget())

	storetest.TestExamSittingScheduledSealing(t, persistence, factory.FinalizeJob, factory.SettleBudget())
}
