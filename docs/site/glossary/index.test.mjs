// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import test from 'node:test';

import {
  auditGlossary,
  parseGlossary,
  renderGlossaryData,
  renderGlossaryPage,
} from './index.mjs';

test('the tracked glossary is current and valid', async () => {
  assert.deepEqual(await auditGlossary(), []);
});

test('the glossary skill produces the complete canonical vocabulary', async () => {
  const terms = parseGlossary(
    await readFile(
      new URL('../../glossary.md', import.meta.url),
      'utf8',
    ),
  );
  assert(terms.length > 0);
  assert.equal(terms[0].id, 'installation');
  for (const term of terms) {
    for (const field of ['id', 'term', 'section', 'definition']) {
      assert.equal(typeof term[field], 'string', `${term.id} ${field}`);
      assert(term[field].length > 0, `${term.id} ${field}`);
    }
  }
  assert(terms.some((term) => term.id === 'participation-lease'));
  assert(terms.some((term) => term.id === 'personal-access-token'));
  assert(terms.some((term) => term.id === 'institution-retention-policy'));
});

test('renderers name the authority and remain deterministic', () => {
  const terms = parseGlossary(
    '## Identity\n\n**Principal**:\nThe identity acting now.\n_Avoid_: User\n',
  );
  assert.match(
    renderGlossaryData(terms),
    /Generated from docs\/glossary\.md/,
  );
  assert.match(renderGlossaryPage(1), /These 1 definitions/);
});

test('duplicate normalized term identifiers are rejected', () => {
  assert.throws(
    () =>
      parseGlossary(
        '## Identity\n\n**User Token**:\nFirst.\n_Avoid_: Session\n\n**User-token**:\nSecond.\n_Avoid_: Session\n',
      ),
    /duplicate glossary identifier user-token/,
  );
});
