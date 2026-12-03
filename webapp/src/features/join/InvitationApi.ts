// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { apiClient } from "../../api/client";
import type { components } from "../../api/generated/schema";
import { readProblemValue } from "../../api/problem";
import { isWireTimestamp } from "../../api/timestamp";
import { requestPublicAccessDiscovery } from "../../auth/PublicAccessDiscovery";
import type { PublicAccessDiscoveryResult } from "../../auth/PublicAccessDiscovery";
import { passwordRejection, type PasswordRejection } from "../../auth/passwordRejection";

export type InvitationTransaction =
  components["schemas"]["BrowserInvitationStartResponse"];

export type InvitationStartResult =
  | { kind: "ready"; transaction: InvitationTransaction }
  | { kind: "invalid" }
  | { kind: "unavailable" };

export interface InvitationAccountSubmission {
  firstName: string;
  handle: string;
  lastName: string;
  password: string;
  username: string;
}

export type InvitationAccountAcceptanceResult =
  | { kind: "accepted" }
  | { kind: "password_rejected"; reason: PasswordRejection }
  | { kind: "details_invalid" }
  | { kind: "rate_limited" }
  | { kind: "unavailable" };

export type InvitationSessionAcceptanceResult =
  | { kind: "accepted" }
  | { kind: "session_required" }
  | { kind: "address_mismatch" }
  | { kind: "unavailable" };

// Exchanges the fragment claim once for a purpose-bound browser handle. The
// claim never reaches rendered output, a query string, provider state,
// storage or logs.
export async function startInvitation(
  claim: string,
): Promise<InvitationStartResult> {
  try {
    const { data, error, response } = await apiClient.POST(
      "/api/v1/auth/browser/invitations",
      { body: { claim } },
    );
    if (response.status === 201 && isInvitationTransaction(data)) {
      return { kind: "ready", transaction: data };
    }
    const code = readProblemValue(error)?.code;
    if (code === "invitation.invalid" || code === "request.invalid") {
      return { kind: "invalid" };
    }
    return { kind: "unavailable" };
  } catch {
    return { kind: "unavailable" };
  }
}

export async function requestInvitationInstitutionName(
  servingOrigin: string,
): Promise<
  string | undefined
> {
  return resolveInvitationInstitutionName(
    await requestPublicAccessDiscovery(servingOrigin),
  );
}

export function resolveInvitationInstitutionName(
  result: PublicAccessDiscoveryResult,
): string | undefined {
  if (
    result.kind === "ready" &&
    result.discovery.institution?.display_name !== ""
  ) {
    return result.discovery.institution?.display_name;
  }
  return undefined;
}

export async function acceptInvitationAccount(
  submission: InvitationAccountSubmission,
): Promise<InvitationAccountAcceptanceResult> {
  try {
    const firstName = submission.firstName.trim();
    const lastName = submission.lastName.trim();
    const { data, error, response } = await apiClient.POST(
      "/api/v1/auth/browser/invitations/accept",
      {
        body: {
          handle: submission.handle,
          username: submission.username.trim(),
          password: submission.password,
          ...(firstName === "" ? {} : { first_name: firstName }),
          ...(lastName === "" ? {} : { last_name: lastName }),
        },
      },
    );
    if (response.status === 200 && isInvitationAcceptance(data)) {
      return { kind: "accepted" };
    }
    const code = readProblemValue(error)?.code;
    const rejection = passwordRejection(code);
    if (rejection !== undefined) {
      return { kind: "password_rejected", reason: rejection };
    }
    switch (code) {
      case "invitation.invalid":
      case "invitation.user_invalid":
        return { kind: "details_invalid" };
      case "authentication.rate_limited":
        return { kind: "rate_limited" };
      default:
        return { kind: "unavailable" };
    }
  } catch {
    return { kind: "unavailable" };
  }
}

export async function acceptInvitationSession(
  handle: string,
): Promise<InvitationSessionAcceptanceResult> {
  try {
    const { data, error, response } = await apiClient.POST(
      "/api/v1/auth/browser/invitations/accept-session",
      { body: { handle } },
    );
    if (response.status === 200 && isInvitationAcceptance(data)) {
      return { kind: "accepted" };
    }
    switch (readProblemValue(error)?.code) {
      case "authentication.required":
      case "authentication.token_invalid":
        return { kind: "session_required" };
      case "invitation.address_mismatch":
        return { kind: "address_mismatch" };
      default:
        return { kind: "unavailable" };
    }
  } catch {
    return { kind: "unavailable" };
  }
}

function isInvitationTransaction(
  value: unknown,
): value is InvitationTransaction {
  return (
    isRecord(value) &&
    typeof value.handle === "string" &&
    (value.requirement === "account" || value.requirement === "session") &&
    (value.purpose === "student_class" ||
      value.purpose === "teacher_academic_unit" ||
      value.purpose === "academic_unit_role" ||
      value.purpose === "institution_role") &&
    isWireTimestamp(value.expires_at) &&
    boundedText(value.email, 254) &&
    (value.class_display_name === undefined ||
      (value.purpose === "student_class" &&
        boundedText(value.class_display_name, 256)))
  );
}

function isInvitationAcceptance(value: unknown): boolean {
  return (
    isRecord(value) &&
    typeof value.invitation_id === "string" &&
    typeof value.user_id === "string" &&
    typeof value.replayed === "boolean"
  );
}

function boundedText(value: unknown, maximum: number): value is string {
  return (
    typeof value === "string" && value.trim() !== "" && value.length <= maximum
  );
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
