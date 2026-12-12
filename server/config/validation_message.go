// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import "strings"

// message is one validation problem: a key under settings.validation in the
// i18n catalogs and the values its sentence needs. Values are only numbers,
// durations, sizes and allowed values, never a setting's value, which may be
// a secret or personal data.
type message struct {
	key    string
	values map[string]string
}

func problem(key string) message { return message{key: key} }

// problemWith pairs value names with values: name, value, name, value.
func problemWith(key string, pairs ...string) message {
	values := make(map[string]string, len(pairs)/2)
	for index := 0; index+1 < len(pairs); index += 2 {
		values[pairs[index]] = pairs[index+1]
	}
	return message{key: key, values: values}
}

func between(minimum, maximum string) message {
	return problemWith("between", "Minimum", minimum, "Maximum", maximum)
}

func oneOf(allowed ...string) message {
	return problemWith("one_of", "Values", strings.Join(allowed, ", "))
}

// ValidationMessageID returns the i18n message ID of a validation key.
func ValidationMessageID(key string) string { return "settings.validation." + key }

// ValidationMessages maps every validation message ID to the values its
// sentence uses, so the catalogs can be checked for them.
func ValidationMessages() map[string][]string {
	messages := make(map[string][]string, len(validationValues))
	for key, values := range validationValues {
		messages[ValidationMessageID(key)] = values
	}
	return messages
}

// validationValues are the keys under settings.validation and the values
// each sentence uses.
var validationValues = map[string][]string{
	"absolute_url":                         nil,
	"accept_terms":                         nil,
	"at_least":                             {"Minimum"},
	"at_least_one_item":                    nil,
	"at_most_bytes":                        {"Maximum"},
	"at_most_items":                        {"Maximum"},
	"before_idle_ttl":                      nil,
	"between":                              {"Maximum", "Minimum"},
	"between_bytes":                        {"Maximum", "Minimum"},
	"bucket_name":                          nil,
	"cas_client_secret":                    nil,
	"console_no_file":                      nil,
	"control_characters":                   nil,
	"credential":                           nil,
	"development_mode_loopback":            nil,
	"differs_from_http_listen_address":     nil,
	"differs_from_listen_address":          nil,
	"discovery_heartbeat":                  nil,
	"domain":                               nil,
	"duplicate_keys":                       nil,
	"email":                                nil,
	"files_together":                       nil,
	"forward_for_lets_encrypt":             nil,
	"forward_needs_tls":                    nil,
	"header_names":                         nil,
	"header_names_unique":                  nil,
	"header_reserved":                      nil,
	"header_values":                        nil,
	"headers_need_https":                   nil,
	"host_name":                            nil,
	"host_port":                            nil,
	"host_when_enabled":                    nil,
	"idle_connections":                     nil,
	"invalid_characters":                   nil,
	"invalid_document":                     nil,
	"ip_port":                              nil,
	"json_object":                          nil,
	"key_reuse":                            nil,
	"language":                             nil,
	"masked_destination_changed":           nil,
	"masked_list_length":                   nil,
	"masked_missing":                       nil,
	"memberlist_key":                       nil,
	"metrics_needs_tls":                    nil,
	"not_after_absolute_ttl":               nil,
	"not_after_idle_ttl":                   nil,
	"not_negative":                         nil,
	"one_of":                               {"Values"},
	"optional_absolute_url":                nil,
	"optional_email":                       nil,
	"password_maximum_length":              nil,
	"path":                                 nil,
	"pem_certificate":                      nil,
	"pem_pair":                             nil,
	"plain_url":                            nil,
	"plugin_id":                            nil,
	"port_between":                         {"Minimum"},
	"positive":                             nil,
	"positive_at_most":                     {"Maximum"},
	"profiling_needs_metrics":              nil,
	"profiling_needs_token":                nil,
	"provider_id":                          nil,
	"provider_settings":                    nil,
	"provider_when_enabled":                nil,
	"public_bind":                          nil,
	"redis_for_cluster":                    nil,
	"required":                             nil,
	"required_for_file_target":             nil,
	"required_for_static_tls":              nil,
	"required_single_line":                 nil,
	"required_when_mail_enabled":           nil,
	"required_when_mfa_enabled":            nil,
	"required_with_smtp_authentication":    nil,
	"schema_version":                       {"Version"},
	"shared_storage_for_cluster":           nil,
	"smtp_authentication_needs_tls":        nil,
	"smtp_authentication_with_credentials": nil,
	"source_attempts":                      nil,
	"surrounding_whitespace":               nil,
	"text_length":                          {"Maximum", "Minimum"},
	"timezone":                             nil,
	"token_maximum_lifetime":               nil,
	"token_update_interval":                nil,
	"trusted_proxies":                      nil,
	"unique":                               nil,
	"unique_host_name":                     nil,
	"url_credentials":                      nil,
	"url_host_required":                    nil,
	"url_https_outside_loopback":           nil,
	"url_https_with_tls":                   nil,
	"url_lets_encrypt_host":                nil,
	"url_path":                             nil,
	"url_query":                            nil,
	"whole_seconds_between":                {"Maximum", "Minimum"},
	"zero_or_positive":                     nil,
}
