// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import {auditAssetRegistry} from './asset-registry.mjs';

const result = await auditAssetRegistry({publication: process.argv.includes('--publication')});

if (result.failures.length > 0) {
  console.error(result.failures.join('\n'));
  process.exitCode = 1;
} else {
  const {assets, files, references} = result.counts;
  console.log(`Governed assets are valid: ${assets} registered, ${files} present, ${references} referenced`);
}
