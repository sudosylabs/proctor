// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket

import "github.com/sudosylabs/proctor/server/localization"

const localizationOrigin = "websocket"

const maximumCloseReasonBytes = 123

type localizedMessage struct {
	id       string
	fallback string
}

type websocketErrorPresentation string

const (
	websocketErrorActionUnknown       websocketErrorPresentation = "action_unknown"
	websocketErrorRequestInvalid      websocketErrorPresentation = "request_invalid"
	websocketErrorRateLimited         websocketErrorPresentation = "rate_limited"
	websocketErrorCommandDenied       websocketErrorPresentation = "command_denied"
	websocketErrorSubscriptionDenied  websocketErrorPresentation = "subscription_denied"
	websocketErrorSubscriptionFailed  websocketErrorPresentation = "subscription_failed"
	websocketErrorSubscriptionInvalid websocketErrorPresentation = "subscription_invalid"
	websocketErrorSubscriptionLimit   websocketErrorPresentation = "subscription_limit"
)

var websocketErrorMessages = map[websocketErrorPresentation]localizedMessage{
	websocketErrorActionUnknown:       {id: "websocket.error.action.unknown", fallback: "Unknown WebSocket action."},
	websocketErrorRequestInvalid:      {id: "websocket.error.request.invalid", fallback: "Invalid WebSocket request."},
	websocketErrorRateLimited:         {id: "websocket.error.rate_limited", fallback: "Too many WebSocket requests. Retry shortly."},
	websocketErrorCommandDenied:       {id: "websocket.error.command.denied", fallback: "WebSocket command denied."},
	websocketErrorSubscriptionDenied:  {id: "websocket.error.subscription.denied", fallback: "WebSocket subscription denied."},
	websocketErrorSubscriptionFailed:  {id: "websocket.error.subscription.failed", fallback: "WebSocket subscription failed."},
	websocketErrorSubscriptionInvalid: {id: "websocket.error.subscription.invalid", fallback: "Invalid subscription."},
	websocketErrorSubscriptionLimit:   {id: "websocket.error.subscription.limit", fallback: "WebSocket subscription limit reached."},
}

var websocketCloseMessages = map[string]localizedMessage{
	"authorization_changed": {id: "websocket.close.authorization_changed", fallback: "authorization changed"},
	"backpressure":          {id: "websocket.close.backpressure", fallback: "client is too slow"},
	"connection_closed":     {id: "websocket.close.connection_closed", fallback: "connection closed"},
	"connection_limit":      {id: "websocket.close.connection_limit", fallback: "connection limit reached"},
	"rate_limited":          {id: "websocket.close.rate_limited", fallback: "too many requests"},
	"server_shutdown":       {id: "websocket.close.server_shutdown", fallback: "server shutting down"},
	"session_revoked":       {id: "websocket.close.session_revoked", fallback: "session no longer valid"},
}

// LocalizationDefinitions returns all WebSocket response and close prose. The
// protocol codes remain stable and locale independent.
func LocalizationDefinitions() []localization.Definition {
	definitions := make([]localization.Definition, 0, len(websocketErrorMessages)+len(websocketCloseMessages))
	for _, message := range websocketErrorMessages {
		definitions = append(definitions, localization.Definition{ID: message.id, Origin: localizationOrigin})
	}
	for _, message := range websocketCloseMessages {
		definitions = append(definitions, localization.Definition{ID: message.id, Origin: localizationOrigin})
	}
	return definitions
}

func websocketErrorMessage(presentation websocketErrorPresentation) localizedMessage {
	return websocketErrorMessages[presentation]
}

func localizedText(localizer *localization.Localizer, locale string, message localizedMessage) string {
	if localizer != nil && message.id != "" {
		if translated, err := localizer.Translate(locale, message.id, nil); err == nil {
			return translated
		}
	}
	return message.fallback
}

func localizedCloseReason(localizer *localization.Localizer, locale string, message localizedMessage) string {
	return boundedCloseReason(localizedText(localizer, locale, message), message.fallback)
}

func boundedCloseReason(translated, fallback string) string {
	if len(translated) <= maximumCloseReasonBytes {
		return translated
	}
	return fallback
}
