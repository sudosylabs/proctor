// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package jobs

import "context"

// recordBatchItemFailure counts an item the job can leave for a future sweep.
// Cancellation leaves the item and its cursor to the next owner of this job.
func recordBatchItemFailure(ctx context.Context, failures *int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	*failures++
	return nil
}
