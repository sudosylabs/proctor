// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { expect, test } from "@playwright/test";

import { administratorSession, invitedAccount } from "./support/api";
import { expectSignedIn, submitCredentials } from "./support/browser";
import { serverURL } from "./support/environment";

const logoutPath = "/api/v1/auth/logout";
const refreshPath = "/api/v1/auth/refresh";

for (const scenario of ["ordinary", "offline", "inactive", "csrf", "no-refresh"] as const) {
  test(`sign out without the access cookie (${scenario})`, async ({ page, context }) => {
    const account = await invitedAccount();
    const admin = await administratorSession();
    const sessionsPath = `/api/v1/users/${account.userID}/sessions`;
    await submitCredentials(page, account.username, account.password);
    await expectSignedIn(page);
    const active = await admin.get(sessionsPath);
    expect(active.status()).toBe(200);
    const { items } = await active.json() as { items: Array<{ id: string; client_type: string }> };
    expect(items).toEqual([expect.objectContaining({ client_type: "web" })]);
    const [session] = items;

    await page.goto("/account/security");
    const button = page.getByRole("button", { name: "Sign out", exact: true });
    await expect(button).toBeVisible();
    await context.clearCookies({ name: "PROCTOR_ACCESS" });
    const surviving = (await context.cookies()).filter(cookie => cookie.name.startsWith("PROCTOR_"));
    expect(surviving.map(cookie => cookie.name).sort()).toEqual([
      "PROCTOR_CSRF", "PROCTOR_CSRF_BINDING", "PROCTOR_REFRESH",
    ]);
    const csrf = surviving.find(cookie => cookie.name === "PROCTOR_CSRF")!;

    if (scenario === "no-refresh") {
      await context.clearCookies({ name: /^PROCTOR_/ });
      const refused = page.waitForResponse(response => new URL(response.url()).pathname === refreshPath);
      await button.click();
      const response = await refused;
      expect(response.status()).toBe(401);
      expect((await response.json()).code).toBe("authentication.required");
      await expect(page).toHaveURL(`${serverURL}/login`);
      expect((await context.cookies()).filter(cookie => cookie.name.startsWith("PROCTOR_"))).toEqual([]);
      expect((await admin.delete(`${sessionsPath}/${session.id}`)).status()).toBe(204);
      return;
    }
    if (scenario === "inactive") {
      const revoked = await admin.delete(`${sessionsPath}/${session.id}`);
      expect(revoked.status()).toBe(204);
    }
    if (scenario === "offline") {
      await context.setOffline(true);
      await button.click();
      await expect(page.getByRole("status").filter({ hasText: "Couldn’t sign out. Try again." })).toBeVisible();
      await expect(page).toHaveURL(`${serverURL}/account/security`);
      await context.setOffline(false);
    }
    if (scenario === "csrf") {
      await context.clearCookies({ name: csrf.name });
      const refused = page.waitForResponse(response => new URL(response.url()).pathname === refreshPath);
      await button.click();
      expect((await refused).status()).toBe(403);
      await expect(page.getByRole("status").filter({ hasText: "Couldn’t sign out. Try again." })).toBeVisible();
      await expect(page).toHaveURL(`${serverURL}/account/security`);
      await context.addCookies([csrf]);
    }

    const responses: Array<[string, number]> = [];
    page.on("response", response => {
      const path = new URL(response.url()).pathname;
      if (path === logoutPath || path === refreshPath) responses.push([path, response.status()]);
    });
    await button.click();
    await expect(page).toHaveURL(`${serverURL}/login`);
    expect(responses).toEqual(scenario === "inactive"
      ? [[logoutPath, 401], [refreshPath, 401]]
      : [[logoutPath, 401], [refreshPath, 200], [logoutPath, 204]]);
    expect((await context.cookies()).filter(cookie => cookie.name.startsWith("PROCTOR_"))).toEqual([]);

    const list = await admin.get(`${sessionsPath}?include_revoked=true`);
    expect(list.status()).toBe(200);
    expect((await list.json()).items).toEqual(expect.arrayContaining([expect.objectContaining({
      id: session.id, revoked_at: expect.any(String),
      revocation_reason_code: scenario === "inactive" ? "administrator_session" : "user_logout",
    })]));
    await context.addCookies(surviving);
    const refresh = await page.request.post(refreshPath, { headers: { "X-Proctor-CSRF-Token": csrf.value } });
    expect(refresh.status()).toBe(401);
    expect((await refresh.json()).code).toBe("authentication.token_invalid");
  });
}
