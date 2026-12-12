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
	"io"

	"github.com/spf13/cobra"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/secretseal"
)

type rotateSettingsKeyExecutor func(context.Context, config.Environment, []byte, bool) error
type rotateSettingsDataKeyExecutor func(context.Context, config.Environment, bool) error
type rotateMFAKeyExecutor func(context.Context, config.Environment, string) error

func newKeysCommand(rotate rotateSettingsKeyExecutor, rotateData rotateSettingsDataKeyExecutor,
	rotateMFA rotateMFAKeyExecutor, text commandText,
) *cobra.Command {
	keys := &cobra.Command{
		Use: "keys", Short: text.value("cli.keys.short", "Rotate the keys that protect installation settings and MFA credentials", nil),
		RunE: func(*cobra.Command, []string) error {
			return newUsageError(text.value("cli.keys.arguments", "keys requires rotate, rotate-data, or rotate-mfa", nil))
		},
	}
	var finish bool
	rotateCommand := &cobra.Command{
		Use: "rotate", Short: text.value("cli.keys.rotate.short", "Read a new settings key from standard input", nil),
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) != 0 {
				return newUsageError(text.value("cli.keys.rotate.arguments", "pass the new settings key through standard input", nil))
			}
			var material []byte
			if !finish {
				const maxInput = 46 // padded base64 for 32 bytes, plus optional CRLF
				var err error
				material, err = io.ReadAll(io.LimitReader(command.InOrStdin(), maxInput+1))
				defer clear(material)
				if err != nil || len(material) > maxInput {
					return newUsageError(text.value("cli.keys.rotate.input", "could not read a bounded settings key from standard input", nil))
				}
				material = bytes.TrimSuffix(bytes.TrimSuffix(material, []byte("\n")), []byte("\r"))
			}
			return rotate(command.Context(), config.ReadEnvironment(), material, finish)
		},
	}
	rotateCommand.Flags().BoolVar(&finish, "finish", false, text.value("cli.keys.rotate.finish", "Remove the old key after every live node has switched", nil))
	rotateCommand.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return newUsageError(text.value("cli.keys.rotate.arguments", "pass the new settings key through standard input", nil))
	})
	var finishData bool
	dataCommand := &cobra.Command{
		Use:   "rotate-data",
		Short: text.value("cli.keys.rotate_data.short", "Rotate the data key and re-seal stored secrets", nil),
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) != 0 {
				return newUsageError(text.value("cli.keys.rotate_data.arguments", "rotate-data takes no arguments", nil))
			}
			return rotateData(command.Context(), config.ReadEnvironment(), finishData)
		},
	}
	dataCommand.Flags().BoolVar(&finishData, "finish", false,
		text.value("cli.keys.rotate_data.finish", "Remove the old data key after all secrets have been re-sealed", nil))
	dataCommand.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return newUsageError(text.value("cli.keys.rotate_data.arguments", "rotate-data takes no arguments", nil))
	})
	var retire string
	mfaCommand := &cobra.Command{
		Use:   "rotate-mfa",
		Short: text.value("cli.keys.rotate_mfa.short", "Generate a new MFA primary and retain the previous key", nil),
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) != 0 || (command.Flags().Changed("retire") && !secretseal.ValidKeyID(retire)) {
				return newUsageError(text.value("cli.keys.rotate_mfa.arguments", "Use rotate-mfa alone or with --retire and the old key ID.", nil))
			}
			return rotateMFA(command.Context(), config.ReadEnvironment(), retire)
		},
	}
	mfaCommand.Flags().StringVar(&retire, "retire", "",
		text.value("cli.keys.rotate_mfa.retire", "Remove this fallback key after a successful MFA rekey", nil))
	mfaCommand.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return newUsageError(text.value("cli.keys.rotate_mfa.arguments", "Use rotate-mfa alone or with --retire and the old key ID.", nil))
	})
	keys.AddCommand(rotateCommand, dataCommand, mfaCommand)
	return keys
}
