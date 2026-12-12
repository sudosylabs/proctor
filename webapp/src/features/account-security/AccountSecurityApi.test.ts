// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, describe, expect, it, vi } from "vitest";

import { apiClient } from "../../api/client";
import { apiResult } from "../../test/ApiClientTestAdapter";
import {
  activateAuthenticator, beginAuthenticatorSetup, challengeSession, disableAuthenticator,
  regenerateRecoveryCodes, requestSecurityContext, signOutSecuritySession,
} from "./AccountSecurityApi";

const context = {
  enabled: false, pending: false, recovery_codes_remaining: 0, recovery_codes_total: 10, recent_authentication_minutes: 15,
  service_enabled: true, mfa_recovery_required: false, mfa_enrollment_required: false,
  authentication_method: "password", authentication_strength: "single_factor", recently_authenticated: true,
};

afterEach(() => vi.restoreAllMocks());

describe("bounded account security context", () => {
  it("reads recovery context even when the institution disables the service", async () => {
    const get = vi.spyOn(apiClient, "GET").mockResolvedValue(apiResult(200, {
      data: { ...context, service_enabled: false, mfa_recovery_required: true },
    }));
    await expect(requestSecurityContext()).resolves.toMatchObject({
      kind: "ready", context: { serviceEnabled: false, recoveryRequired: true, authenticationMethod: "password" },
    });
    expect(get).toHaveBeenCalledWith("/api/v1/users/me/mfa");
  });

  it("reads the institution's two-step requirement as its own restriction", async () => {
    vi.spyOn(apiClient, "GET").mockResolvedValue(apiResult(200, { data: { ...context, mfa_enrollment_required: true } }));
    await expect(requestSecurityContext()).resolves.toMatchObject({
      kind: "ready", context: { recoveryRequired: false, enrollmentRequired: true },
    });
  });

  it("binds the status to its User ID without requiring a profile", async () => {
    vi.spyOn(apiClient, "GET").mockResolvedValue(apiResult(200, { data: { ...context, user_id: "student-one" } }));
    await expect(requestSecurityContext()).resolves.toMatchObject({
      kind: "ready", context: { userID: "student-one" },
    });
  });

  it("fails closed for incomplete and malformed status projections", async () => {
    const get = vi.spyOn(apiClient, "GET");
    for (const data of [undefined, {}, { ...context, user_id: "" }, { ...context, service_enabled: undefined },
      { ...context, mfa_recovery_required: "false" }, { ...context, mfa_enrollment_required: undefined },
      { ...context, recovery_codes_remaining: -1 },
      { ...context, pending_expires_at: Infinity }, { ...context, authentication_method: "" }]) {
      get.mockResolvedValue(apiResult(200, { data }));
      await expect(requestSecurityContext()).resolves.toEqual({ kind: "unavailable" });
    }
    get.mockResolvedValue(apiResult(401, { problemCode: "authentication.required" }));
    await expect(requestSecurityContext()).resolves.toEqual({ kind: "no_session" });
  });
});

