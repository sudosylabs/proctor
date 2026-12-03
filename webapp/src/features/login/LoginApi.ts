// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { apiClient } from "../../api/client";
import { readProblemValue } from "../../api/problem";

export interface LocalLoginSubmission {
  loginID: string;
  mfaCode?: string;
  password: string;
}

export type LocalLoginResult =
  | { kind: "authenticated" }
  | { kind: "recovery_required" }
  | { kind: "enrollment_required" }
  | { kind: "mfa_required" }
  | { kind: "mfa_invalid" }
  | { kind: "invalid_credentials" }
  | { kind: "mfa_unavailable" }
  | { kind: "session_limit" }
  | { kind: "rate_limited" }
  | { kind: "unavailable" };

export type AuthenticateLocal = (
  submission: LocalLoginSubmission,
) => Promise<LocalLoginResult>;

export const authenticateLocal: AuthenticateLocal = async (submission) => {
  try {
    const { data, error, response } = await apiClient.POST("/api/v1/auth/login", {
      body: {
        login_id: submission.loginID,
        password: submission.password,
        client_type: "web",
        ...(submission.mfaCode === undefined
          ? {}
          : { mfa_code: submission.mfaCode }),
      },
    });
    if (
      response.status === 200 &&
      isRecord(data) &&
      isRecord(data.session) &&
      typeof data.session.id === "string" &&
      data.session.client_type === "web"
    ) {
      if ((data.session.mfa_recovery_required !== undefined && typeof data.session.mfa_recovery_required !== "boolean") ||
        (data.session.mfa_enrollment_required !== undefined && typeof data.session.mfa_enrollment_required !== "boolean")) {
        return { kind: "unavailable" };
      }
      if (data.session.mfa_recovery_required === true) return { kind: "recovery_required" };
      return { kind: data.session.mfa_enrollment_required === true ? "enrollment_required" : "authenticated" };
    }

    // Credential failures stay one undifferentiated outcome so the page cannot
    // reveal whether the identifier, password, User state or policy was the cause.
    switch (readProblemValue(error)?.code) {
      case "authentication.mfa.required":
        return { kind: "mfa_required" };
      case "authentication.mfa.code_invalid":
        return { kind: "mfa_invalid" };
      case "authentication.credentials_invalid":
        return { kind: "invalid_credentials" };
      case "authentication.mfa.unavailable":
        return { kind: "mfa_unavailable" };
      case "authentication.sessions.maximum_reached":
        return { kind: "session_limit" };
      case "authentication.rate_limited":
        return { kind: "rate_limited" };
      default:
        return { kind: "unavailable" };
    }
  } catch {
    return { kind: "unavailable" };
  }
};

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
