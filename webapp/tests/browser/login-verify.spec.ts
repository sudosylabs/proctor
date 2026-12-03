// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { expect, test } from "@playwright/test";

const factorPath = "**/api/v1/auth/external/second-factor";

for (const [returnTo, destination] of [
  ["/account/security?tab=two-step#methods", "/account/security?tab=two-step#methods"],
  ["/.//other.example", "//other.example"],
  ["//other.example", "/authorization/complete"],
] as const) {
  test(`external MFA completion for ${returnTo} stays on the installation origin`, async ({ page }) => {
    await page.route("**/api/v1/discovery", route => route.fulfill({ json: {} }));
    await page.route(factorPath, async route => {
      if (route.request().method() === "GET") {
        await route.fulfill({ json: {
          purpose: "login", user_display_name: "Ada Candidate",
          provider_display_name: "University SSO", expires_at: "2030-01-01T00:00:00Z",
        } });
      } else {
        expect(route.request().postDataJSON()).toEqual({ code: "123456" });
        await route.fulfill({ json: { return_to: returnTo } });
      }
    });
    await page.goto("/login/verify");
    const origin = new URL(page.url()).origin;
    await page.locator("#security-code").fill("123456");
    await page.getByRole("button", { name: "Verify", exact: true }).click();
    await expect(page).toHaveURL(origin + destination);
    expect(new URL(page.url()).origin).toBe(origin);
  });
}