describe("explicit MFA mutations", () => {
  it("keeps the matching provisioning URI with the setup key and expiry", async () => {
    const provisioningURI = "otpauth://totp/Proctor:preview?secret=SETUPKEY&issuer=Proctor";
    const post = vi.spyOn(apiClient, "POST").mockResolvedValue(apiResult(201, {
      data: { secret: "SETUPKEY", provisioning_uri: provisioningURI, expires_at: "2030-03-17T17:46:40Z" },
    }));
    await expect(beginAuthenticatorSetup()).resolves.toEqual({ kind: "success", setup: { secret: "SETUPKEY", provisioningURI, expiresAt: "2030-03-17T17:46:40Z" } });
    expect(post).toHaveBeenCalledOnce();
    post.mockResolvedValue(apiResult(201, { data: { secret: "SETUPKEY", expires_at: 1_900_000_000_000 } }));
    await expect(beginAuthenticatorSetup()).resolves.toEqual({ kind: "unavailable" });
  });

  it.each([
    undefined, "", "https://example.test/qr?secret=SETUPKEY", "otpauth://hotp/Proctor?secret=SETUPKEY",
    "otpauth://totp/Proctor?secret=DIFFERENT", "otpauth://totp/Proctor?secret=SETUPKEY&secret=OTHER",
    "otpauth://totp/Proctor?secret=SETUPKEY&digits=8", "otpauth://totp/Proctor?secret=SETUPKEY&period=60",
    "otpauth://totp/Proctor?secret=SETUPKEY&algorithm=SHA256", "otpauth://totp/?secret=SETUPKEY",
    "otpauth://user:password@totp/Proctor?secret=SETUPKEY", "otpauth://totp/Proctor?secret=SETUPKEY#fragment",
    `otpauth://totp/${"a".repeat(2048)}?secret=SETUPKEY`,
  ])("rejects an unusable or mismatched provisioning URI: %s", async (provisioning_uri) => {
    vi.spyOn(apiClient, "POST").mockResolvedValue(apiResult(201, {
      data: { secret: "SETUPKEY", provisioning_uri, expires_at: "2030-03-17T17:46:40Z" },
    }));
    await expect(beginAuthenticatorSetup()).resolves.toEqual({ kind: "unavailable" });
  });

  it("requires a bounded unique code set in an exact activation or regeneration success", async () => {
    const post = vi.spyOn(apiClient, "POST");
    for (const action of [() => activateAuthenticator("123456"), regenerateRecoveryCodes]) {
      post.mockResolvedValue(apiResult(200, { data: { recovery_codes: ["code-one", "code-two"] } }));
      await expect(action()).resolves.toEqual({ kind: "success", codes: ["code-one", "code-two"] });
      for (const recovery_codes of [[], [""], [123], ["same", "same"], Array.from({ length: 101 }, (_, i) => `code-${i}`)]) {
        post.mockResolvedValue(apiResult(200, { data: { recovery_codes } }));
        await expect(action()).resolves.toEqual({ kind: "unavailable" });
      }
      post.mockResolvedValue(apiResult(204));
      await expect(action()).resolves.toEqual({ kind: "unavailable" });
      post.mockRejectedValue(new Error("response was lost"));
      await expect(action()).resolves.toEqual({ kind: "unavailable" });
    }
  });

  it("passes recovery codes unchanged and requires a Web Session for challenge success", async () => {
    const post = vi.spyOn(apiClient, "POST").mockResolvedValue(apiResult(200, { data: { id: "session", client_type: "web" } }));
    await expect(challengeSession("ABCD-EFGH")).resolves.toEqual({ kind: "success" });
    expect(post).toHaveBeenCalledWith("/api/v1/users/me/mfa/challenge", { body: { code: "ABCD-EFGH" } });
    post.mockResolvedValue(apiResult(200, { data: { id: "session", client_type: "desktop" } }));
    await expect(challengeSession("ABCD-EFGH")).resolves.toEqual({ kind: "unavailable" });
  });

  it.each([
    ["authentication.reauthentication_required", "primary_required"],
    ["authentication.strong_required", "strong_required"],
    ["authentication.mfa.code_invalid", "invalid_code"],
    ["authentication.mfa.disabled", "disabled"],
    ["authentication.mfa.conflict", "conflict"],
    ["authentication.mfa.not_found", "conflict"],
    ["authentication.rate_limited", "rate_limited"],
    ["untrusted.server.detail", "unavailable"],
  ])("maps %s without forwarding server text", async (problemCode, kind) => {
    vi.spyOn(apiClient, "POST").mockResolvedValue(apiResult(403, { problemCode }));
    await expect(activateAuthenticator("123456")).resolves.toEqual({ kind });
  });

  it("accepts only the declared no-content disable success", async () => {
    const post = vi.spyOn(apiClient, "POST").mockResolvedValue(apiResult(204));
    await expect(disableAuthenticator()).resolves.toEqual({ kind: "success" });
    post.mockResolvedValue(apiResult(200));
    await expect(disableAuthenticator()).resolves.toEqual({ kind: "unavailable" });
  });
});

