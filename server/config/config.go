// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	netmail "net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

const SchemaVersion = 1

type Duration struct {
	time.Duration
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

func (d *Duration) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return errors.New("duration must be a string such as \"15s\"")
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf("parse duration %q: %w", value, err)
	}
	d.Duration = parsed
	return nil
}

type Config struct {
	Version        int            `json:"Version"`
	Server         Server         `json:"Server"`
	Metrics        Metrics        `json:"Metrics"`
	Tracing        Tracing        `json:"Tracing"`
	Database       Database       `json:"Database"`
	Cache          Cache          `json:"Cache"`
	Cluster        Cluster        `json:"Cluster"`
	Mail           Mail           `json:"Mail"`
	VFS            VFS            `json:"VFS"`
	FileContent    FileContent    `json:"FileContent"`
	Authentication Authentication `json:"Authentication"`
	Localization   Localization   `json:"Localization"`
	Log            Log            `json:"Log"`
	Execution      Execution      `json:"Execution"`
	Assistant      Assistant      `json:"Assistant"`
	// Plugins configures the plugins compiled into the server, keyed by
	// plugin ID.
	Plugins map[string]Plugin `json:"Plugins"`
}

func Default() Config {
	return Config{
		Version: SchemaVersion,
		Server:  defaultServer(),
		Metrics: Metrics{
			ListenAddress:            "127.0.0.1:8067",
			ReadHeaderTimeout:        Duration{Duration: 5 * time.Second},
			ReadTimeout:              Duration{Duration: 10 * time.Second},
			WriteTimeout:             Duration{Duration: 30 * time.Second},
			IdleTimeout:              Duration{Duration: time.Minute},
			ShutdownTimeout:          Duration{Duration: 5 * time.Second},
			MaximumConcurrentScrapes: 2,
		},
		Tracing: Tracing{
			EndpointURL:     "http://127.0.0.1:4318/v1/traces",
			SampleRatio:     1,
			Headers:         map[string]string{},
			ExportTimeout:   Duration{Duration: 10 * time.Second},
			ShutdownTimeout: Duration{Duration: 5 * time.Second},
		},
		Database: Database{
			MaxOpenConnections:    40,
			MaxIdleConnections:    40,
			ConnectionMaxLifetime: Duration{Duration: 30 * time.Minute},
			ConnectionMaxIdleTime: Duration{Duration: 10 * time.Minute},
			ControlConnections:    2,
			QueryTimeout:          Duration{Duration: 10 * time.Second},
			MigrationTimeout:      Duration{Duration: 60 * time.Second},
		},
		Cache: Cache{
			Backend:   "memory",
			Namespace: "proctor",
			Memory: CacheMemory{
				MaxEntries:  100_000,
				MaxBytes:    64 << 20,
				MaxCounters: 100_000,
			},
			Redis: CacheRedis{
				Addresses:      []string{"127.0.0.1:6379"},
				ConnectTimeout: Duration{Duration: 5 * time.Second},
			},
		},
		Cluster: Cluster{
			Backend: "local",
			Memberlist: ClusterMemberlist{
				BindAddress:        "127.0.0.1:7946",
				DecryptionKeys:     []string{},
				SeedAddresses:      []string{},
				DiscoveryTTL:       Duration{Duration: 30 * time.Second},
				DiscoveryHeartbeat: Duration{Duration: 10 * time.Second},
			},
		},
		Mail: Mail{
			Enabled:         false,
			Backend:         "smtp",
			FromAddress:     "no-reply@localhost",
			FromName:        "Proctor",
			DisplayTimezone: "UTC",
			SMTP: MailSMTP{
				Address:         "127.0.0.1:1025",
				Security:        "none",
				Authentication:  "none",
				Timeout:         Duration{Duration: 10 * time.Second},
				MessageIDDomain: "localhost",
				MaxMessageBytes: 25 << 20,
				MaxRecipients:   100,
			},
			SecretSealing: SecretSealing{DecryptionKeys: []string{}},
		},
		VFS: VFS{
			Backend: "local",
			Local:   VFSLocal{Root: "./data"},
			S3:      VFSS3{Secure: true},
		},
		FileContent:    FileContent{MaximumConcurrentOperations: 2},
		Authentication: defaultAuthentication(),
		Localization:   Localization{DefaultLocale: "en"},
		Log: Log{
			MaxFieldBytes:   16 << 10,
			QueueSize:       1024,
			EnqueueTimeout:  Duration{Duration: 250 * time.Millisecond},
			FlushTimeout:    Duration{Duration: 5 * time.Second},
			ShutdownTimeout: Duration{Duration: 10 * time.Second},
			Targets: []LogTarget{{
				Name:      "console",
				Type:      "console",
				Level:     "info",
				Format:    "text",
				QueueSize: 256,
			}},
		},
		Plugins:   map[string]Plugin{},
		Execution: defaultExecution(),
		Assistant: Assistant{Providers: []AssistantProvider{}},
	}
}

