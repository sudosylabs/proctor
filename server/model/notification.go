// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"encoding/json"
	"maps"
	"strings"
	"time"
	"unicode"
)

// NotificationKind names one kind of news in a user's inbox, from a closed set.
type NotificationKind string

const (
	NotificationExamSittingHelpWaiting    NotificationKind = "exam_sitting.help_waiting"
	NotificationExamSittingNeedsAttention NotificationKind = "exam_sitting.needs_attention"
	NotificationExamSittingClosed         NotificationKind = "exam_sitting.closed"
	NotificationJobFailed                 NotificationKind = "job.failed"
	NotificationImportFailed              NotificationKind = "onboarding_import.failed"
	NotificationImportCompletedWithErrors NotificationKind = "onboarding_import.completed_with_errors"
	NotificationDesktopReleaseRevoked     NotificationKind = "desktop_release.revoked"
	NotificationMailDeliveryFailing       NotificationKind = "mail.delivery_failing"
	NotificationExecutionHostUnreachable  NotificationKind = "execution_host.unreachable"
	NotificationDesktopRegistered         NotificationKind = "account.desktop_registered"
	NotificationSessionEnded              NotificationKind = "account.session_ended"
	NotificationRoleChanged               NotificationKind = "account.role_changed"
	NotificationTokenExpiring             NotificationKind = "account.token_expiring"
)

// MailDeliveryFailingGroup is the one open group for failing mail; the mail
// store reads it to tell a recovery worth reporting from ordinary mail.
const MailDeliveryFailingGroup = "mail:delivery_failing"

// NotificationSeverity says how much a notification asks of its reader.
type NotificationSeverity string

const (
	NotificationInfo      NotificationSeverity = "info"
	NotificationAttention NotificationSeverity = "attention"
	NotificationFailure   NotificationSeverity = "failure"
)

// NotificationSubjectType names what a client opens for a notification. It is
// a client mapping, not an authorization resource.
type NotificationSubjectType string

const (
	NotificationSubjectExamSitting                NotificationSubjectType = "exam_sitting"
	NotificationSubjectJob                        NotificationSubjectType = "job"
	NotificationSubjectOnboardingImport           NotificationSubjectType = "onboarding_import"
	NotificationSubjectDesktopCompatibilityPolicy NotificationSubjectType = "desktop_compatibility_policy"
	NotificationSubjectMailDeliveries             NotificationSubjectType = "mail_deliveries"
	NotificationSubjectExecutionHost              NotificationSubjectType = "execution_host"
	NotificationSubjectDesktopRegistration        NotificationSubjectType = "desktop_registration"
	NotificationSubjectSession                    NotificationSubjectType = "session"
	NotificationSubjectRoleBinding                NotificationSubjectType = "role_binding"
	NotificationSubjectPersonalAccessToken        NotificationSubjectType = "personal_access_token"
)

type notificationKindDefinition struct {
	severity NotificationSeverity
	subject  NotificationSubjectType
}

// Each kind has one severity and one subject type, so a client can rely on
// both and a producer cannot mix them up.
var notificationKinds = map[NotificationKind]notificationKindDefinition{
	NotificationExamSittingHelpWaiting:    {NotificationAttention, NotificationSubjectExamSitting},
	NotificationExamSittingNeedsAttention: {NotificationAttention, NotificationSubjectExamSitting},
	NotificationExamSittingClosed:         {NotificationInfo, NotificationSubjectExamSitting},
	NotificationJobFailed:                 {NotificationFailure, NotificationSubjectJob},
	NotificationImportFailed:              {NotificationFailure, NotificationSubjectOnboardingImport},
	NotificationImportCompletedWithErrors: {NotificationAttention, NotificationSubjectOnboardingImport},
	NotificationDesktopReleaseRevoked:     {NotificationAttention, NotificationSubjectDesktopCompatibilityPolicy},
	NotificationMailDeliveryFailing:       {NotificationFailure, NotificationSubjectMailDeliveries},
	NotificationExecutionHostUnreachable:  {NotificationFailure, NotificationSubjectExecutionHost},
	NotificationDesktopRegistered:         {NotificationAttention, NotificationSubjectDesktopRegistration},
	NotificationSessionEnded:              {NotificationAttention, NotificationSubjectSession},
	NotificationRoleChanged:               {NotificationInfo, NotificationSubjectRoleBinding},
	NotificationTokenExpiring:             {NotificationAttention, NotificationSubjectPersonalAccessToken},
}

