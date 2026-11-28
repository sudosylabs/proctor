// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/transport/attemptws"
)

const (
	systemAdministratorRoleNameID        = "authorization.role.system_admin.name"
	systemAdministratorRoleDescriptionID = "authorization.role.system_admin.description"
)

const localizationOrigin = "httpapi"

// LocalizationDefinitions returns the closed set of messages owned by the
// HTTP presentation boundary: the routing kernel's Problem Details prose,
// then the messages resources present.
func LocalizationDefinitions() []localization.Definition {
	definitions := append(route.LocalizationDefinitions(), resourceLocalizationDefinitions()...)
	// These messages are presented after the realtime upgrade and on binary preview.
	definitions = append(definitions, attemptws.LocalizationDefinitions()...)
	return append(definitions, localization.Definition{ID: "websocket.error.exam_attempt.preview_connection_ended", Origin: "websocket"})
}

// resourceLocalizationDefinitions are the messages resources present: session
// revocation reasons, personal access token scope titles and descriptions, the
// system administrator role, and audit summaries.
func resourceLocalizationDefinitions() []localization.Definition {
	definitions := make([]localization.Definition, 0, len(model.AllSessionRevocationReasons())+
		len(model.PersonalAccessTokenActions())*2+2)
	for _, reason := range model.AllSessionRevocationReasons() {
		definitions = append(definitions, localization.Definition{
			ID:     sessionRevocationLocalizationID(reason),
			Origin: localizationOrigin,
		})
	}
	for _, action := range model.GrantableActions() {
		definitions = append(definitions,
			localization.Definition{ID: accessActionTitleLocalizationID(action), Origin: localizationOrigin},
			localization.Definition{ID: accessActionDescriptionLocalizationID(action), Origin: localizationOrigin},
		)
	}
	for _, area := range model.ActionAreas() {
		definitions = append(definitions, localization.Definition{ID: accessAreaTitleLocalizationID(area), Origin: localizationOrigin})
	}
	definitions = append(definitions,
		localization.Definition{ID: systemAdministratorRoleNameID, Origin: localizationOrigin},
		localization.Definition{ID: systemAdministratorRoleDescriptionID, Origin: localizationOrigin},
	)
	for _, reason := range store.ExamPublicationProblemReasons() {
		definitions = append(definitions, localization.Definition{ID: examDraftProblemLocalizationID(reason), Origin: localizationOrigin})
	}
	definitions = append(definitions, accessPolicyLocalizationDefinitions()...)
	definitions = append(definitions, integrityFlagSummaryLocalizationDefinitions()...)
	return append(definitions, auditSummaryLocalizationDefinitions()...)
}

func sessionRevocationLocalizationID(reason model.SessionRevocationReason) string {
	return "session.revocation." + string(reason)
}

// accessActionTitleLocalizationID names the short title of a grantable
// action, shown in the role editor and as a personal access token scope.
func accessActionTitleLocalizationID(action model.Action) string {
	return "access.action." + string(action) + ".title"
}

// accessActionDescriptionLocalizationID names the one-sentence explanation of
// a grantable action.
func accessActionDescriptionLocalizationID(action model.Action) string {
	return "access.action." + string(action) + ".description"
}

// accessAreaTitleLocalizationID names a group of actions in the role editor.
func accessAreaTitleLocalizationID(area model.ActionArea) string {
	return "access.area." + string(area) + ".title"
}
