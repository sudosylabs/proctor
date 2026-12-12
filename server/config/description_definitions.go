// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

type settingDefinition struct {
	Limits      SettingLimits
	VisibleWhen *SettingCondition
}

func settingRange(minimum, maximum float64) SettingLimits {
	return SettingLimits{Minimum: &minimum, Maximum: &maximum}
}

func settingEnum(values ...string) SettingLimits {
	return SettingLimits{AllowedValues: values}
}

func whenSetting(path string, values ...string) *SettingCondition {
	return &SettingCondition{Path: path, Values: values}
}

var settingDefinitions = map[string]settingDefinition{
	"Server.ListenAddress":      {Limits: SettingLimits{Format: "host:port"}},
	"Server.PublicURL":          {Limits: SettingLimits{Format: "url"}},
	"Server.DocumentationURL":   {Limits: SettingLimits{Format: "url"}},
	"Server.TLS.Mode":           {Limits: settingEnum("disabled", "static", "lets_encrypt")},
	"Server.TLS.CertificatePEM": {VisibleWhen: whenSetting("Server.TLS.Mode", "static")},
	"Server.TLS.PrivateKeyPEM":  {VisibleWhen: whenSetting("Server.TLS.Mode", "static")},
	"Server.TLS.LetsEncrypt.Email": {
		Limits:      SettingLimits{Format: "email"},
		VisibleWhen: whenSetting("Server.TLS.Mode", "lets_encrypt"),
	},
	"Server.TLS.LetsEncrypt.AcceptTermsOfService": {VisibleWhen: whenSetting("Server.TLS.Mode", "lets_encrypt")},
	"Server.TLS.HTTPListenAddress": {
		Limits:      SettingLimits{Format: "host:port"},
		VisibleWhen: whenSetting("Server.TLS.ForwardHTTPToHTTPS", "true"),
	},
	"Metrics.ListenAddress":            {Limits: SettingLimits{Format: "host:port"}},
	"Metrics.BearerToken":              {Limits: SettingLimits{MaximumLength: 512}},
	"Metrics.MaximumConcurrentScrapes": {Limits: settingRange(1, 32)},
	"Tracing.EndpointURL":              {Limits: SettingLimits{Format: "url"}},
	"Tracing.SampleRatio":              {Limits: settingRange(0, 1)},
	"Cache.Backend":                    {Limits: settingEnum("memory", "redis")},
	"Cache.Redis.Addresses":            {Limits: SettingLimits{Format: "host:port"}, VisibleWhen: whenSetting("Cache.Backend", "redis")},
	"Cluster.Backend":                  {Limits: settingEnum("local", "memberlist")},
	"Cluster.Memberlist.BindAddress": {
		Limits:      SettingLimits{Format: "host:port"},
		VisibleWhen: whenSetting("Cluster.Backend", "memberlist"),
	},
	"Cluster.Memberlist.SeedAddresses": {
		Limits:      SettingLimits{Format: "host:port"},
		VisibleWhen: whenSetting("Cluster.Backend", "memberlist"),
	},
	"Mail.Backend":                                             {Limits: settingEnum("smtp")},
	"Mail.FromAddress":                                         {Limits: SettingLimits{Format: "email"}},
	"Mail.SMTP.Address":                                        {Limits: SettingLimits{Format: "host:port"}, VisibleWhen: whenSetting("Mail.Backend", "smtp")},
	"Mail.SMTP.Username":                                       {VisibleWhen: whenSetting("Mail.Backend", "smtp")},
	"Mail.SMTP.Password":                                       {VisibleWhen: whenSetting("Mail.Backend", "smtp")},
	"VFS.Backend":                                              {Limits: settingEnum("local", "s3")},
	"VFS.Local.Root":                                           {VisibleWhen: whenSetting("VFS.Backend", "local")},
	"VFS.S3.Endpoint":                                          {Limits: SettingLimits{Format: "host:port"}, VisibleWhen: whenSetting("VFS.Backend", "s3")},
	"VFS.S3.Bucket":                                            {VisibleWhen: whenSetting("VFS.Backend", "s3")},
	"Authentication.Bootstrap.Secret":                          {Limits: SettingLimits{MaximumLength: 512}},
	"Authentication.External.LoginStateTTL":                    {Limits: SettingLimits{MinimumDuration: "1m", MaximumDuration: "30m"}},
	"Authentication.External.Providers[].ID":                   {Limits: SettingLimits{MaximumLength: 64}},
	"Authentication.External.Providers[].Type":                 {Limits: settingEnum(ExternalProtocolNames()...)},
	"Authentication.External.Providers[].DisplayName":          {Limits: SettingLimits{MaximumLength: 128}},
	"Authentication.External.Providers[].BaseURL":              {VisibleWhen: whenSetting("Authentication.External.Providers[].Type", ExternalProtocolCAS)},
	"Authentication.External.Providers[].ValidationPath":       {VisibleWhen: whenSetting("Authentication.External.Providers[].Type", ExternalProtocolCAS)},
	"Authentication.External.Providers[].Issuer":               {VisibleWhen: whenSetting("Authentication.External.Providers[].Type", ExternalProtocolOIDC)},
	"Authentication.External.Providers[].ClientID":             {VisibleWhen: whenSetting("Authentication.External.Providers[].Type", ExternalProtocolOIDC)},
	"Authentication.External.Providers[].Scopes":               {VisibleWhen: whenSetting("Authentication.External.Providers[].Type", ExternalProtocolOIDC)},
	"Authentication.External.Providers[].UseUserInfo":          {VisibleWhen: whenSetting("Authentication.External.Providers[].Type", ExternalProtocolOIDC)},
	"Authentication.External.Providers[].ClientSecret":         {VisibleWhen: whenSetting("Authentication.External.Providers[].Type", ExternalProtocolOIDC)},
	"Assistant.Providers[].Name":                               {Limits: SettingLimits{MaximumLength: 63}},
	"Assistant.Providers[].Kind":                               {Limits: settingEnum("openai_compatible", "openai_responses", "anthropic")},
	"Assistant.Providers[].BaseURL":                            {Limits: SettingLimits{Format: "url"}},
	"Assistant.Providers[].APIKey":                             {Limits: SettingLimits{MaximumLength: 8192}},
	"Assistant.Providers[].Timeout":                            {Limits: SettingLimits{MinimumDuration: "1s", MaximumDuration: "10m"}},
	"Assistant.Providers[].MaxResponseBytes":                   {Limits: settingRange(1024, 64<<20)},
	"Log.MaxFieldBytes":                                        {Limits: settingRange(256, 1<<20)},
	"Log.QueueSize":                                            {Limits: settingRange(1, 1<<20)},
	"Log.EnqueueTimeout":                                       {Limits: SettingLimits{MaximumDuration: "1m"}},
	"Log.FlushTimeout":                                         {Limits: SettingLimits{MaximumDuration: "1m"}},
	"Log.ShutdownTimeout":                                      {Limits: SettingLimits{MaximumDuration: "1m"}},
	"Log.Targets[].Type":                                       {Limits: settingEnum("console", "file")},
	"Log.Targets[].Level":                                      {Limits: settingEnum("trace", "debug", "info", "warn", "error")},
	"Log.Targets[].Format":                                     {Limits: settingEnum("text", "json")},
	"Log.Targets[].QueueSize":                                  {Limits: settingRange(1, 1<<20)},
	"Log.Targets[].File":                                       {VisibleWhen: whenSetting("Log.Targets[].Type", "file")},
	"Log.Targets[].MaxSizeMB":                                  {Limits: settingRange(1, 10240), VisibleWhen: whenSetting("Log.Targets[].Type", "file")},
	"Log.Targets[].MaxAgeDays":                                 {Limits: settingRange(0, 3650), VisibleWhen: whenSetting("Log.Targets[].Type", "file")},
	"Log.Targets[].MaxBackups":                                 {Limits: settingRange(0, 10000), VisibleWhen: whenSetting("Log.Targets[].Type", "file")},
	"Log.Targets[].Compress":                                   {VisibleWhen: whenSetting("Log.Targets[].Type", "file")},
	"Server.MaxHeaderBytes":                                    {Limits: settingRange(1024, 16777216)},
	"Server.MaxBodyBytes":                                      {Limits: settingRange(1024, 104857600)},
	"Mail.SMTP.MaxMessageBytes":                                {Limits: settingRange(MinimumMessageBytes, 104857600)},
	"Authentication.Password.ArgonSaltBytes":                   {Limits: settingRange(16, 64)},
	"Authentication.Password.ArgonKeyBytes":                    {Limits: settingRange(16, 64)},
	"Authentication.Sessions.RetiredRetention":                 {Limits: SettingLimits{MinimumDuration: "1h", MaximumDuration: "8760h"}},
	"Authentication.RecentAuthenticationTTL":                   {Limits: SettingLimits{MinimumDuration: "1m", MaximumDuration: "24h"}},
	"Authentication.LoginRateLimit.Window":                     {Limits: SettingLimits{MinimumDuration: "1s", MaximumDuration: "24h"}},
	"Authentication.LoginRateLimit.MaximumAccountFailureDelay": {Limits: SettingLimits{MinimumDuration: "250ms", MaximumDuration: "30s"}},
	"Authentication.AccountRecovery.EmailVerificationTTL":      {Limits: SettingLimits{MinimumDuration: "5m", MaximumDuration: "720h"}},
	"Authentication.AccountRecovery.PasswordResetTTL":          {Limits: SettingLimits{MinimumDuration: "5m", MaximumDuration: "24h"}},
	"Authentication.AccountRecovery.EmailChangeUndoTTL":        {Limits: SettingLimits{MinimumDuration: "1h", MaximumDuration: "168h"}},
	"Authentication.AccountRecovery.RateLimit.Window":          {Limits: SettingLimits{MinimumDuration: "1s", MaximumDuration: "24h"}},
	"Authentication.PersonalAccessTokens.MinimumLifetime":      {Limits: SettingLimits{MinimumDuration: "5m", MaximumDuration: "24h"}},
	"Authentication.MFA.SetupTTL":                              {Limits: SettingLimits{MinimumDuration: "1m", MaximumDuration: "1h"}},
}