// NotificationKinds returns every kind, for catalogs and the API contract.
func NotificationKinds() []NotificationKind {
	kinds := make([]NotificationKind, 0, len(notificationKinds))
	for kind := range notificationKinds {
		kinds = append(kinds, kind)
	}
	return kinds
}

// IsValid reports whether k is a known kind.
func (k NotificationKind) IsValid() bool { _, ok := notificationKinds[k]; return ok }

// Severity is the kind's fixed severity.
func (k NotificationKind) Severity() NotificationSeverity { return notificationKinds[k].severity }

// Subject is the kind's fixed subject type.
func (k NotificationKind) Subject() NotificationSubjectType { return notificationKinds[k].subject }

const (
	// NotificationGroupKeyMaxLength bounds a group key, which names the news
	// it collapses, such as "exam_sitting:<id>:help".
	NotificationGroupKeyMaxLength = 200
	// NotificationParamsMaxCount and NotificationParamValueMaxLength bound
	// params, which hold IDs, counts, times and host names only.
	NotificationParamsMaxCount      = 8
	NotificationParamValueMaxLength = 128
	// NotificationInboxMaximum is how many undismissed items one inbox keeps;
	// beyond it the oldest are dismissed.
	NotificationInboxMaximum = 500
)

// Notification is one piece of news. It stores no text: the title and body
// are rendered for each reader from the kind and params, in their language.
// Params never hold a person's name, an email address or free text.
type Notification struct {
	ID         NotificationID
	Kind       NotificationKind
	GroupKey   string
	SubjectID  string
	Params     map[string]string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ResolvedAt OptionalTime
}

// Validate checks a notification before it is stored.
func (n *Notification) Validate() error {
	invalid := func(field, reason string) error {
		return invalidModelError("Notification.Validate", "notification", field, reason, "")
	}
	switch {
	case n == nil:
		return invalid("", "is missing")
	case !n.ID.IsValid():
		return invalid("id", "is invalid")
	case !n.Kind.IsValid():
		return invalid("kind", "is unknown")
	case !validNotificationKey(n.GroupKey, NotificationGroupKeyMaxLength):
		return invalid("group_key", "is invalid")
	case !validNotificationKey(n.SubjectID, NotificationGroupKeyMaxLength):
		return invalid("subject_id", "is invalid")
	case len(n.Params) > NotificationParamsMaxCount:
		return invalid("params", "has too many values")
	case n.CreatedAt.IsZero() || n.UpdatedAt.Before(n.CreatedAt):
		return invalid("updated_at", "is before created_at")
	case n.ResolvedAt.Valid && n.ResolvedAt.Time.Before(n.CreatedAt):
		return invalid("resolved_at", "is before created_at")
	}
	for name, value := range n.Params {
		if !validNotificationParamName(name) || !validNotificationKey(value, NotificationParamValueMaxLength) {
			return invalid("params", "holds an invalid value")
		}
	}
	return nil
}

// ParamsJSON is the stored form of Params, always an object.
func (n *Notification) ParamsJSON() ([]byte, error) {
	if n.Params == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(n.Params)
}

// Clone returns a copy that shares nothing with n.
func (n *Notification) Clone() *Notification {
	if n == nil {
		return nil
	}
	clone := *n
	clone.Params = maps.Clone(n.Params)
	return &clone
}

// validNotificationKey allows printable single-line text with no spaces at
// either end; keys and values are machine identifiers, not prose.
func validNotificationKey(value string, maximum int) bool {
	if value == "" || len(value) > maximum || strings.TrimSpace(value) != value {
		return false
	}
	return !strings.ContainsFunc(value, unicode.IsControl)
}

func validNotificationParamName(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}
	for i, r := range name {
		if !(r >= 'a' && r <= 'z' || r == '_' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
