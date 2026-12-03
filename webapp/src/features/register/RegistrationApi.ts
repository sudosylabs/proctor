// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { apiClient } from "../../api/client";
import { readProblemValue } from "../../api/problem";
import {
  requestPublicAccessDiscovery,
  type PublicAccessDiscovery,
  type PublicAccessDiscoveryResult,
} from "../../auth/PublicAccessDiscovery";
import { passwordRejection, type PasswordRejection } from "../../auth/passwordRejection";

export type Discovery = PublicAccessDiscovery;

export type RegistrationDiscoveryState =
  | { kind: "loading" }
  | { kind: "ready"; discovery: Discovery }
  | { kind: "setup"; discovery: Discovery }
  | { kind: "invitation_required"; discovery: Discovery }
  | { kind: "unavailable"; discovery?: Discovery }
  | { kind: "origin_mismatch" }
  | { kind: "failure" };

export interface RegistrationSubmission {
  email: string;
  firstName: string;
  lastName: string;
  username: string;
  password: string;
}

export type RegistrationSubmissionResult =
  | { kind: "accepted" }
  | { kind: "password_rejected"; reason: PasswordRejection }
  | { kind: "details_invalid" }
  | { kind: "invitation_required" }
  | { kind: "admission_unavailable" }
  | { kind: "rate_limited" }
  | { kind: "unavailable" };

export function resolveRegistrationDiscovery(
  result: PublicAccessDiscoveryResult,
): RegistrationDiscoveryState {
  if (result.kind === "unavailable") {
    return { kind: "failure" };
  }
  if (result.kind === "origin_mismatch") {
    return result;
  }
  const { discovery } = result;
  if (!discovery.initialized) {
    return { kind: "setup", discovery };
  }
  if (!discovery.capabilities.public_registration) {
    return { kind: "invitation_required", discovery };
  }
  return { kind: "ready", discovery };
}

// Requests discovery directly rather than through the shared page-lifetime
// result, because a rejection must be answered from the current policy.
export async function requestRegistrationDiscovery(
  servingOrigin: string,
): Promise<RegistrationDiscoveryState> {
  return resolveRegistrationDiscovery(
    await requestPublicAccessDiscovery(servingOrigin),
  );
}

export async function submitRegistration(
  submission: RegistrationSubmission,
): Promise<RegistrationSubmissionResult> {
  try {
    const { error, response } = await apiClient.POST("/api/v1/auth/register", {
      body: {
        email: submission.email.trim(),
        first_name: submission.firstName.trim(),
        last_name: submission.lastName.trim(),
        username: submission.username.trim(),
        // The password is sent exactly as typed; only the other fields are trimmed.
        password: submission.password,
      },
    });

    if (response.status === 202) {
      return { kind: "accepted" };
    }
    const code = readProblemValue(error)?.code;
    const rejection = passwordRejection(code);
    if (rejection !== undefined) {
      return { kind: "password_rejected", reason: rejection };
    }
    switch (code) {
      case "authentication.registration.invalid":
        return { kind: "details_invalid" };
      case "authentication.registration.invitation_required":
        return { kind: "invitation_required" };
      case "authentication.registration.unavailable":
        return { kind: "admission_unavailable" };
      case "authentication.rate_limited":
        return { kind: "rate_limited" };
      default:
        return { kind: "unavailable" };
    }
  } catch {
    return { kind: "unavailable" };
  }
}
