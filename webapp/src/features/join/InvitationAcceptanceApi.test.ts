// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { afterEach, describe, expect, it, vi } from "vitest";

import { apiClient } from "../../api/client";
import { apiResult } from "../../test/ApiClientTestAdapter";
import {
  acceptInvitationAccount,
  acceptInvitationSession,
  startInvitation,
  type InvitationAccountSubmission,
} from "./InvitationApi";

const acceptance = {
  invitation_id: "invitation-id",
  user_id: "user-id",
  replayed: false,
};

const submission: InvitationAccountSubmission = {
  firstName: "Ada",
  handle: "transaction-handle",
  lastName: "Lovelace",
  password: "password",
  username: "ada",
};

describe("acceptInvitationAccount", () => {
  afterEach(() => vi.restoreAllMocks());

  it("requires the declared response and validates its body", async () => {
    const post = vi.spyOn(apiClient, "POST");
    post.mockResolvedValue(apiResult(200, { data: acceptance }));
    await expect(acceptInvitationAccount(submission)).resolves.toEqual({
      kind: "accepted",
    });

    for (const data of [undefined, {}, { ...acceptance, replayed: "no" }]) {
      post.mockResolvedValue(apiResult(200, { data }));
      await expect(acceptInvitationAccount(submission)).resolves.toEqual({
        kind: "unavailable",
      });
    }
  });

  it.each([
    ["invitation.invalid", "details_invalid"],
    ["invitation.user_invalid", "details_invalid"],
    ["authentication.rate_limited", "rate_limited"],
    ["unexpected.code", "unavailable"],
  ])("maps %s to %s", async (problemCode, kind) => {
    vi.spyOn(apiClient, "POST").mockResolvedValue(
      apiResult(400, { problemCode }),
    );
    await expect(acceptInvitationAccount(submission)).resolves.toEqual({ kind });
  });

  it.each([
    ["authentication.password.invalid", "length"],
    ["authentication.password.pattern_invalid", "pattern"],
    ["authentication.password.common_invalid", "common"],
    ["authentication.password.identity_invalid", "identity"],
  ])("maps %s to a %s password rejection", async (problemCode, reason) => {
    vi.spyOn(apiClient, "POST").mockResolvedValue(
      apiResult(400, { problemCode }),
    );
    await expect(acceptInvitationAccount(submission)).resolves.toEqual({
      kind: "password_rejected",
      reason,
    });
  });

  it("fails safely when the request rejects", async () => {
    vi.spyOn(apiClient, "POST").mockRejectedValue(new Error("offline"));
    await expect(acceptInvitationAccount(submission)).resolves.toEqual({
      kind: "unavailable",
    });
  });
});

describe("acceptInvitationSession", () => {
  afterEach(() => vi.restoreAllMocks());

  it("validates success bodies", async () => {
    const post = vi.spyOn(apiClient, "POST");
    post.mockResolvedValue(apiResult(200, { data: acceptance }));
    await expect(acceptInvitationSession("handle")).resolves.toEqual({
      kind: "accepted",
    });

    post.mockResolvedValue(apiResult(200, { data: {} }));
    await expect(acceptInvitationSession("handle")).resolves.toEqual({
      kind: "unavailable",
    });
  });

  it.each([
    ["authentication.required", "session_required"],
    ["authentication.token_invalid", "session_required"],
    ["unexpected.code", "unavailable"],
  ])("maps %s to %s", async (problemCode, kind) => {
    vi.spyOn(apiClient, "POST").mockResolvedValue(
      apiResult(401, { problemCode }),
    );
    await expect(acceptInvitationSession("handle")).resolves.toEqual({ kind });
  });

  it("fails safely when the request rejects", async () => {
    vi.spyOn(apiClient, "POST").mockRejectedValue(new Error("offline"));
    await expect(acceptInvitationSession("handle")).resolves.toEqual({
      kind: "unavailable",
    });
  });
});

describe("startInvitation", () => {
  afterEach(() => vi.restoreAllMocks());

  const started = {
    handle: "transaction-handle",
    purpose: "student_class",
    requirement: "account",
    expires_at: "2026-08-01T00:00:00Z",
    email: "ada@example.edu",
    class_display_name: "Biology 101",
  };

  it("accepts the invited address and a student Class name", async () => {
    vi.spyOn(apiClient, "POST").mockResolvedValue(apiResult(201, { data: started }));
    await expect(startInvitation("claim")).resolves.toEqual({ kind: "ready", transaction: started });
  });

  it.each([
    [{ ...started, email: undefined }],
    [{ ...started, email: " " }],
    [{ ...started, class_display_name: 42 }],
    [{ ...started, purpose: "teacher_academic_unit" }],
  ])("treats an incomplete or mismatched projection as unavailable", async (data) => {
    vi.spyOn(apiClient, "POST").mockResolvedValue(apiResult(201, { data }));
    await expect(startInvitation("claim")).resolves.toEqual({ kind: "unavailable" });
  });
});
