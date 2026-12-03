// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import type { components } from "../../api/generated/schema";
import { apiClient } from "../../api/client";
import { readProblemValue } from "../../api/problem";
import { isWireTimestamp } from "../../api/timestamp";
import { validDesktopApprovalRedirect } from "../desktop-authorization/DesktopAuthorizationApi";

type ServerContext = components["schemas"]["DesktopReauthenticationContextResponse"];
export type DesktopReauthenticationProvider = components["schemas"]["ExternalAuthenticationProviderResponse"];

/** The safe projection of one bound Desktop reauthentication. */
export interface DesktopReauthenticationContext {
  /** `second_factor_required`: the primary proof succeeded and a Proctor code is needed. */
  state: "bound" | "second_factor_required" | "authenticated";
  /** The Desktop Session account's display name. */
  name: string;
  /** Present only when the Desktop Session signed in through a provider. */
  provider?: DesktopReauthenticationProvider;
  expiresAt: string;
}

export interface DesktopReauthenticationProof {
  browserProof: string;
  handle: string;
  state: string;
}

export type DesktopReauthenticationFailure = { kind: "invalid" } | { kind: "unavailable" };

export type DesktopReauthenticationContextResult =
  | { kind: "ready"; context: DesktopReauthenticationContext }
  | DesktopReauthenticationFailure;

export type DesktopReauthenticationPasswordResult =
  | { kind: "authenticated"; context: DesktopReauthenticationContext }
  | { kind: "second_factor_required"; context: DesktopReauthenticationContext }
  | { kind: "invalid_password" }
  | { kind: "rate_limited" }
  | DesktopReauthenticationFailure;

export type DesktopReauthenticationCodeResult =
  | { kind: "authenticated"; context: DesktopReauthenticationContext }
  | { kind: "code_invalid" }
  | { kind: "rate_limited" }
  /** The paused proof ran out before its code. */
  | { kind: "expired" }
  | DesktopReauthenticationFailure;

export type DesktopReauthenticationApprovalResult =
  | { kind: "approved"; redirectURL: string }
  | DesktopReauthenticationFailure;

const base = "/api/v1/auth/desktop/reauthentications";

// Trades the one-use handle and fragment proof for a route-scoped binding
// cookie. This page never signs the browser in, and a browser Web Session is
// never accepted as proof for the Desktop Session.
export async function bindDesktopReauthentication(
  proof: DesktopReauthenticationProof,
): Promise<{ kind: "bound" } | DesktopReauthenticationFailure> {
  try {
    const { error, response } = await apiClient.POST("/api/v1/auth/desktop/reauthentications/bind", {
      body: { handle: proof.handle, browser_proof: proof.browserProof, state: proof.state },
    });
    return response.status === 204 ? { kind: "bound" } : failure(error);
  } catch {
    return { kind: "unavailable" };
  }
}

export async function requestDesktopReauthenticationContext(): Promise<DesktopReauthenticationContextResult> {
  try {
    const { data, error, response } = await apiClient.GET("/api/v1/auth/desktop/reauthentications/context");
    if (response.status !== 200) return failure(error);
    return validServerContext(data) ? { kind: "ready", context: projectContext(data) } : { kind: "unavailable" };
  } catch {
    return { kind: "unavailable" };
  }
}

export async function proveDesktopReauthenticationPassword(password: string): Promise<DesktopReauthenticationPasswordResult> {
  try {
    const { data, error, response } = await apiClient.POST("/api/v1/auth/desktop/reauthentications/authenticate/password", {
      body: { password },
    });
    if (response.status === 200 && validServerContext(data) && data.state !== "bound") {
      return { kind: data.state, context: projectContext(data) };
    }
    const code = readProblemValue(error)?.code;
    if (code === "authentication.credentials_invalid") return { kind: "invalid_password" };
    if (code === "authentication.rate_limited") return { kind: "rate_limited" };
    return failureFromCode(code);
  } catch {
    return { kind: "unavailable" };
  }
}

