// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package browseractivity checks the browser receipts shared by live and historical delivery.
package browseractivity

import "github.com/sudosylabs/proctor/server/model"

// ValidAcknowledgement checks receipts against the submitted batch.
func ValidAcknowledgement(
	value *model.BrowserActivityAcknowledgement,
	sourceID model.BrowserSourceSessionID,
	events []model.BrowserActivityEvent,
) bool {
	if value == nil ||
		value.SourceSessionID != sourceID ||
		!value.ExamID.IsValid() ||
		!value.SittingID.IsValid() ||
		value.HighestContiguous < 0 ||
		value.HighestSeen < value.HighestContiguous ||
		value.ServerTime.IsZero() ||
		len(value.MissingRanges) > model.BrowserActivityMaximumMissingRanges {
		return false
	}

	progress := model.BrowserDeliveryProgress{
		HighestContiguous:      value.HighestContiguous,
		SettledThrough:         value.SettledThrough,
		HighestSeen:            value.HighestSeen,
		AllocatedThrough:       value.AllocatedThrough,
		TerminalMissingThrough: value.TerminalMissingThrough,
		MissingRanges:          []model.SequenceRange{},
		MissingRangesTruncated: value.MissingRangesTruncated,
	}
	for _, missing := range value.MissingRanges {
		progress.MissingRanges = append(progress.MissingRanges, model.SequenceRange(missing))
	}

	if progress.Validate() != nil || len(value.Receipts) != len(events) {
		return false
	}

	for i, receipt := range value.Receipts {
		digest, err := events[i].Fingerprint()
		if err != nil ||
			receipt.Validate() != nil ||
			receipt.Sequence != events[i].Sequence ||
			receipt.EventDigest != digest ||
			receipt.ReceivedAt.After(value.ServerTime) {
			return false
		}
	}

	return true
}
