// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"fmt"
	"strings"
	"time"
)

type LogTarget struct {
	Name       string `json:"Name" help:"-"`
	Type       string `json:"Type" help:"-"`
	Level      string `json:"Level"`
	Format     string `json:"Format"`
	File       string `json:"File"`
	QueueSize  int    `json:"QueueSize" help:"-"`
	MaxSizeMB  int    `json:"MaxSizeMB"`
	MaxAgeDays int    `json:"MaxAgeDays"`
	MaxBackups int    `json:"MaxBackups"`
	Compress   bool   `json:"Compress" help:"-"`
}

type Log struct {
	MaxFieldBytes   int         `json:"MaxFieldBytes"`
	QueueSize       int         `json:"QueueSize"`
	EnqueueTimeout  Duration    `json:"EnqueueTimeout"`
	FlushTimeout    Duration    `json:"FlushTimeout" help:"-"`
	ShutdownTimeout Duration    `json:"ShutdownTimeout" help:"-"`
	Targets         []LogTarget `json:"Targets" help:"-"`
}

func validateLog(log Log, add func(string, message)) {
	if log.MaxFieldBytes < 256 || log.MaxFieldBytes > 1<<20 {
		add("log.max_field_bytes", between("256", "1048576"))
	}
	if log.QueueSize < 1 || log.QueueSize > 1<<20 {
		add("log.queue_size", between("1", "1048576"))
	}

	for _, timeout := range []struct {
		path  string
		value time.Duration
	}{
		{path: "log.enqueue_timeout", value: log.EnqueueTimeout.Duration},
		{path: "log.flush_timeout", value: log.FlushTimeout.Duration},
		{path: "log.shutdown_timeout", value: log.ShutdownTimeout.Duration},
	} {
		if timeout.value <= 0 || timeout.value > time.Minute {
			add(timeout.path, problemWith("positive_at_most", "Maximum", "1m"))
		}
	}

	if len(log.Targets) == 0 {
		add("log.targets", problem("at_least_one_item"))
	}

	names := make(map[string]struct{}, len(log.Targets))
	for index, target := range log.Targets {
		prefix := fmt.Sprintf("log.targets[%d]", index)
		if target.Name == "" {
			add(prefix+".name", problem("required"))
		} else if _, exists := names[target.Name]; exists {
			add(prefix+".name", problem("unique"))
		} else {
			names[target.Name] = struct{}{}
		}

		if target.QueueSize < 1 || target.QueueSize > 1<<20 {
			add(prefix+".queue_size", between("1", "1048576"))
		}

		switch strings.ToLower(target.Type) {
		case "console":
			if target.File != "" {
				add(prefix+".file", problem("console_no_file"))
			}
		case "file":
			if target.File == "" {
				add(prefix+".file", problem("required_for_file_target"))
			} else if strings.ContainsAny(target.File, "\x00\r\n") {
				add(prefix+".file", problem("invalid_characters"))
			}

			if target.MaxSizeMB < 1 || target.MaxSizeMB > 10240 {
				add(prefix+".max_size_mb", between("1", "10240"))
			}
			if target.MaxAgeDays < 0 || target.MaxAgeDays > 3650 {
				add(prefix+".max_age_days", between("0", "3650"))
			}
			if target.MaxBackups < 0 || target.MaxBackups > 10000 {
				add(prefix+".max_backups", between("0", "10000"))
			}
		default:
			add(prefix+".type", oneOf("console", "file"))
		}

		switch strings.ToLower(target.Level) {
		case "trace", "debug", "info", "warn", "error":
		default:
			add(prefix+".level", oneOf("trace", "debug", "info", "warn", "error"))
		}

		switch strings.ToLower(target.Format) {
		case "text", "json":
		default:
			add(prefix+".format", oneOf("text", "json"))
		}
	}
}
