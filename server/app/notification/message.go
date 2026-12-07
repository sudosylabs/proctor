// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"slices"
	"strconv"

	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/model"
)

const localizationOrigin = "notification"

// Param names. Each kind reads only the ones its messageSpec names.
const (
	paramCount     = "count"
	paramHost      = "host"
	paramRoleID    = "role_id"
	paramChange    = "change"
	paramEndedBy   = "ended_by"
	paramDelivery  = "mail_delivery_id"
	changeGranted  = "granted"
	changeEnded    = "ended"
	endedByAdmin   = "administrator"
	endedByAccount = "account"
)

// Params are an item's params with their types, for a client that formats
// its own text. A field a kind doesn't use is zero, and a hidden item has
// none.
type Params struct {
	Count          *int64
	Host           string
	RoleID         string
	Change         string
	EndedBy        string
	MailDeliveryID string
}

// Params returns the item's params with their types.
func (i *Item) Params() Params {
	p := i.Notification.Params
	params := Params{Host: p[paramHost], RoleID: p[paramRoleID], Change: p[paramChange], EndedBy: p[paramEndedBy], MailDeliveryID: p[paramDelivery]}
	// Counts are written from integers, so one that doesn't parse is absent.
	if count, err := strconv.ParseInt(p[paramCount], 10, 64); err == nil {
		params.Count = &count
	}
	return params
}

// Template variables.
const (
	variableCount = "Count"
	variableName  = "Name"
)

// nameSource says where a kind's Name comes from. Names are looked up when the
// item is read, so a renamed exam or role shows its current name and a person's
// name is never stored.
type nameSource int

const (
	noName nameSource = iota
	examTitleName
	roleName
	desktopRegistrationName
	hostParamName
)

type messageSpec struct {
	// counted kinds pick the body's plural form from params[count].
	counted bool
	name    nameSource
	// variantParam selects one of variants as the body; the item is shown as
	// hidden when the param holds anything else.
	variantParam string
	variants     []string
}

var messageSpecs = map[model.NotificationKind]messageSpec{
	model.NotificationExamSittingHelpWaiting:    {counted: true, name: examTitleName},
	model.NotificationExamSittingNeedsAttention: {counted: true, name: examTitleName},
	model.NotificationExamSittingClosed:         {name: examTitleName},
	model.NotificationJobFailed:                 {},
	model.NotificationImportFailed:              {},
	model.NotificationImportCompletedWithErrors: {counted: true},
	model.NotificationDesktopReleaseRevoked:     {counted: true},
	model.NotificationMailDeliveryFailing:       {},
	model.NotificationExecutionHostUnreachable:  {name: hostParamName},
	model.NotificationDesktopRegistered:         {name: desktopRegistrationName},
	model.NotificationSessionEnded:              {variantParam: paramEndedBy, variants: []string{endedByAdmin, endedByAccount}},
	model.NotificationRoleChanged:               {name: roleName, variantParam: paramChange, variants: []string{changeGranted, changeEnded}},
	model.NotificationTokenExpiring:             {},
}

const (
	hiddenTitleID = "notification.hidden.title"
	hiddenBodyID  = "notification.hidden.body"
)

// Message is a notification's title and body as message IDs and values; the
// HTTP layer translates them into the reader's language.
type Message struct {
	TitleID string
	BodyID  string
	Values  map[string]any
	// Count selects the body's plural form; nil when the body has none.
	Count any
}

// hiddenMessage stands in for an item the reader may no longer see. It names
// nothing.
func hiddenMessage() Message {
	return Message{TitleID: hiddenTitleID, BodyID: hiddenBodyID}
}

// render builds the item's message. name is "" when the lookup found nothing,
// which selects the body that names nothing.
func render(n *model.Notification, name string) Message {
	spec, known := messageSpecs[n.Kind]
	if !known {
		return hiddenMessage()
	}
	prefix := "notification." + string(n.Kind)
	message := Message{TitleID: prefix + ".title", BodyID: prefix + ".body", Values: map[string]any{}}
	if spec.variantParam != "" {
		variant := n.Params[spec.variantParam]
		if !slices.Contains(spec.variants, variant) {
			return hiddenMessage()
		}
		message.BodyID += "." + variant
	}
	if spec.counted {
		count, err := strconv.ParseInt(n.Params[paramCount], 10, 64)
		if err != nil || count < 0 {
			return hiddenMessage()
		}
		message.Values[variableCount], message.Count = count, count
	}
	if spec.name != noName {
		if name == "" {
			message.BodyID += ".unnamed"
		} else {
			message.Values[variableName] = name
		}
	}
	return message
}

// LocalizationDefinitions declares every title and body a notification can
// show, so the catalog check catches a missing or mismatched translation.
func LocalizationDefinitions() []localization.Definition {
	definitions := []localization.Definition{
		{ID: hiddenTitleID, Origin: localizationOrigin},
		{ID: hiddenBodyID, Origin: localizationOrigin},
	}
	for _, kind := range model.NotificationKinds() {
		spec := messageSpecs[kind]
		prefix := "notification." + string(kind)
		definitions = append(definitions, localization.Definition{ID: prefix + ".title", Origin: localizationOrigin})
		bodies := []string{prefix + ".body"}
		if spec.variantParam != "" {
			bodies = bodies[:0]
			for _, variant := range spec.variants {
				bodies = append(bodies, prefix+".body."+variant)
			}
		}
		for _, body := range bodies {
			named := []string(nil)
			if spec.name != noName {
				named = append(named, variableName)
			}
			definitions = append(definitions, bodyDefinition(body, spec.counted, named))
			if spec.name != noName && spec.name != hostParamName {
				definitions = append(definitions, bodyDefinition(body+".unnamed", spec.counted, nil))
			}
		}
	}
	slices.SortFunc(definitions, func(a, b localization.Definition) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	return definitions
}

func bodyDefinition(id string, counted bool, variables []string) localization.Definition {
	definition := localization.Definition{ID: id, Origin: localizationOrigin, Variables: variables}
	if counted {
		definition.Variables = append([]string{variableCount}, variables...)
		definition.PluralVariable = variableCount
	}
	slices.Sort(definition.Variables)
	return definition
}
