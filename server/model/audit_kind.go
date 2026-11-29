// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

// AuditKind says whether an audit action records looking at something or
// changing something, so an audit reader can ask for changes only.
type AuditKind string

// A read only looks, including an export that copies records out. A change
// mutates state, authenticates someone, issues or revokes a credential, or
// sends mail.
const (
	AuditKindRead   AuditKind = "read"
	AuditKindChange AuditKind = "change"
)

// IsValid reports whether k is AuditKindRead or AuditKindChange.
func (k AuditKind) IsValid() bool {
	return k == AuditKindRead || k == AuditKindChange
}

// AuditActionKind classifies one audit action; false means it is not an audit
// action.
func AuditActionKind(action string) (AuditKind, bool) {
	definition, known := actionDefinitions[Action(action)]
	return definition.AuditKind, known
}

// AuditActionsOfKind returns, in stable order, every audit action of kind;
// an unknown kind has none.
func AuditActionsOfKind(kind AuditKind) []string {
	var actions []string
	for _, action := range AuditActions() {
		if actionKind, known := AuditActionKind(action); known && actionKind == kind {
			actions = append(actions, action)
		}
	}
	return actions
}
