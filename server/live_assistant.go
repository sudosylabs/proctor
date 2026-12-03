// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"sync/atomic"

	"github.com/sudosylabs/proctor/server/app/exam/assistant"
	"github.com/sudosylabs/proctor/server/config"
)

func bindAssistantSettings(configuration *config.Store, initial assistant.ProviderSettings) func() assistant.ProviderSettings {
	var current atomic.Pointer[assistant.ProviderSettings]
	current.Store(&initial)
	configuration.AddCategoryListener("Assistant", func(_, next config.Config) error {
		gateway, err := assistantGateway(next.Assistant)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(next.Assistant.Providers))
		for _, provider := range next.Assistant.Providers {
			names = append(names, provider.Name)
		}
		current.Store(&assistant.ProviderSettings{Gateway: gateway, Providers: names, Limits: initial.Limits})
		return nil
	})
	return func() assistant.ProviderSettings { return *current.Load() }
}
