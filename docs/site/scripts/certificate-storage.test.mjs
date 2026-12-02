// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';

function publicDoc(path) {
  return readFileSync(new URL(`../../public/${path}.mdx`, import.meta.url), 'utf8');
}

test('operators can recover built-in TLS from a database backup and its settings key', () => {
  const tls = publicDoc('operator/tls-and-proxy');
  assert.match(tls, /\| `lets_encrypt` \|[^\n]+\| Yes, shared ACME cache \|/);

  const backups = publicDoc('operator/backup-restore-and-upgrade');
  assert.match(backups, /PostgreSQL backups include[^.]+ACME cache\./);
  assert.match(backups, /PROCTOR_SETTINGS_KEY[^.]+separately/);
  assert.doesNotMatch(backups, /CacheDirectory/);

  const reference = publicDoc('reference/configuration/server-and-metrics');
  assert.doesNotMatch(reference, /single node only|private key files must/);
  const security = publicDoc('security/keys-network');
  assert.match(security, /Let's Encrypt account and cache \| PostgreSQL shared by the installation/);
});
