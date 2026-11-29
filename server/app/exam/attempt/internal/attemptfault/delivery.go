// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package attemptfault translates failures shared by attempt use cases.
package attemptfault

import (
	"strconv"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
)

// DeliveryMetadataCapacity presents the bounded details of a delivery storage refusal.
func DeliveryMetadataCapacity(capacity *model.DeliveryMetadataCapacity, err error) error {
	return apperror.New("exam.delivery.metadata_capacity").WithFields(map[string]string{
		"control_metadata_bytes":       strconv.FormatInt(capacity.ControlMetadataBytes, 10),
		"control_metadata_limit_bytes": strconv.FormatInt(capacity.ControlMetadataLimitBytes, 10),
		"required_reservation_bytes":   strconv.FormatInt(capacity.RequiredReservationBytes, 10),
		"remaining_reservable_bytes":   strconv.FormatInt(capacity.RemainingReservableBytes, 10),
	}).Wrap(err)
}
