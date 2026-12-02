// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/base64"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strings"
)

// Environment holds the settings a process needs before it can read PostgreSQL.
type Environment struct {
	Database                string `json:"-"`
	SettingsKey             string `json:"-"`
	ClusterAdvertiseAddress string `json:"-"`
}

// ReadEnvironment uses explicit database and key flags when supplied.
func ReadEnvironment(database, key string) Environment {
	if database == "" {
		database = os.Getenv("PROCTOR_DATABASE")
	}
	if key == "" {
		key = os.Getenv("PROCTOR_SETTINGS_KEY")
	}
	return Environment{Database: database, SettingsKey: key, ClusterAdvertiseAddress: os.Getenv("PROCTOR_CLUSTER_ADVERTISE_ADDRESS")}
}

func (e Environment) Validate() error {
	if err := ValidateDatabaseAddress(e.Database); err != nil {
		return err
	}
	if e.SettingsKey == "" {
		return errors.New("PROCTOR_SETTINGS_KEY is required")
	}
	key, err := base64.StdEncoding.Strict().DecodeString(e.SettingsKey)
	if err != nil || len(key) != 32 || base64.StdEncoding.EncodeToString(key) != e.SettingsKey {
		return errors.New("settings key must be canonical base64 of 32 bytes")
	}
	clear(key)
	if e.ClusterAdvertiseAddress != "" && !validHostPort(e.ClusterAdvertiseAddress) {
		return errors.New("PROCTOR_CLUSTER_ADVERTISE_ADDRESS must be a host:port TCP address")
	}
	return nil
}

func ValidateDatabaseAddress(database string) error {
	if database == "" {
		return errors.New("PROCTOR_DATABASE is required")
	}
	parsed, err := url.Parse(database)
	if err != nil || strings.ContainsAny(database, "\x00\r\n") || parsed.Scheme != "postgres" ||
		parsed.Host == "" || strings.Trim(parsed.Path, "/") == "" {
		return errors.New("database address must be a PostgreSQL URL with host and database name")
	}
	return nil
}

func (Environment) String() string         { return "configuration environment (credentials masked)" }
func (e Environment) GoString() string     { return e.String() }
func (e Environment) LogValue() slog.Value { return slog.StringValue(e.String()) }
