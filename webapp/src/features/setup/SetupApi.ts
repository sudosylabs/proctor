// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { apiClient } from "../../api/client";
import { readProblemValue } from "../../api/problem";
import { passwordRejection, type PasswordRejection } from "../../auth/passwordRejection";

export type SetupStatus =
  | { kind: "loading" }
  | { kind: "ready" }
  | { kind: "complete" }
  | { kind: "failure" };

export interface SetupSubmission {
  bootstrapSecret: string;
  institutionName: string;
  institutionDisplayName: string;
  institutionDescription: string;
  administratorEmail: string;
  administratorUsername: string;
  administratorDisplayName: string;
  password: string;
}

/**
 * What the operator just created, taken only from the submitted form values
 * so the completion state can name it. The response body is never read.
 */
export interface SetupCreated {
  institutionDisplayName: string;
  administratorName: string;
  administratorEmail: string;
}

export type SetupSubmissionResult =
  | { kind: "complete" }
  | { kind: "already_initialized" }
  | { kind: "bootstrap_denied" }
  | { kind: "password_rejected"; reason: PasswordRejection }
  | { kind: "rate_limited" }
  | { kind: "unavailable" };

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function resolveInstallationStatus(value: unknown): SetupStatus {
  if (!isRecord(value) || typeof value.initialized !== "boolean") {
    return { kind: "failure" };
  }
  return { kind: value.initialized ? "complete" : "ready" };
}

export async function requestInstallationStatus(): Promise<SetupStatus> {
  try {
    const { data } = await apiClient.GET("/api/v1/bootstrap");
    return resolveInstallationStatus(data);
  } catch {
    return { kind: "failure" };
  }
}

// Ordinary text is trimmed, but the setup key and password are sent exactly
// as typed. Success creates no Session; the administrator still signs in.
export async function submitInstallation(
  submission: SetupSubmission,
): Promise<SetupSubmissionResult> {
  try {
    const description = submission.institutionDescription.trim();
    const administratorDisplayName =
      submission.administratorDisplayName.trim();
    const { data, error, response } = await apiClient.POST("/api/v1/bootstrap", {
      body: {
        bootstrap_secret: submission.bootstrapSecret,
        institution: {
          name: submission.institutionName.trim(),
          display_name: submission.institutionDisplayName.trim(),
          ...(description === "" ? {} : { description }),
        },
        administrator: {
          email: submission.administratorEmail.trim(),
          username: submission.administratorUsername.trim(),
          ...(administratorDisplayName === ""
            ? {}
            : { display_name: administratorDisplayName }),
        },
        password: submission.password,
      },
    });

    if (response.status === 201 && isRecord(data)) {
      return { kind: "complete" };
    }
    const code = readProblemValue(error)?.code;
    const rejection = passwordRejection(code);
    if (rejection !== undefined) {
      return { kind: "password_rejected", reason: rejection };
    }
    switch (code) {
      case "installation.already_initialized":
        return { kind: "already_initialized" };
      case "installation.bootstrap_denied":
        return { kind: "bootstrap_denied" };
      case "authentication.rate_limited":
        return { kind: "rate_limited" };
      default:
        return { kind: "unavailable" };
    }
  } catch {
    return { kind: "unavailable" };
  }
}
