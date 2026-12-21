// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	DesktopRegistrationDisplayNameMaxRunes = 128
	DPoPKeyThumbprintLength                = 43
)

var rawBase64URL = base64.RawURLEncoding

// DesktopPublicJWK is the one public-key shape the desktop protocol accepts.
// It has no private JWK members on purpose.
type DesktopPublicJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// Validate restricts Desktop proof keys to ES256 on the P-256 curve.
func (j DesktopPublicJWK) Validate() error {
	if j.Kty != "EC" || j.Crv != "P-256" {
		return invalidModelError("DesktopPublicJWK.Validate", "desktop_public_jwk", "", "desktop public JWK must use EC P-256", "")
	}
	x, err := decodeP256Coordinate(j.X)
	if err != nil {
		return invalidModelError("DesktopPublicJWK.Validate", "desktop_public_jwk", "", "desktop public JWK x coordinate is invalid", "")
	}
	y, err := decodeP256Coordinate(j.Y)
	if err != nil {
		return invalidModelError("DesktopPublicJWK.Validate", "desktop_public_jwk", "", "desktop public JWK y coordinate is invalid", "")
	}
	if _, err = ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressedP256Point(x, y)); err != nil {
		return invalidModelError("DesktopPublicJWK.Validate", "desktop_public_jwk", "", "desktop public JWK point is not on P-256", "")
	}
	return nil
}

// PublicKey returns the ES256 verification key, failing if the JWK is invalid.
func (j DesktopPublicJWK) PublicKey() (*ecdsa.PublicKey, error) {
	if err := j.Validate(); err != nil {
		return nil, err
	}
	x, _ := decodeP256Coordinate(j.X)
	y, _ := decodeP256Coordinate(j.Y)
	return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressedP256Point(x, y))
}

// uncompressedP256Point encodes a point as SEC 1 uncompressed bytes: 0x04,
// then x and y as 32 big-endian bytes each.
func uncompressedP256Point(x, y *big.Int) []byte {
	point := append([]byte{4}, x.FillBytes(make([]byte, 32))...)
	return append(point, y.FillBytes(make([]byte, 32))...)
}

// DesktopSignatureLength is the base64url length of a raw ES256 signature,
// the 64 bytes of r and s.
const DesktopSignatureLength = 86

// VerifySignature reports whether signature, a raw ES256 signature (r then
// s, 32 bytes each) in unpadded base64url as JWS spells it, signs message
// with this key.
func (j DesktopPublicJWK) VerifySignature(message []byte, signature string) bool {
	key, err := j.PublicKey()
	if err != nil || len(signature) != DesktopSignatureLength {
		return false
	}
	// Strict decoding refuses a final character whose unused bits are set,
	// so each signature has exactly one spelling.
	raw, err := rawBase64URL.Strict().DecodeString(signature)
	if err != nil || len(raw) != 64 {
		return false
	}
	digest := sha256.Sum256(message)
	return ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:]))
}