// Finishes a paused proof with the account's Proctor code or a recovery code.
// The binding cookie names the request; the code is sent once and not kept.
export async function proveDesktopReauthenticationCode(code: string): Promise<DesktopReauthenticationCodeResult> {
  try {
    const { data, error, response } = await apiClient.POST("/api/v1/auth/desktop/reauthentications/authenticate/second-factor", {
      body: { code },
    });
    if (response.status === 200 && validServerContext(data) && data.state === "authenticated") {
      return { kind: "authenticated", context: projectContext(data) };
    }
    const problem = readProblemValue(error)?.code;
    if (problem === "authentication.mfa.code_invalid") return { kind: "code_invalid" };
    if (problem === "authentication.rate_limited") return { kind: "rate_limited" };
    if (problem === "authentication.external.second_factor_expired" || problem === "authentication.external.invalid") {
      return { kind: "expired" };
    }
    return failureFromCode(problem);
  } catch {
    return { kind: "unavailable" };
  }
}

/** The same-tab provider entry; the provider returns to this page. */
export function desktopReauthenticationProviderURL(providerID: string, state: string): string {
  const parameters = new URLSearchParams({ state });
  return `${base}/authenticate/providers/${encodeURIComponent(providerID)}/login?${parameters.toString()}`;
}

export async function approveDesktopReauthentication(state: string): Promise<DesktopReauthenticationApprovalResult> {
  try {
    const { data, error, response } = await apiClient.POST("/api/v1/auth/desktop/reauthentications/approve", {
      body: { state },
    });
    if (response.status === 200 && isWireTimestamp(data?.expires_at) && validDesktopApprovalRedirect(data?.redirect_url, state)) {
      return { kind: "approved", redirectURL: data.redirect_url };
    }
    return failure(error);
  } catch {
    return { kind: "unavailable" };
  }
}

export async function cancelDesktopReauthentication(state: string): Promise<{ kind: "canceled" } | DesktopReauthenticationFailure> {
  try {
    const { error, response } = await apiClient.POST("/api/v1/auth/desktop/reauthentications/cancel", { body: { state } });
    return response.status === 204 ? { kind: "canceled" } : failure(error);
  } catch {
    return { kind: "unavailable" };
  }
}

function projectContext(value: ServerContext): DesktopReauthenticationContext {
  return {
    state: value.state,
    name: value.display_name,
    expiresAt: value.expires_at,
    ...(value.provider === undefined ? {} : { provider: value.provider }),
  };
}

function validServerContext(value: unknown): value is ServerContext {
  if (!isRecord(value) ||
    (value.state !== "bound" && value.state !== "second_factor_required" && value.state !== "authenticated") ||
    !boundedString(value.display_name, 256) || !isWireTimestamp(value.expires_at)) {
    return false;
  }
  if (value.authentication_method === "password") return value.provider === undefined;
  return value.authentication_method === "external" && isRecord(value.provider) &&
    typeof value.provider.id === "string" && /^[a-z0-9][a-z0-9._-]{0,63}$/.test(value.provider.id) &&
    boundedString(value.provider.display_name, 128, true) && boundedString(value.provider.type, 64, true);
}

function boundedString(value: unknown, maximum: number, required = false): value is string {
  return typeof value === "string" && (!required || value.trim() !== "") && [...value].length <= maximum;
}

function failure(error: unknown): DesktopReauthenticationFailure {
  return failureFromCode(readProblemValue(error)?.code);
}

function failureFromCode(code: string | undefined): DesktopReauthenticationFailure {
  return code === "authentication.desktop_reauthentication.invalid" ||
    code === "authentication.desktop_reauthentication.denied" ||
    code === "authentication.reauthentication_method_required" ||
    code === "request.invalid"
    ? { kind: "invalid" }
    : { kind: "unavailable" };
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