describe("account security status facts", () => {
  it("reads the password change, recovery total, and recent window", async () => {
    vi.spyOn(apiClient, "GET").mockResolvedValue(apiResult(200, { data: {
      ...context, password_changed_at: "2026-07-01T09:30:00Z", recently_authenticated_until: "2026-08-18T12:14:00Z",
    } }));
    await expect(requestSecurityContext()).resolves.toMatchObject({ kind: "ready", context: {
      passwordChangedAt: "2026-07-01T09:30:00Z", recoveryCodesTotal: 10, recentAuthenticationMinutes: 15,
      recentlyAuthenticatedUntil: "2026-08-18T12:14:00Z",
    } });
  });

  it("omits absent facts and rejects malformed ones", async () => {
    const get = vi.spyOn(apiClient, "GET").mockResolvedValue(apiResult(200, { data: context }));
    const ready = await requestSecurityContext();
    expect(ready.kind === "ready" && "passwordChangedAt" in ready.context).toBe(false);
    for (const data of [
      { ...context, recovery_codes_total: -1 },
      { ...context, recent_authentication_minutes: undefined },
      { ...context, password_changed_at: "yesterday" },
      { ...context, recently_authenticated_until: 5 },
    ]) {
      get.mockResolvedValue(apiResult(200, { data }));
      await expect(requestSecurityContext()).resolves.toEqual({ kind: "unavailable" });
    }
  });
});


describe("signing out with a surviving refresh credential", () => {
  const absent = () => apiResult(401, { problemCode: "authentication.required" });

  it("refreshes once and then retries logout in order", async () => {
    const post = vi.spyOn(apiClient, "POST")
      .mockResolvedValueOnce(absent())
      .mockResolvedValueOnce(apiResult(200))
      .mockResolvedValueOnce(apiResult(204));
    await expect(signOutSecuritySession()).resolves.toEqual({ kind: "success" });
    expect(post).toHaveBeenCalledTimes(3);
    expect(post).toHaveBeenNthCalledWith(1, "/api/v1/auth/logout");
    expect(post).toHaveBeenNthCalledWith(2, "/api/v1/auth/refresh");
    expect(post).toHaveBeenNthCalledWith(3, "/api/v1/auth/logout");
  });

  it.each(["authentication.required", "authentication.token_invalid"])(
    "finishes sign-out when refresh returns %s", async (problemCode) => {
      const post = vi.spyOn(apiClient, "POST")
        .mockResolvedValueOnce(absent())
        .mockResolvedValueOnce(apiResult(401, { problemCode }));
      await expect(signOutSecuritySession()).resolves.toEqual({ kind: "success" });
      expect(post).toHaveBeenCalledTimes(2);
    },
  );

  it.each([
    [403, "authentication.csrf.invalid", "unavailable"],
    [500, "authentication.internal", "unavailable"],
  ])("returns a failure for refresh status %s and code %s", async (status, problemCode, kind) => {
    const post = vi.spyOn(apiClient, "POST")
      .mockResolvedValueOnce(absent())
      .mockResolvedValueOnce(apiResult(status, { problemCode }));
    await expect(signOutSecuritySession()).resolves.toEqual({ kind });
    expect(post).toHaveBeenCalledTimes(2);
  });

  it("requires the retried logout to succeed", async () => {
    vi.spyOn(apiClient, "POST")
      .mockResolvedValueOnce(absent())
      .mockResolvedValueOnce(apiResult(200))
      .mockResolvedValueOnce(apiResult(500, { problemCode: "authentication.internal" }));
    await expect(signOutSecuritySession()).resolves.toEqual({ kind: "unavailable" });
  });
});
