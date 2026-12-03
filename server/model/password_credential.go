// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "time"

// PasswordMaximumBytes bounds verification work for credentials issued under any password policy.
const PasswordMaximumBytes = 1024

const PasswordHashMaxLength = 1024

// IsValidPasswordHash reports whether value is a non-empty encoded password
// hash within the storage bound.
func IsValidPasswordHash(value string) bool {
	return len(value) > 0 && len(value) <= PasswordHashMaxLength
}

// PasswordCredential holds only a password hasher's encoded output; never
// assign a plaintext password to it. It is kept apart from User so
// external-only accounts work and password material never appears in user
// serialization. PasswordHash is never in JSON.
type PasswordCredential struct {
	ID         PasswordCredentialID
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ArchivedAt OptionalTime
	UserID     UserID
	// Revision advances when the password is replaced, not on a work-factor
	// rehash; with ID it invalidates proof from a superseded password.
	Revision          int64
	PasswordHash      string `json:"-"`
	PasswordChangedAt time.Time
}

// PrepareCreate stamps the ID and creation time at revision 1 and defaults
// PasswordChangedAt to it; it does nothing on nil.
func (pc *PasswordCredential) PrepareCreate(id PasswordCredentialID, at time.Time) {
	if pc == nil {
		return
	}
	pc.ID = id
	pc.Revision = 1
	at = TimeUTC(at)
	pc.CreatedAt = at
	pc.UpdatedAt = at
	pc.ArchivedAt = OptionalTime{}
	if pc.PasswordChangedAt.IsZero() {
		pc.PasswordChangedAt = at
	} else {
		pc.PasswordChangedAt = TimeUTC(pc.PasswordChangedAt)
	}
}

// PrepareUpdate stamps the update time; Revision is changed only on password
// replacement.
func (pc *PasswordCredential) PrepareUpdate(at time.Time) {
	if pc == nil {
		return
	}
	pc.UpdatedAt = TimeUTC(at)
}

// Validate checks the credential's fields, for new and stored values alike.
func (pc *PasswordCredential) Validate() error {
	const where = "PasswordCredential.Validate"
	if pc == nil {
		return invalidModelError(where, "password_credential", "value", "is required", "")
	}
	if !pc.ID.IsValid() {
		return invalidModelError(where, "password_credential", "id", "must be a valid identifier", "")
	}

	details := "id=" + pc.ID.String()
	if pc.CreatedAt.IsZero() || pc.UpdatedAt.IsZero() {
		return invalidModelError(where, "password_credential", "created_at", "must be set", details)
	}
	if pc.UpdatedAt.Before(pc.CreatedAt) {
		return invalidModelError(where, "password_credential", "updated_at", "must not precede created_at", details)
	}
	if !pc.UserID.IsValid() {
		return invalidModelError(where, "password_credential", "user_id", "must be a valid identifier", details)
	}
	if pc.Revision < 1 {
		return invalidModelError(where, "password_credential", "revision", "must be positive", details)
	}
	if !IsValidPasswordHash(pc.PasswordHash) {
		return invalidModelError(where, "password_credential", "password_hash", "has an invalid length", details)
	}

	if pc.PasswordChangedAt.IsZero() || pc.PasswordChangedAt.Before(pc.CreatedAt) {
		return invalidModelError(
			where,
			"password_credential",
			"password_changed_at",
			"must not precede create_at",
			details,
		)
	}

	if pc.ArchivedAt.Valid && pc.ArchivedAt.Time.Before(pc.CreatedAt) {
		return invalidModelError(where, "password_credential", "archived_at", "must not precede created_at", details)
	}

	return nil
}

// Auditable returns the fields safe to audit; the hash is never included.
func (pc *PasswordCredential) Auditable() map[string]any {
	if pc == nil {
		return map[string]any{}
	}
	return map[string]any{
		"id":                  pc.ID.String(),
		"created_at":          MillisFromTime(pc.CreatedAt),
		"updated_at":          MillisFromTime(pc.UpdatedAt),
		"archived_at":         pc.ArchivedAt.Millis(),
		"user_id":             pc.UserID.String(),
		"password_changed_at": MillisFromTime(pc.PasswordChangedAt),
	}
}

var _ Auditable = (*PasswordCredential)(nil)
