// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"

	"github.com/sudosylabs/proctor/server/plugin"
)

const maxPluginSecretsBytes = 64 << 10

// Plugin holds one compiled-in plugin's secrets. Whether it runs and its other
// settings are application data an administrator changes, not configuration.
type Plugin struct {
	// Secrets is validated by the plugin when it activates; the server only
	// bounds its size and always redacts it.
	Secrets json.RawMessage `json:"Secrets" secret:"-" help:"-"`
}

// SecretsDocument returns Secrets, or nil when it is absent or JSON null.
func (p Plugin) SecretsDocument() json.RawMessage {
	return plugin.PresentDocument(p.Secrets)
}

// Whether a key names a compiled-in plugin is checked at activation, not here.
func validatePlugins(plugins map[string]Plugin, add func(string, message)) {
	ids := slices.Collect(maps.Keys(plugins))
	sort.Strings(ids)
	for _, id := range ids {
		prefix := fmt.Sprintf("plugins[%q]", id)
		if !plugin.IsValidID(id) {
			add(prefix, problem("plugin_id"))
		}
		secrets := plugins[id].SecretsDocument()
		if secrets == nil {
			continue
		}
		if len(secrets) > maxPluginSecretsBytes {
			add(prefix+".secrets", problemWith("at_most_bytes", "Maximum", strconv.Itoa(maxPluginSecretsBytes)))
		} else if !json.Valid(secrets) || !bytes.HasPrefix(bytes.TrimSpace(secrets), []byte("{")) {
			add(prefix+".secrets", problem("json_object"))
		}
	}
}

func clonePlugins(plugins map[string]Plugin) map[string]Plugin {
	if plugins == nil {
		return nil
	}
	cloned := make(map[string]Plugin, len(plugins))
	for id, settings := range plugins {
		settings.Secrets = slices.Clone(settings.Secrets)
		cloned[id] = settings
	}
	return cloned
}
