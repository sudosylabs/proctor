// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"unicode/utf8"
)

// MaskedDraftError identifies a draft field whose mask cannot restore a stored secret.
type MaskedDraftError struct {
	Path    string
	message string
}

func (e *MaskedDraftError) Error() string { return e.message }

// RestoreMaskedDraft keeps a secret only at its original path and destination.
func (c Category) RestoreMaskedDraft(previous Config, draft json.RawMessage, candidate *Config) error {
	if !utf8.Valid(draft) {
		return errSettingsDocument
	}
	before, err := c.Document(previous)
	if err != nil {
		return err
	}
	beforeDocument, err := decodeDocument(before)
	if err != nil {
		return err
	}
	draftDocument, err := decodeDocument(draft)
	if err != nil {
		return err
	}
	// The SMTP TLS name selects the peer even when its socket address is
	// unchanged. Existing envelopes remain readable under their stored binding.
	if c == "Mail" {
		password, _ := settingDocumentValue(draftDocument, []string{"SMTP", "Password"})
		oldName, _ := settingDocumentValue(beforeDocument, []string{"SMTP", "ServerName"})
		newName, _ := settingDocumentValue(draftDocument, []string{"SMTP", "ServerName"})
		if password == SecretMask && !reflect.DeepEqual(oldName, newName) {
			return &MaskedDraftError{Path: "Mail.SMTP.Password", message: "changing this destination requires supplying its secret again"}
		}
	}
	type secretField struct {
		value       any
		destination []any
	}
	stored := make(map[string]secretField)
	_, err = c.TransformSecrets(before, func(value any, path []string, destination []any) (any, error) {
		key, _ := json.Marshal(path)
		stored[string(key)] = secretField{value, destination}
		return value, nil
	})
	if err != nil {
		return err
	}
	restored, err := c.TransformSecrets(draft, func(value any, path []string, destination []any) (any, error) {
		if value != SecretMask {
			return value, nil
		}
		// The callback receives the path of a list element. Positions can
		// preserve a mask only while the original list length is unchanged.
		parent := path[1 : len(path)-1]
		member, _ := settingDocumentValue(draftDocument, parent)
		if proposed, isList := member.([]any); isList {
			original, _ := settingDocumentValue(beforeDocument, parent)
			previous, _ := original.([]any)
			if len(previous) != len(proposed) {
				return nil, &MaskedDraftError{
					Path: strings.Join(path, "."), message: "changing this list length requires supplying its remaining secrets again",
				}
			}
		}
		key, _ := json.Marshal(path)
		old, exists := stored[string(key)]
		if !exists || old.value == nil || old.value == "" {
			return nil, &MaskedDraftError{Path: strings.Join(path, "."), message: "a masked secret has no stored value"}
		}
		if !reflect.DeepEqual(old.destination, destination) {
			return nil, &MaskedDraftError{Path: strings.Join(path, "."), message: "changing this destination requires supplying its secret again"}
		}
		return old.value, nil
	})
	if err != nil {
		return err
	}
	document, err := decodeDocument(restored)
	if err != nil || containsMask(document) {
		return errSettingsDocument
	}
	return c.Decode(candidate, restored)
}
