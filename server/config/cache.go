// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package config

import (
	"fmt"
)

type CacheRedis struct {
	Addresses      []string `json:"Addresses"`
	Username       string   `json:"Username" help:"-"`
	Password       string   `json:"Password" secret:"Addresses,Username,TLS" help:"-"`
	Database       int      `json:"Database" help:"-"`
	TLS            bool     `json:"TLS"`
	ConnectTimeout Duration `json:"ConnectTimeout" help:"-"`
}

// CacheMemory bounds the process-local cache. MaxBytes counts key and encoded
// value bytes only, not implementation overhead. MaxCounters bounds the
// rate-limit counters, which are never evicted: when all are live a new one is
// refused and the guarded action fails closed.
type CacheMemory struct {
	MaxEntries  int   `json:"MaxEntries"`
	MaxBytes    int64 `json:"MaxBytes"`
	MaxCounters int   `json:"MaxCounters"`
}

type Cache struct {
	Backend   string      `json:"Backend"`
	Namespace string      `json:"Namespace"`
	Memory    CacheMemory `json:"Memory"`
	Redis     CacheRedis  `json:"Redis"`
}

func validateNamespace(field, namespace string, add func(string, message)) {
	if len(namespace) == 0 || len(namespace) > 128 {
		add(field, problemWith("text_length", "Minimum", "1", "Maximum", "128"))
		return
	}

	for _, character := range namespace {
		if (character < 'a' || character > 'z') &&
			(character < 'A' || character > 'Z') &&
			(character < '0' || character > '9') &&
			character != '.' &&
			character != '_' &&
			character != '-' {
			add(field, problem("invalid_characters"))
			return
		}
	}
}

func validateCache(cache Cache, add func(string, message)) {
	switch cache.Backend {
	case "memory":
		if cache.Memory.MaxEntries < 1 || cache.Memory.MaxEntries > 1_000_000 {
			add("cache.memory.max_entries", between("1", "1000000"))
		}
		if cache.Memory.MaxBytes < 1<<20 || cache.Memory.MaxBytes > 1<<30 {
			add("cache.memory.max_bytes", between("1048576", "1073741824"))
		}
		if cache.Memory.MaxCounters < 1 || cache.Memory.MaxCounters > 1_000_000 {
			add("cache.memory.max_counters", between("1", "1000000"))
		}
	case "redis":
		if len(cache.Redis.Addresses) == 0 {
			add("cache.redis.addresses", problem("at_least_one_item"))
		}

		for index, address := range cache.Redis.Addresses {
			if !validHostPort(address) {
				add(fmt.Sprintf("cache.redis.addresses[%d]", index), problem("host_port"))
			}
		}

		if cache.Redis.Database < 0 {
			add("cache.redis.database", problem("not_negative"))
		}
		if cache.Redis.ConnectTimeout.Duration <= 0 {
			add("cache.redis.connect_timeout", problem("positive"))
		}
	default:
		add("cache.backend", oneOf("memory", "redis"))
	}

	validateNamespace("cache.namespace", cache.Namespace, add)
}