func (c Config) Clone() Config {
	cloned := c
	cloned.Log.Targets = cloneSlice(c.Log.Targets)
	cloned.Server.TrustedProxies = cloneSlice(c.Server.TrustedProxies)
	cloned.Cache.Redis.Addresses = cloneSlice(c.Cache.Redis.Addresses)
	cloned.Cluster.Memberlist.SeedAddresses = cloneSlice(c.Cluster.Memberlist.SeedAddresses)
	cloned.Cluster.Memberlist.DecryptionKeys = cloneSlice(c.Cluster.Memberlist.DecryptionKeys)
	cloned.Mail.SecretSealing.DecryptionKeys = cloneSlice(c.Mail.SecretSealing.DecryptionKeys)
	cloned.Authentication.MFA.DecryptionKeys = cloneSlice(c.Authentication.MFA.DecryptionKeys)
	cloned.Tracing.Headers = maps.Clone(c.Tracing.Headers)
	cloned.Plugins = clonePlugins(c.Plugins)
	cloned.Execution.Hosts = cloneSlice(c.Execution.Hosts)
	cloned.Assistant.Providers = cloneSlice(c.Assistant.Providers)
	if c.Authentication.External.Providers != nil {
		cloned.Authentication.External.Providers = append(
			make([]ExternalAuthenticationProvider, 0, len(c.Authentication.External.Providers)),
			c.Authentication.External.Providers...,
		)
	}

	for index := range cloned.Authentication.External.Providers {
		provider := &cloned.Authentication.External.Providers[index]
		provider.Scopes = slices.Clone(provider.Scopes)
		provider.Claims.AllowedHomeOrganizations = slices.Clone(provider.Claims.AllowedHomeOrganizations)
		provider.Claims.MultiFactorValues = slices.Clone(provider.Claims.MultiFactorValues)
	}

	return cloned
}

func cloneSlice[T any](values []T) []T {
	if values == nil {
		return nil
	}
	return append(make([]T, 0, len(values)), values...)
}

// Redacted returns a safe copy for display.
func (c Config) Redacted() Config {
	raw, err := maskedDocument(c, "[redacted]")
	if err != nil {
		return Config{}
	}
	var result Config
	if json.Unmarshal(raw, &result) != nil {
		return Config{}
	}
	return result
}

func (c Config) RedactedJSON() ([]byte, error) {
	return json.MarshalIndent(c.Redacted(), "", "  ")
}

// FieldError is one invalid setting. Key names a message under
// settings.validation in the i18n catalogs, and Values fill it; neither
// holds a setting's value.
type FieldError struct {
	Field  string
	Key    string
	Values map[string]string
}

type ValidationError struct {
	Fields []FieldError
}

func (e *ValidationError) Error() string {
	var builder strings.Builder
	builder.WriteString("configuration is invalid")
	for _, field := range e.Fields {
		builder.WriteString("; ")
		builder.WriteString(field.Field)
		builder.WriteString(": ")
		builder.WriteString(field.Key)
		if len(field.Values) != 0 {
			fmt.Fprintf(&builder, " %v", field.Values)
		}
	}
	return builder.String()
}

func (c Config) Validate() error {
	var fields []FieldError
	add := func(field string, problem message) {
		fields = append(fields, FieldError{Field: field, Key: problem.key, Values: problem.values})
	}

	if c.Version != SchemaVersion {
		add("version", problemWith("schema_version", "Version", strconv.Itoa(SchemaVersion)))
	}
	validateListenAddress(c.Server.ListenAddress, add)
	validatePublicURL(c.Server.PublicURL, add)
	validateDocumentationURL(c.Server.DocumentationURL, add)
	if strings.TrimSpace(c.Server.WebappDirectory) == "" || strings.ContainsRune(c.Server.WebappDirectory, '\x00') {
		add("server.webapp_directory", problem("path"))
	}
	validateServerTLS(c.Server, add)
	validateMetrics(c.Metrics, c.Server, add)
	validateTracing(c.Tracing, add)
	validateServerLimits(c.Server, add)

	validateDatabase(c.Database, add)
	validateCache(c.Cache, add)
	validateCluster(c.Cluster, add)
	validateMail(c.Mail, add)
	validateVFS(c.VFS, add)
	if c.FileContent.MaximumConcurrentOperations < 1 {
		add("file_content.maximum_concurrent_operations", problem("positive"))
	}
	if c.Cluster.Backend == "memberlist" {
		if c.Cache.Backend != "redis" {
			add("cache.backend", problem("redis_for_cluster"))
		}
		if c.VFS.Backend == "local" {
			add("vfs.backend", problem("shared_storage_for_cluster"))
		}
	}
	validateAuthentication(c.Authentication, add)
	validateBootstrap(c.Server, c.Authentication.Bootstrap, add)
	validateSecretKeySeparation(c, add)
	if !model.IsLocale(c.Localization.DefaultLocale) {
		add("localization.default_locale", problem("language"))
	}

	validateLog(c.Log, add)
	validatePlugins(c.Plugins, add)
	validateExecution(c.Execution, add)
	validateAssistant(c.Assistant, add)

	if len(fields) != 0 {
		return &ValidationError{Fields: fields}
	}
	return nil
}

func validHostPort(address string) bool {
	host, portText, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return false
	}
	port, err := strconv.Atoi(portText)
	return err == nil && port >= 1 && port <= 65535
}

func validMailbox(value string) bool {
	address, err := netmail.ParseAddress(value)
	return err == nil && address.Name == "" && address.Address == value
}

func validateListenAddress(address string, add func(string, message)) {
	validateTCPListenAddress("server.listen_address", address, true, add)
}

func validateTCPListenAddress(
	field string,
	address string,
	allowEphemeralPort bool,
	add func(string, message),
) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		add(field, problem("host_port"))
		return
	}
	if strings.ContainsAny(host, "\r\n") {
		add(field, problem("invalid_characters"))
	}
	port, err := strconv.Atoi(portText)
	minimumPort := 1
	if allowEphemeralPort {
		minimumPort = 0
	}
	if err != nil || port < minimumPort || port > 65535 {
		add(field, problemWith("port_between", "Minimum", strconv.Itoa(minimumPort)))
	}
}

func isLiteralLoopbackListenAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isLoopbackPublicURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := parsed.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
