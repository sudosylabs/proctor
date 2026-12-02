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
	"errors"
	"log/slog"
	"math/big"
	"reflect"
	"strconv"
	"strings"
)

// SecretMask is the only representation of a configured secret in settings output.
const SecretMask = "********"

var (
	errSettingsDocument = errors.New("settings document is invalid")
	rawMessageType      = reflect.TypeFor[json.RawMessage]()
)

type secretTransform func(any, []string, []any) (any, error)

func decodeDocument(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var document any
	if !json.Valid(raw) || decoder.Decode(&document) != nil {
		return nil, errSettingsDocument
	}
	return document, nil
}

// PostgreSQL jsonb can rewrite a number's spelling. Preserve its exact decimal
// value in the binding so a rewrite cannot orphan or retarget a secret.
func canonicalDestination(value any) any {
	switch value := value.(type) {
	case json.Number:
		return canonicalDestinationNumber(value)
	case []any:
		out := make([]any, len(value))
		for i, member := range value {
			out[i] = canonicalDestination(member)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(value))
		for name, member := range value {
			out[name] = canonicalDestination(member)
		}
		return out
	default:
		return value
	}
}

func canonicalDestinationNumber(value json.Number) json.Number {
	text, negative := strings.CutPrefix(string(value), "-")
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(text), "e")
	integer, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(integer+fraction, "0")
	if digits == "" {
		return "0"
	}
	coefficient := strings.TrimRight(digits, "0")
	var power big.Int
	if hasExponent {
		power.SetString(exponent, 10) // The JSON decoder already checked the spelling.
	}
	power.Add(&power, big.NewInt(int64(len(digits)-len(coefficient)-len(fraction))))
	sign := ""
	if negative {
		sign = "-"
	}
	// Keep expanded decimal notation for ordinary values and bound allocation
	// when a document includes an unusually large exponent.
	const maxExpandedPower = 4096
	if power.IsInt64() && power.Int64() >= -maxExpandedPower && power.Int64() <= maxExpandedPower {
		point := len(coefficient) + int(power.Int64())
		switch {
		case point <= 0:
			return json.Number(sign + "0." + strings.Repeat("0", -point) + coefficient)
		case point < len(coefficient):
			return json.Number(sign + coefficient[:point] + "." + coefficient[point:])
		default:
			return json.Number(sign + coefficient + strings.Repeat("0", point-len(coefficient)))
		}
	}
	return json.Number(sign + coefficient + "e" + power.String())
}

func transformSecrets(raw []byte, typ reflect.Type, path []string, transform secretTransform) (json.RawMessage, error) {
	document, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	if err := visitSecrets(document, typ, path, transform); err != nil {
		return nil, err
	}
	return json.Marshal(document)
}

