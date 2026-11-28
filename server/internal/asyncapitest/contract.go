// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package asyncapitest validates test frames against the generated contract.
package asyncapitest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/internal/asyncapidoc"
)

// Contract is the generated AsyncAPI document and its schema compiler.
type Contract struct {
	Document map[string]any
	compiler *jsonschema.Compiler
}

// Load reads the generated AsyncAPI contract.
func Load(t *testing.T) Contract {
	t.Helper()
	_, currentFile, _, ok := goruntime.Caller(0)
	require.True(t, ok)
	encoded, err := os.ReadFile(filepath.Join(filepath.Dir(currentFile), "..", "..", "asyncapi.json"))
	require.NoError(t, err)
	compiler, err := asyncapidoc.NewCompiler(encoded)
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, json.Unmarshal(encoded, &document))
	return Contract{Document: document, compiler: compiler}
}

// Messages returns the documented messages.
func (c Contract) Messages() map[string]any {
	return c.Document["components"].(map[string]any)["messages"].(map[string]any)
}

// RequireFrame checks that a value, encoded as the socket writes it, is valid
// against the payload of the named message.
func (c Contract) RequireFrame(t *testing.T, key string, frame any) {
	t.Helper()
	require.NoError(t, c.ValidateFrame(key, frame), "%s frame %+v", key, frame)
}

// ValidateFrame reports whether a wire value matches the named message.
func (c Contract) ValidateFrame(key string, frame any) error {
	encoded, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	schema, err := c.compiler.Compile(asyncapidoc.DocumentURL + "#/components/messages/" + key + "/payload")
	if err != nil {
		return err
	}
	decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	return schema.Validate(decoded)
}
