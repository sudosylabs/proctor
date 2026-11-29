// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sudosylabs/proctor/server/model"
)

type examCountsChangedData struct {
	SchemaVersion int    `json:"schema_version"`
	ExamID        string `json:"exam_id"`
}

// NewExamCountsChangedEvent tells an exam's viewers to refetch its catalogue
// counts. It carries no count.
func NewExamCountsChangedEvent(examID model.ExamID) (Event, error) {
	if !examID.IsValid() {
		return Event{}, errors.New("Exam counts event requires a valid Exam identity")
	}
	data, err := json.Marshal(examCountsChangedData{SchemaVersion: 1, ExamID: examID.String()})
	if err != nil {
		return Event{}, fmt.Errorf("encode Exam counts event: %w", err)
	}
	return Event{
		Name:     examCountsChangedMessage.name,
		Action:   model.ActionExamView,
		Resource: model.Resource{Type: model.ResourceExam, ID: examID.String()},
		Data:     data,
	}, nil
}
