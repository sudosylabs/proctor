// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { catalogs } from "../generated/i18n/catalogs";

export type MessageID = keyof typeof catalogs.en;

export function message(
  id: MessageID,
  values: Readonly<Record<string, string>> = {},
): string {
  // Substitute once. User-provided text may itself contain placeholders
  // or replacement syntax such as $&.
  return catalogs.en[id].replace(/\{\{\.(\w+)\}\}/g, (token, name: string) =>
    Object.hasOwn(values, name) ? values[name] ?? token : token,
  );
}
