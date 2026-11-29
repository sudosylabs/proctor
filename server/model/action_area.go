// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"sort"
	"strings"
)

// ActionArea groups the actions a role editor shows together.
type ActionArea string

const (
	ActionAreaExams       ActionArea = "exams"
	ActionAreaSittings    ActionArea = "sittings"
	ActionAreaSubmissions ActionArea = "submissions"
	ActionAreaRecords     ActionArea = "records"
	ActionAreaPeople      ActionArea = "people"
	ActionAreaStructure   ActionArea = "structure"
	ActionAreaAccess      ActionArea = "access"
	ActionAreaOperations  ActionArea = "operations"
)

// ActionAreas lists the areas in the order a role editor shows them.
func ActionAreas() []ActionArea {
	return []ActionArea{
		ActionAreaExams, ActionAreaSittings, ActionAreaSubmissions, ActionAreaRecords,
		ActionAreaPeople, ActionAreaStructure, ActionAreaAccess, ActionAreaOperations,
	}
}

const overrideSuffix = ".override"

// OverriddenAction returns the action an override action widens, and false
// for an action that overrides nothing.
func OverriddenAction(action Action) (Action, bool) {
	base, ok := strings.CutSuffix(string(action), overrideSuffix)
	if !ok {
		return "", false
	}
	return Action(base), true
}

// AreaForAction returns the area of a role-grantable action.
func AreaForAction(action Action) (ActionArea, bool) {
	if base, ok := OverriddenAction(action); ok {
		action = base
	}
	definition, ok := DefinitionForAction(action)
	return definition.Area, ok && definition.Area != ""
}

// GrantableActions returns, in stable order, every action a custom role may
// hold.
func GrantableActions() []Action {
	actions := make([]Action, 0, len(actionDefinitions))
	for action := range actionDefinitions {
		if IsGrantableAction(string(action)) {
			actions = append(actions, action)
		}
	}
	sort.Slice(actions, func(i, j int) bool { return actions[i] < actions[j] })
	return actions
}
