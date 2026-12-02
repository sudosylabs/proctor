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
)

type rotateSettingsKeyExecutor func(context.Context, config.Environment, []byte, bool) error

func newKeysCommand(rotate rotateSettingsKeyExecutor, text commandText) *cobra.Command {
	keys := &cobra.Command{
		Use: "keys", Short: text.value("cli.keys.short", "Rotate the keys that protect installation settings", nil),
		RunE: func(*cobra.Command, []string) error {
			return newUsageError(text.value("cli.keys.arguments", "keys requires rotate", nil))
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
	keys.AddCommand(rotateCommand)
	return keys
}
