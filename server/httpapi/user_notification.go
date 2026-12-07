// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/sudosylabs/proctor/server/app/notification"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/model"
)

type notificationSubjectResponse struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type notificationParamsResponse struct {
	Count          *int64 `json:"count,omitempty"`
	Host           string `json:"host,omitempty"`
	RoleID         string `json:"role_id,omitempty"`
	Change         string `json:"change,omitempty"`
	EndedBy        string `json:"ended_by,omitempty"`
	MailDeliveryID string `json:"mail_delivery_id,omitempty"`
}

type notificationResponse struct {
	ID          string                       `json:"id"`
	Kind        string                       `json:"kind"`
	Severity    string                       `json:"severity"`
	Title       string                       `json:"title"`
	Body        string                       `json:"body"`
	Params      notificationParamsResponse   `json:"params"`
	Subject     *notificationSubjectResponse `json:"subject,omitempty"`
	CreatedAt   string                       `json:"created_at"`
	UpdatedAt   string                       `json:"updated_at"`
	ReadAt      *string                      `json:"read_at,omitempty"`
	DismissedAt *string                      `json:"dismissed_at,omitempty"`
	ResolvedAt  *string                      `json:"resolved_at,omitempty"`
}

type notificationInboxResponse struct {
	Items       []notificationResponse `json:"items"`
	UnreadCount int                    `json:"unread_count"`
	SyncCursor  int64                  `json:"sync_cursor"`
	NextCursor  string                 `json:"next_cursor,omitempty"`
}

type notificationChangesResponse struct {
	Items      []notificationResponse `json:"items"`
	SyncCursor int64                  `json:"sync_cursor"`
	NextCursor string                 `json:"next_cursor,omitempty"`
}

type notificationInboxStateResponse struct {
	UnreadCount int   `json:"unread_count"`
	SyncCursor  int64 `json:"sync_cursor"`
}

type notificationReadAllRequest struct {
	UpTo int64 `json:"up_to"`
}

type notificationInboxCursor struct {
	UpdatedAt string `json:"updated_at"`
	ID        string `json:"id"`
}

func notificationInboxCursorSpec() route.CursorSpec[notificationInboxCursor] {
	return route.CursorSpec[notificationInboxCursor]{
		Label:                "notifications",
		MaximumEncodedLength: 256,
		Members:              []string{"updated_at", "id"},
		Validate: func(c notificationInboxCursor) error {
			if _, err := model.ParseRFC3339(c.UpdatedAt); err != nil || !model.NotificationID(c.ID).IsValid() {
				return errors.New("invalid notification cursor")
			}
			return nil
		},
	}
}

type notificationHandlers struct {
	inbox *notification.Service
}

func notificationResource(inbox *notification.Service) route.Resource {
	h := notificationHandlers{inbox: inbox}
	const item = "/users/me/notifications/{notification_id}"
	readErrors := []string{"request.invalid", "notification.unavailable"}
	writeErrors := []string{"request.invalid", "resource.not_found", "notification.unavailable"}
	return route.NewResource("notifications",
		route.Endpoint{
			Method: http.MethodGet,
			Path:   "/users/me/notifications",
			Auth:   route.AuthPrincipalRequired,
			Errors: readErrors,
			Handle: h.list,
		},
		route.Endpoint{
			Method: http.MethodGet,
			Path:   "/users/me/notifications/changes",
			Auth:   route.AuthPrincipalRequired,
			Errors: readErrors,
			Handle: h.changes,
		},
		route.Endpoint{
			Method: http.MethodPost,
			Path:   "/users/me/notifications/read",
			Auth:   route.AuthPrincipalRequired,
			Errors: readErrors,
			Handle: h.readAll,
		},
		route.Endpoint{
			Method: http.MethodPost,
			Path:   item + "/read",
			Auth:   route.AuthPrincipalRequired,
			Errors: writeErrors,
			Handle: h.read,
		},
		route.Endpoint{
			Method: http.MethodPost,
			Path:   item + "/dismiss",
			Auth:   route.AuthPrincipalRequired,
			Errors: writeErrors,
			Handle: h.dismiss,
		},
	)
}

func (h notificationHandlers) list(request route.Request) (route.Result, error) {
	page, err := request.Page()
	if err != nil {
		return route.Result{}, err
	}
	if err = onlyQuery(request, "limit", "cursor"); err != nil {
		return route.Result{}, err
	}
	var after *notification.InboxCursor
	if page.Cursor != "" {
		cursor, cursorErr := route.DecodeCursor(page.Cursor, notificationInboxCursorSpec())
		if cursorErr != nil {
			return route.Result{}, route.InvalidRequest(cursorErr)
		}
		updatedAt, _ := model.ParseRFC3339(cursor.UpdatedAt)
		after = &notification.InboxCursor{UpdatedAt: updatedAt, ID: model.NotificationID(cursor.ID)}
	}

	inbox, err := h.inbox.Inbox(request.Context, request.Invocation(), after, page.Limit)
	if err != nil {
		return route.Result{}, err
	}
	response := notificationInboxResponse{
		Items:       notificationResponses(request, inbox.Items),
		UnreadCount: inbox.Unread,
		SyncCursor:  inbox.SyncCursor,
	}
	if inbox.Next != nil {
		response.NextCursor, err = route.EncodeCursor(notificationInboxCursor{
			UpdatedAt: model.FormatRFC3339(inbox.Next.UpdatedAt), ID: inbox.Next.ID.String(),
		}, notificationInboxCursorSpec())
		if err != nil {
			return route.Result{}, route.ErrUnpresentable
		}
	}
	return route.JSON(http.StatusOK, response).WithHeaders(privateNoStoreHeaders()), nil
}

