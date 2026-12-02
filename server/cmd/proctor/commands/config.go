// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/store"
)

type configurationCommands struct {
	get      func(context.Context, config.Environment, config.SettingPath) (json.RawMessage, error)
	set      func(context.Context, config.Environment, config.SettingPath, []byte) error
	history  func(context.Context, config.Environment, config.Category) ([]store.SettingsHistory, error)
	rollback func(context.Context, config.Environment, config.Category, int64) error
}

func newConfigCommand(execute configurationCommands, text commandText) *cobra.Command {
	command := &cobra.Command{
		Use:   "config",
		Short: text.value("cli.config.short", "Read and change the installation settings in PostgreSQL", nil),
		RunE: func(*cobra.Command, []string) error {
			return newUsageError(text.value("cli.config.error.requires_subcommand", "config requires get, set, history, or rollback", nil))
		},
	}
	command.AddCommand(
		&cobra.Command{
			Use:   "get <category>[.<path>]",
			Short: text.value("cli.config.get.short", "Print stored settings as JSON with secrets masked", nil),
			RunE: func(command *cobra.Command, args []string) error {
				path, err := singleSettingsPath(args, text)
				if err != nil {
					return err
				}
				value, err := execute.get(command.Context(), startupEnvironment(command), path)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(command.OutOrStdout(), string(value))
				return err
			},
		},
		&cobra.Command{
			Use:   "set <path> [value]",
			Short: text.value("cli.config.set.short", "Save one setting or read a secret setting from standard input", nil),
			RunE: func(command *cobra.Command, args []string) error {
				if len(args) == 0 {
					_, err := singleSettingsPath(args, text)
					return err
				}
				path, err := singleSettingsPath(args[:1], text)
				if err != nil {
					return err
				}
				value, err := settingsInput(command.InOrStdin(), path, args[1:], text)
				if err != nil {
					return err
				}
				defer clear(value)
				return execute.set(command.Context(), startupEnvironment(command), path, value)
			},
		},
		&cobra.Command{
			Use:   "history [<category>]",
			Short: text.value("cli.config.history.short", "List revision authors, times, and changed paths", nil),
			RunE: func(command *cobra.Command, args []string) error {
				if len(args) > 1 {
					return newUsageError(text.value("cli.config.history.arguments", "history accepts at most one category", nil))
				}
				var category config.Category
				if len(args) == 1 {
					category = config.Category(args[0])
					if !category.IsValid() {
						return invalidSettingsPath(text)
					}
				}
				history, err := execute.history(command.Context(), startupEnvironment(command), category)
				if err != nil {
					return err
				}
				writer := json.NewEncoder(command.OutOrStdout())
				writer.SetIndent("", "  ")
				return writer.Encode(history)
			},
		},
		&cobra.Command{
			Use:   "rollback <category> <revision>",
			Short: text.value("cli.config.rollback.short", "Save an earlier category revision as a new revision", nil),
			RunE: func(command *cobra.Command, args []string) error {
				if len(args) != 2 {
					return newUsageError(text.value("cli.config.rollback.arguments", "rollback requires a category and revision", nil))
				}
				category := config.Category(args[0])
				revision, err := strconv.ParseInt(args[1], 10, 64)
				if err != nil || revision < 1 || !category.IsValid() {
					return newUsageError(text.value("cli.config.rollback.invalid", "enter a known category and a positive revision number", nil))
				}
				return execute.rollback(command.Context(), startupEnvironment(command), category, revision)
			},
		},
	)
	return command
}

func singleSettingsPath(args []string, text commandText) (config.SettingPath, error) {
	if len(args) != 1 {
		return config.SettingPath{}, newUsageError(text.value("cli.config.path.required", "enter one settings path", nil))
	}
	path, err := config.ParseSettingPath(args[0])
	if err != nil {
		return config.SettingPath{}, invalidSettingsPath(text)
	}
	return path, nil
}

func invalidSettingsPath(text commandText) error {
	return newUsageError(text.value("cli.config.path.invalid", "unknown settings path or category", nil))
}

func settingsInput(input io.Reader, path config.SettingPath, args []string, text commandText) ([]byte, error) {
	if !path.Sensitive() {
		if len(args) != 1 {
			return nil, newUsageError(text.value("cli.config.set.value_required", "enter exactly one value", nil))
		}
		return []byte(args[0]), nil
	}
	if len(args) != 0 {
		return nil, newUsageError(text.value("cli.config.set.secret_argument", "read secrets from standard input without a value argument", nil))
	}
	value, err := io.ReadAll(io.LimitReader(input, secretseal.MaximumPlaintextBytes+1))
	if err != nil || len(value) > secretseal.MaximumPlaintextBytes {
		clear(value)
		return nil, newUsageError(text.value("cli.config.set.secret_input", "could not read a bounded secret from standard input", nil))
	}
	trimmed := bytes.TrimSuffix(value, []byte("\n"))
	trimmed = bytes.TrimSuffix(trimmed, []byte("\r"))
	clear(value[len(trimmed):])
	return trimmed, nil
}
