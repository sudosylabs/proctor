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
	"strconv"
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
	// A secret inside a list item is matched by its path without the item's
	// position, plus its destination. The destination names the item (a
	// host's or provider's Name or ID), so adding, removing or reordering
	// items keeps every other item's secret, and renaming one needs it again.
	type secretField struct {
		value     any
		ambiguous bool
	}
	stored := make(map[string]secretField)
	storedPaths := make(map[string]bool)
	_, err = c.TransformSecrets(before, func(value any, path []string, destination []any) (any, error) {
		key := maskedSecretKey(beforeDocument, path, destination)
		previous, seen := stored[key]
		stored[key] = secretField{value: value, ambiguous: seen && !reflect.DeepEqual(previous.value, value)}
		storedPaths[maskedSecretPath(beforeDocument, path)] = true
		return value, nil
	})
	if err != nil {
		return err
	}
	restored, err := c.TransformSecrets(draft, func(value any, path []string, destination []any) (any, error) {
		if value != SecretMask {
			return value, nil
		}
		// A list of bare secrets has no key, so its positions can preserve a
		// mask only while the list length is unchanged.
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
		old, exists := stored[maskedSecretKey(draftDocument, path, destination)]
		switch {
		case exists && !old.ambiguous && old.value != nil && old.value != "":
			return old.value, nil
		case storedPaths[maskedSecretPath(draftDocument, path)]:
			return nil, &MaskedDraftError{Path: strings.Join(path, "."), message: "changing this destination requires supplying its secret again"}
		default:
			return nil, &MaskedDraftError{Path: strings.Join(path, "."), message: "a masked secret has no stored value"}
		}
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

// maskedSecretPath drops the positions of list items that hold the secret
// inside them, and keeps the position of a bare secret in a list.
func maskedSecretPath(document any, path []string) string {
	kept := []string{path[0]}
	current := document
	for index, member := range path[1:] {
		list, isList := current.([]any)
		if !isList || index == len(path)-2 {
			kept = append(kept, member)
		}
		switch container := current.(type) {
		case map[string]any:
			current = container[member]
		case []any:
			position, err := strconv.Atoi(member)
			if err != nil || position < 0 || position >= len(list) {
				current = nil
			} else {
				current = container[position]
			}
		default:
			current = nil
		}
	}
	key, _ := json.Marshal(kept)
	return string(key)
}

func maskedSecretKey(document any, path []string, destination []any) string {
	key, _ := json.Marshal([]any{maskedSecretPath(document, path), destination})
	return string(key)
}
