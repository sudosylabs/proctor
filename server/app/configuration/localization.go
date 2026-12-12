// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/localization"
)

// LocalizationDefinitions registers the label and help keys referenced by the schema.
func LocalizationDefinitions() []localization.Definition {
	var definitions []localization.Definition
	add := func(label, help string) {
		definitions = append(definitions, localization.Definition{ID: label, Origin: "settings.schema"})
		if help != "" {
			definitions = append(definitions, localization.Definition{ID: help, Origin: "settings.schema"})
		}
	}
	for _, category := range config.DescribeSettings() {
		add(category.LabelKey, category.HelpKey)
		for _, field := range category.Fields {
			add(field.LabelKey, field.HelpKey)
		}
	}
	for _, outcome := range []string{
		"server_listener.failed",
		"server_listener.passed",
		"server_http_listener.failed",
		"server_http_listener.passed",
		"server_tls_pair.failed",
		"server_tls_pair.passed",
		"server_tls_host.failed",
		"server_tls_host.passed",
		"database_capacity.failed",
		"database_capacity.passed",
		"cluster_keys.failed",
		"cluster_keys.passed",
		"cluster_listener.failed",
		"cluster_listener.passed",
		"redis_ping.failed",
		"redis_ping.passed",
		"local_directory.failed",
		"local_directory.passed",
		"s3_object.failed",
		"s3_object.passed",
		"plugin_secrets.failed",
		"plugin_secrets.passed",

		"execution_host.failed",
		"execution_host.passed",

		"metrics_listener.failed",
		"metrics_listener.passed",
		"tracing_connection.failed",
		"tracing_connection.passed",

		"deadline.failed", "validation.passed", "validation.failed", "log_file.passed", "log_file.failed", "unavailable.failed", "smtp.passed", "smtp.failed",
		"assistant_provider.passed", "assistant_provider.failed",
		"mail_keys.failed",
		"mfa_keys.failed", "mfa_keys.passed", "cas_login.failed", "cas_login.passed", "cas_validation.failed", "cas_validation.passed",
		"oidc_discovery.failed", "oidc_discovery.passed", "oidc_jwks.failed", "oidc_jwks.passed",
		"smtp_delivery.failed", "smtp_delivery.passed", "verified_address.failed", "verified_address.passed",
	} {
		definitions = append(definitions, localization.Definition{ID: "settings.check." + outcome, Origin: "settings.check"})
	}
	for id, values := range config.ValidationMessages() {
		definitions = append(definitions, localization.Definition{ID: id, Origin: "settings.validation", Variables: values})
	}
	return definitions
}
