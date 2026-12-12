// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { expect, it } from "vitest";

import { message } from "./messages";

it("preserves replacement syntax and placeholder-like names literally", () => {
  const provider = "Campus $& $' $` $$ $1 {{.Name}}";
  expect(message("webapp.login.provider.continue", { Provider: provider, Name: "Other" }))
    .toBe(`Continue with ${provider}`);
});