// Thumbprint returns the RFC 7638 SHA-256 JWK thumbprint. The member order is
// the required lexicographic order for an EC key: crv, kty, x, y.
func (j DesktopPublicJWK) Thumbprint() (string, error) {
	if err := j.Validate(); err != nil {
		return "", err
	}
	canonical, err := json.Marshal(struct {
		Crv string `json:"crv"`
		Kty string `json:"kty"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}{Crv: j.Crv, Kty: j.Kty, X: j.X, Y: j.Y})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return rawBase64URL.EncodeToString(digest[:]), nil
}

func decodeP256Coordinate(value string) (*big.Int, error) {
	decoded, err := rawBase64URL.DecodeString(value)
	if err != nil || len(decoded) != 32 || rawBase64URL.EncodeToString(decoded) != value {
		return nil, invalidModelError("decodeP256Coordinate", "desktop_registration", "", "invalid P-256 coordinate", "")
	}
	return new(big.Int).SetBytes(decoded), nil
}

func IsValidDPoPKeyThumbprint(value string) bool {
	if len(value) != DPoPKeyThumbprintLength {
		return false
	}
	decoded, err := rawBase64URL.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && rawBase64URL.EncodeToString(decoded) == value
}

// DesktopRegistration is one user's public desktop proof key for the
// institution. Once revoked it is permanent security history.
type DesktopRegistration struct {
	ID               DesktopRegistrationID
	CreatedAt        time.Time
	UpdatedAt        time.Time
	UserID           UserID
	InstitutionID    InstitutionID
	PublicJWK        DesktopPublicJWK
	KeyThumbprint    string
	DisplayName      string
	DesktopRelease   string
	DesktopBuildID   string
	Platform         DesktopPlatform
	Architecture     DesktopArchitecture
	RealtimeProtocol int
	LastUsedAt       time.Time
	// RenamedAt is when the user last chose DisplayName. Once set, a later
	// desktop sign-in with the same key keeps that name instead of the device
	// name the desktop reports.
	RenamedAt OptionalTime
	RevokedAt OptionalTime
}

func (r *DesktopRegistration) PrepareCreate(id DesktopRegistrationID, at time.Time) {
	if r == nil {
		return
	}
	at = TimeUTC(at)
	r.ID = id
	r.CreatedAt = at
	r.UpdatedAt = at
	r.LastUsedAt = at
	r.DisplayName = SanitizeUnicode(r.DisplayName)
	if r.KeyThumbprint == "" {
		r.KeyThumbprint, _ = r.PublicJWK.Thumbprint()
	}
}

func (r *DesktopRegistration) Validate() error {
	const where = "DesktopRegistration.Validate"
	if r == nil {
		return invalidModelError(where, "desktop_registration", "value", "is required", "")
	}
	if !r.ID.IsValid() || !r.UserID.IsValid() || !r.InstitutionID.IsValid() {
		return invalidModelError(where, "desktop_registration", "identity", "must be valid", "")
	}

	if r.CreatedAt.IsZero() ||
		r.UpdatedAt.Before(r.CreatedAt) ||
		r.LastUsedAt.Before(r.CreatedAt) ||
		r.LastUsedAt.After(r.UpdatedAt) {
		return invalidModelError(where, "desktop_registration", "timestamps", "must be ordered", "")
	}

	if err := r.PublicJWK.Validate(); err != nil {
		return invalidModelError(where, "desktop_registration", "public_jwk", err.Error(), "")
	}

	thumbprint, err := r.PublicJWK.Thumbprint()
	if err != nil || r.KeyThumbprint != thumbprint {
		return invalidModelError(where, "desktop_registration", "key_thumbprint", "must match the public JWK", "")
	}

	if utf8.RuneCountInString(r.DisplayName) > DesktopRegistrationDisplayNameMaxRunes ||
		!IsValidDesktopRelease(r.DesktopRelease) ||
		!IsValidDesktopBuildID(r.DesktopBuildID) ||
		!r.Platform.IsValid() ||
		!r.Architecture.IsValid() ||
		r.RealtimeProtocol < 1 {
		return invalidModelError(where, "desktop_registration", "metadata", "is invalid", "")
	}

	if r.RenamedAt.Valid && (r.RenamedAt.Time.Before(r.CreatedAt) || r.RenamedAt.Time.After(r.UpdatedAt)) {
		return invalidModelError(where, "desktop_registration", "renamed_at", "must be within the lifecycle", "")
	}

	if r.RevokedAt.Valid && (r.RevokedAt.Time.Before(r.CreatedAt) || r.RevokedAt.Time.After(r.UpdatedAt)) {
		return invalidModelError(where, "desktop_registration", "revoked_at", "must be within the lifecycle", "")
	}

	return nil
}

// NormalizeDesktopRegistrationDisplayName returns a user-chosen registration
// name as stored: trimmed and stripped of bidirectional and invisible code
// points. A blank name, a control character, or more than
// DesktopRegistrationDisplayNameMaxRunes runes is invalid.
func NormalizeDesktopRegistrationDisplayName(value string) (string, error) {
	return normalizeDeviceLabel("desktop_registration", "display_name", value, DesktopRegistrationDisplayNameMaxRunes)
}

// NormalizeSessionDeviceName returns a user-chosen session name as stored,
// under the same rules as NormalizeDesktopRegistrationDisplayName with the
// SessionDeviceNameMaxRunes bound.
func NormalizeSessionDeviceName(value string) (string, error) {
	return normalizeDeviceLabel("session", "device_name", value, SessionDeviceNameMaxRunes)
}

func normalizeDeviceLabel(modelName, field, value string, maxRunes int) (string, error) {
	const where = "normalizeDeviceLabel"
	if !utf8.ValidString(value) {
		return "", invalidModelError(where, modelName, field, "must be valid UTF-8", "")
	}
	label := strings.TrimSpace(SanitizeUnicode(value))
	if label == "" {
		return "", invalidModelError(where, modelName, field, "is required", "")
	}
	if utf8.RuneCountInString(label) > maxRunes {
		return "", invalidModelError(where, modelName, field, "is too long", "")
	}
	if strings.ContainsFunc(label, unicode.IsControl) {
		return "", invalidModelError(where, modelName, field, "must not contain control characters", "")
	}
	return label, nil
}

func (r *DesktopRegistration) IsActive() bool {
	return r != nil && !r.RevokedAt.Valid
}

// Auditable returns the fields safe to audit, leaving out the public key and
// thumbprint.
func (r *DesktopRegistration) Auditable() map[string]any {
	if r == nil {
		return nil
	}
	return map[string]any{
		"id":             r.ID.String(),
		"user_id":        r.UserID.String(),
		"institution_id": r.InstitutionID.String(),
		"revoked":        r.RevokedAt.Valid,
	}
}

// DesktopSetupChanged is a committed change to a user's Desktop setup.
// Consumers reread their views using the user's ID.
type DesktopSetupChanged struct {
	UserID UserID
}