func visitSecrets(value any, typ reflect.Type, path []string, transform secretTransform) error {
	switch value := value.(type) {
	case map[string]any:
		switch typ.Kind() {
		case reflect.Struct:
			for name := range value {
				field, ok := typ.FieldByName(name)
				if !ok || field.Tag.Get("json") != name {
					return errSettingsDocument
				}
			}
			for field := range typ.Fields() {
				name := field.Tag.Get("json")
				member, exists := value[name]
				if !exists {
					continue
				}
				memberPath := append(path, name)
				if peers := field.Tag.Get("secret"); peers != "" {
					var destination []any
					if peers != "-" {
						for name := range strings.SplitSeq(peers, ",") {
							destination = append(destination, canonicalDestination(value[name]))
						}
					}
					changed, err := visitSecret(member, field.Type, memberPath, destination, transform)
					if err != nil {
						return err
					}
					value[name] = changed
				} else if err := visitSecrets(member, field.Type, memberPath, transform); err != nil {
					return err
				}
			}
		case reflect.Map:
			for key, member := range value {
				if err := visitSecrets(member, typ.Elem(), append(path, key), transform); err != nil {
					return err
				}
			}
		}
	case []any:
		if typ.Kind() == reflect.Slice && typ != rawMessageType {
			for i, member := range value {
				if err := visitSecrets(member, typ.Elem(), append(path, strconv.Itoa(i)), transform); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func visitSecret(value any, typ reflect.Type, path []string, destination []any, transform secretTransform) (any, error) {
	if value == nil || value == "" {
		return value, nil
	}
	switch {
	case typ.Kind() == reflect.Map:
		values, ok := value.(map[string]any)
		if !ok {
			return nil, errSettingsDocument
		}
		for key, member := range values {
			changed, err := visitSecret(member, typ.Elem(), append(path, key), destination, transform)
			if err != nil {
				return nil, err
			}
			values[key] = changed
		}
		return values, nil
	case typ.Kind() == reflect.Slice && typ != rawMessageType:
		values, ok := value.([]any)
		if !ok {
			return nil, errSettingsDocument
		}
		for i, member := range values {
			changed, err := visitSecret(member, typ.Elem(), append(path, strconv.Itoa(i)), destination, transform)
			if err != nil {
				return nil, err
			}
			values[i] = changed
		}
		return values, nil
	default:
		return transform(value, path, destination)
	}
}

func maskSecret(mask string) secretTransform {
	return func(any, []string, []any) (any, error) { return mask, nil }
}

func maskedDocument(value any, mask string) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, errSettingsDocument
	}
	return transformSecrets(raw, reflect.TypeOf(value), nil, maskSecret(mask))
}

func formatSettings(value any) string {
	raw, err := maskedDocument(value, SecretMask)
	if err != nil {
		return "configuration settings unavailable"
	}
	return string(raw)
}

func (c Config) String() string       { return formatSettings(c) }
func (c Config) GoString() string     { return c.String() }
func (c Config) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c CacheRedis) String() string       { return formatSettings(c) }
func (c CacheRedis) GoString() string     { return c.String() }
func (c CacheRedis) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Metrics) String() string       { return formatSettings(c) }
func (c Metrics) GoString() string     { return c.String() }
func (c Metrics) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Tracing) String() string       { return formatSettings(c) }
func (c Tracing) GoString() string     { return c.String() }
func (c Tracing) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c ClusterMemberlist) String() string       { return formatSettings(c) }
func (c ClusterMemberlist) GoString() string     { return c.String() }
func (c ClusterMemberlist) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c MailSMTP) String() string       { return formatSettings(c) }
func (c MailSMTP) GoString() string     { return c.String() }
func (c MailSMTP) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c SecretSealing) String() string       { return formatSettings(c) }
func (c SecretSealing) GoString() string     { return c.String() }
func (c SecretSealing) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c VFSS3) String() string       { return formatSettings(c) }
func (c VFSS3) GoString() string     { return c.String() }
func (c VFSS3) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c MFA) String() string       { return formatSettings(c) }
func (c MFA) GoString() string     { return c.String() }
func (c MFA) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Bootstrap) String() string       { return formatSettings(c) }
func (c Bootstrap) GoString() string     { return c.String() }
func (c Bootstrap) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (p ExternalAuthenticationProvider) String() string       { return formatSettings(p) }
func (p ExternalAuthenticationProvider) GoString() string     { return p.String() }
func (p ExternalAuthenticationProvider) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (c ExecutionHost) String() string       { return formatSettings(c) }
func (c ExecutionHost) GoString() string     { return c.String() }
func (c ExecutionHost) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c AssistantProvider) String() string       { return formatSettings(c) }
func (c AssistantProvider) GoString() string     { return c.String() }
func (c AssistantProvider) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (p Plugin) String() string       { return formatSettings(p) }
func (p Plugin) GoString() string     { return p.String() }
func (p Plugin) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (c Cache) String() string       { return formatSettings(c) }
func (c Cache) GoString() string     { return c.String() }
func (c Cache) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Cluster) String() string       { return formatSettings(c) }
func (c Cluster) GoString() string     { return c.String() }
func (c Cluster) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Mail) String() string       { return formatSettings(c) }
func (c Mail) GoString() string     { return c.String() }
func (c Mail) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c VFS) String() string       { return formatSettings(c) }
func (c VFS) GoString() string     { return c.String() }
func (c VFS) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Authentication) String() string       { return formatSettings(c) }
func (c Authentication) GoString() string     { return c.String() }
func (c Authentication) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c ExternalAuthentication) String() string       { return formatSettings(c) }
func (c ExternalAuthentication) GoString() string     { return c.String() }
func (c ExternalAuthentication) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Execution) String() string       { return formatSettings(c) }
func (c Execution) GoString() string     { return c.String() }
func (c Execution) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c Assistant) String() string       { return formatSettings(c) }
func (c Assistant) GoString() string     { return c.String() }
func (c Assistant) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (c ServerTLS) String() string       { return formatSettings(c) }
func (c ServerTLS) GoString() string     { return c.String() }
func (c ServerTLS) LogValue() slog.Value { return slog.StringValue(c.String()) }
func (s Server) String() string          { return formatSettings(s) }
func (s Server) GoString() string        { return s.String() }
func (s Server) LogValue() slog.Value    { return slog.StringValue(s.String()) }
