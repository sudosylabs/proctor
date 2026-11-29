// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sudosylabs/proctor/server/model"
)

func newActionsCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "actions",
		Short: "Check the published action catalog",
	}
	var source, catalogs string
	check := &cobra.Command{
		Use:   "check",
		Short: "Verify OpenAPI and localization against the model's action definitions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkActions(source, catalogs); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "verified %d audit actions and %d grantable actions\n",
				len(model.AuditActions()), len(model.GrantableActions()))
			return err
		},
	}
	check.Flags().StringVar(&source, "source", "openapi", "human-authored OpenAPI source directory")
	check.Flags().StringVar(&catalogs, "catalogs", "i18n", "directory containing locale catalogs")
	command.AddCommand(check)
	return command
}

func checkActions(source, catalogs string) error {
	compiled, err := compileOpenAPI(source)
	if err != nil {
		return err
	}
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Enum []string `json:"enum"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err = json.Unmarshal(compiled, &document); err != nil {
		return fmt.Errorf("read OpenAPI action catalog: %w", err)
	}
	if err = checkActionKeys("OpenAPI AuditAction enum", model.AuditActions(), document.Components.Schemas["AuditAction"].Enum); err != nil {
		return err
	}

	english := filepath.Join(catalogs, "en.json")
	raw, err := os.ReadFile(filepath.Clean(english))
	if err != nil {
		return fmt.Errorf("read action localization catalog: %w", err)
	}
	var messages []struct {
		ID string `json:"id"`
	}
	if err = json.Unmarshal(raw, &messages); err != nil {
		return fmt.Errorf("decode action localization catalog: %w", err)
	}
	var actual, expected []string
	for _, message := range messages {
		if strings.HasPrefix(message.ID, "audit.action.") || strings.HasPrefix(message.ID, "access.action.") {
			actual = append(actual, message.ID)
		}
	}
	for _, action := range model.AuditActions() {
		expected = append(expected, "audit.action."+action)
	}
	for _, action := range model.GrantableActions() {
		key := "access.action." + string(action)
		expected = append(expected, key+".title", key+".description")
	}
	return checkActionKeys(english, expected, actual)
}

func checkActionKeys(catalog string, expected, actual []string) error {
	slices.Sort(expected)
	slices.Sort(actual)
	if slices.Equal(expected, actual) {
		return nil
	}
	var missing, unexpected, duplicate []string
	for _, key := range expected {
		if _, found := slices.BinarySearch(actual, key); !found {
			missing = append(missing, key)
		}
	}
	var previous string
	for i, key := range actual {
		if i > 0 && key == previous {
			duplicate = append(duplicate, key)
		} else if _, found := slices.BinarySearch(expected, key); !found {
			unexpected = append(unexpected, key)
		}
		previous = key
	}
	return fmt.Errorf("%s disagrees with the model (missing: %v, unexpected: %v, duplicate: %v)", catalog, missing, unexpected, duplicate)
}