func (h notificationHandlers) changes(request route.Request) (route.Result, error) {
	page, err := request.Page()
	if err != nil {
		return route.Result{}, err
	}
	if err = onlyQuery(request, "limit", "cursor"); err != nil {
		return route.Result{}, err
	}
	// The cursor is a sync cursor in decimal; without one, every change is read.
	var after int64
	if page.Cursor != "" {
		after, err = strconv.ParseInt(page.Cursor, 10, 64)
		if err != nil || after < 0 {
			return route.Result{}, route.InvalidRequest(errors.New("cursor must be a sync cursor"))
		}
	}

	changes, err := h.inbox.Changes(request.Context, request.Invocation(), after, page.Limit)
	if err != nil {
		return route.Result{}, err
	}
	response := notificationChangesResponse{
		Items:      notificationResponses(request, changes.Items),
		SyncCursor: changes.SyncCursor,
	}
	if changes.HasMore {
		response.NextCursor = strconv.FormatInt(changes.SyncCursor, 10)
	}
	return route.JSON(http.StatusOK, response).WithHeaders(privateNoStoreHeaders()), nil
}

func (h notificationHandlers) readAll(request route.Request) (route.Result, error) {
	var body notificationReadAllRequest
	if err := request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	state, err := h.inbox.MarkAllRead(request.Context, request.Invocation(), body.UpTo)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, notificationInboxStateResponse{
		UnreadCount: state.Unread, SyncCursor: state.SyncCursor,
	}).WithHeaders(privateNoStoreHeaders()), nil
}

func (h notificationHandlers) read(request route.Request) (route.Result, error) {
	id, err := route.PathID[model.NotificationID](request, "notification_id")
	if err != nil {
		return route.Result{}, err
	}
	item, err := h.inbox.MarkRead(request.Context, request.Invocation(), id)
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, notificationResponseFrom(request, item)).WithHeaders(privateNoStoreHeaders()), nil
}

func (h notificationHandlers) dismiss(request route.Request) (route.Result, error) {
	id, err := route.PathID[model.NotificationID](request, "notification_id")
	if err != nil {
		return route.Result{}, err
	}
	if err = h.inbox.Dismiss(request.Context, request.Invocation(), id); err != nil {
		return route.Result{}, err
	}
	return route.NoContent(), nil
}

// onlyQuery rejects a parameter the operation doesn't read, so a typo is not
// silently ignored.
func onlyQuery(request route.Request, allowed ...string) error {
	for name, values := range request.HTTP.URL.Query() {
		known := false
		for _, candidate := range allowed {
			known = known || candidate == name
		}
		if !known || len(values) != 1 {
			return route.InvalidRequest(errors.New("unknown or repeated query parameter " + name))
		}
	}
	return nil
}

func notificationResponses(request route.Request, items []notification.Item) []notificationResponse {
	responses := make([]notificationResponse, 0, len(items))
	for i := range items {
		responses = append(responses, notificationResponseFrom(request, &items[i]))
	}
	return responses
}

func notificationResponseFrom(request route.Request, item *notification.Item) notificationResponse {
	n := item.Notification
	message := item.Message
	response := notificationResponse{
		ID:       n.ID.String(),
		Kind:     string(n.Kind),
		Severity: string(n.Kind.Severity()),
		Title:    route.TranslateRequest(request.HTTP, localization.Request{ID: message.TitleID}, string(n.Kind)),
		Body: route.TranslateRequest(request.HTTP, localization.Request{
			ID: message.BodyID, TemplateData: message.Values, PluralCount: message.Count,
		}, ""),
		CreatedAt:   model.FormatRFC3339(n.CreatedAt),
		UpdatedAt:   model.FormatRFC3339(n.UpdatedAt),
		ReadAt:      retentionOptionalTime(item.ReadAt),
		DismissedAt: retentionOptionalTime(item.DismissedAt),
		ResolvedAt:  retentionOptionalTime(n.ResolvedAt),
	}
	params := item.Params()
	response.Params = notificationParamsResponse{
		Count: params.Count, Host: params.Host, RoleID: params.RoleID,
		Change: params.Change, EndedBy: params.EndedBy, MailDeliveryID: params.MailDeliveryID,
	}
	if !item.Hidden {
		response.Subject = &notificationSubjectResponse{Type: string(n.Kind.Subject()), ID: n.SubjectID}
	}
	return response
}
