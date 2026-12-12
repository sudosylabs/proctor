// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { apiClient } from "../../api/client";
import { readProblemValue } from "../../api/problem";
import { isWireTimestamp } from "../../api/timestamp";

export interface SecurityContext {
  /** Older servers omit this, so the shell cannot safely join a profile. */
  userID?: string;
  enabled: boolean;
  pending: boolean;
  pendingExpiresAt?: string;
  recoveryCodesRemaining: number;
  /** Configured size of a recovery-code set. */
  recoveryCodesTotal: number;
  /** When the account's password last changed; absent without a password. */
  passwordChangedAt?: string;
  /** The server's configured recent-authentication window, in whole minutes. */
  recentAuthenticationMinutes: number;
  /** When this Session's recent authentication ends; present only while recent. */
  recentlyAuthenticatedUntil?: string;
  serviceEnabled: boolean;
  recoveryRequired: boolean;
  /** The institution requires two-step verification before ordinary use. */
  enrollmentRequired: boolean;
  authenticationMethod: string;
  authenticationProviderID?: string;
  authenticationStrength: string;
  recentlyAuthenticated: boolean;
}

export type SecurityFailure = {
  kind:
    | "no_session"
    | "primary_required"
    | "strong_required"
    | "invalid_code"
    | "rate_limited"
    | "disabled"
    | "conflict"
    | "required_by_policy"
    | "unavailable";
};
export type SecurityContextResult =
  | { kind: "ready"; context: SecurityContext }
  | SecurityFailure;
// The secret, provisioning URI and any recovery codes live only in component
// memory; they must never reach navigation, browser storage or logs.
export interface AuthenticatorSetup { secret: string; provisioningURI: string; expiresAt: string }
export type SetupResult = { kind: "success"; setup: AuthenticatorSetup } | SecurityFailure;
export type RecoveryCodesResult = { kind: "success"; codes: string[] } | SecurityFailure;
export type SecurityMutationResult = { kind: "success" } | SecurityFailure;

export interface SecurityActions {
  setup(): Promise<SetupResult>;
  activate(code: string): Promise<RecoveryCodesResult>;
  challenge(code: string): Promise<SecurityMutationResult>;
  regenerate(): Promise<RecoveryCodesResult>;
  disable(): Promise<SecurityMutationResult>;
  signOut(): Promise<SecurityMutationResult>;
}

export async function requestSecurityContext(): Promise<SecurityContextResult> {
  try {
    const { data, error, response } = await apiClient.GET("/api/v1/users/me/mfa");
    const context = readSecurityContext(data);
    return response.status === 200 && context !== undefined
      ? { kind: "ready", context }
      : securityFailure(error, response.status);
  } catch { return { kind: "unavailable" }; }
}

export async function beginAuthenticatorSetup(): Promise<SetupResult> {
  try {
    const { data, error, response } = await apiClient.POST("/api/v1/users/me/mfa/setup");
    if (response.status === 201 && isRecord(data) && boundedText(data.secret, 256) &&
      isWireTimestamp(data.expires_at) && validProvisioningURI(data.provisioning_uri, data.secret)) {
      return { kind: "success", setup: { secret: data.secret, provisioningURI: data.provisioning_uri, expiresAt: data.expires_at } };
    }
    return securityFailure(error, response.status);
  } catch { return { kind: "unavailable" }; }
}

// The QR code is drawn locally from this URI, so anything that is not a plain
// six-digit TOTP URI for exactly this secret is refused rather than encoded.
function validProvisioningURI(value: unknown, secret: string): value is string {
  if (!boundedText(value, 2048) || new TextEncoder().encode(value).length > 2048 || !/^[A-Z2-7]+$/.test(secret)) return false;
  try {
    const uri = new URL(value);
    return uri.protocol === "otpauth:" && uri.host === "totp" && uri.pathname.length > 1 &&
      uri.username === "" && uri.password === "" && uri.hash === "" &&
      uri.searchParams.getAll("secret").length === 1 && uri.searchParams.get("secret") === secret &&
      (!uri.searchParams.has("digits") || uri.searchParams.get("digits") === "6") &&
      (!uri.searchParams.has("period") || uri.searchParams.get("period") === "30") &&
      (!uri.searchParams.has("algorithm") || uri.searchParams.get("algorithm") === "SHA1");
  } catch { return false; }
}

export async function activateAuthenticator(code: string): Promise<RecoveryCodesResult> {
  try {
    const result = await apiClient.POST("/api/v1/users/me/mfa/activate", { body: { code } });
    return recoveryCodesResult(result.data, result.error, result.response.status);
  } catch { return { kind: "unavailable" }; }
}

export async function regenerateRecoveryCodes(): Promise<RecoveryCodesResult> {
  try {
    const result = await apiClient.POST("/api/v1/users/me/mfa/recovery-codes/regenerate");
    return recoveryCodesResult(result.data, result.error, result.response.status);
  } catch { return { kind: "unavailable" }; }
}

export async function challengeSession(code: string): Promise<SecurityMutationResult> {
  try {
    const { data, error, response } = await apiClient.POST("/api/v1/users/me/mfa/challenge", { body: { code } });
    return response.status === 200 && isWebSession(data)
      ? { kind: "success" }
      : securityFailure(error, response.status);
  } catch { return { kind: "unavailable" }; }
}

export async function disableAuthenticator(): Promise<SecurityMutationResult> {
  try {
    const { error, response } = await apiClient.POST("/api/v1/users/me/mfa/disable");
    return response.status === 204 ? { kind: "success" } : securityFailure(error, response.status);
  } catch { return { kind: "unavailable" }; }
}

export async function signOutSecuritySession(): Promise<SecurityMutationResult> {
  try {
    const logout = await apiClient.POST("/api/v1/auth/logout");
    if (logout.response.status === 204) return { kind: "success" };
    const failure = securityFailure(logout.error, logout.response.status);
    if (failure.kind !== "no_session") return failure;

    const refresh = await apiClient.POST("/api/v1/auth/refresh");
    const refreshCode = readProblemValue(refresh.error)?.code;
    if (refresh.response.status === 401 &&
      (refreshCode === "authentication.required" || refreshCode === "authentication.token_invalid")) {
      return { kind: "success" };
    }
    if (refresh.response.status !== 200) return securityFailure(refresh.error, refresh.response.status);

    const retry = await apiClient.POST("/api/v1/auth/logout");
    return retry.response.status === 204 ? { kind: "success" } : securityFailure(retry.error, retry.response.status);
  } catch { return { kind: "unavailable" }; }
}

export function securityFailure(error: unknown, status: number): SecurityFailure {
  switch (readProblemValue(error)?.code) {
    case "authentication.required":
    case "authentication.token_invalid": return { kind: "no_session" };
    case "authentication.reauthentication_required": return { kind: "primary_required" };
    case "authentication.strong_required": return { kind: "strong_required" };
    case "authentication.mfa.code_invalid": return { kind: "invalid_code" };
    case "authentication.rate_limited": return { kind: "rate_limited" };
    case "authentication.mfa.disabled": return { kind: "disabled" };
    case "authentication.mfa.conflict":
    case "authentication.mfa.not_found": return { kind: "conflict" };
    case "mfa.required_by_policy": return { kind: "required_by_policy" };
    default: return { kind: status === 429 ? "rate_limited" : "unavailable" };
  }
}

export function isWebSession(value: unknown): boolean {
  return isRecord(value) && boundedText(value.id, 128) && value.client_type === "web";
}

function recoveryCodesResult(data: unknown, error: unknown, status: number): RecoveryCodesResult {
  if (status === 200 && isRecord(data) && Array.isArray(data.recovery_codes) &&
    data.recovery_codes.length > 0 && data.recovery_codes.length <= 100 &&
    data.recovery_codes.every((code) => boundedText(code, 256)) &&
    new Set(data.recovery_codes).size === data.recovery_codes.length) {
    return { kind: "success", codes: data.recovery_codes };
  }
  return securityFailure(error, status);
}

function readSecurityContext(value: unknown): SecurityContext | undefined {
  if (!isRecord(value) || typeof value.enabled !== "boolean" || typeof value.pending !== "boolean" ||
    (value.user_id !== undefined && !boundedText(value.user_id, 128)) ||
    !nonnegativeInteger(value.recovery_codes_remaining) ||
    !nonnegativeInteger(value.recovery_codes_total) ||
    !positiveInteger(value.recent_authentication_minutes) ||
    (value.password_changed_at !== undefined && !isWireTimestamp(value.password_changed_at)) ||
    (value.recently_authenticated_until !== undefined && !isWireTimestamp(value.recently_authenticated_until)) ||
    typeof value.service_enabled !== "boolean" || typeof value.mfa_recovery_required !== "boolean" ||
    typeof value.mfa_enrollment_required !== "boolean" ||
    !boundedText(value.authentication_method, 128) || !boundedText(value.authentication_strength, 128) ||
    typeof value.recently_authenticated !== "boolean" ||
    (value.pending_expires_at !== undefined && !isWireTimestamp(value.pending_expires_at)) ||
    (value.authentication_provider_id !== undefined && !boundedText(value.authentication_provider_id, 256))) {
    return undefined;
  }
  return {
    ...(value.user_id === undefined ? {} : { userID: value.user_id as string }),
    enabled: value.enabled, pending: value.pending,
    recoveryCodesRemaining: value.recovery_codes_remaining,
    recoveryCodesTotal: value.recovery_codes_total,
    recentAuthenticationMinutes: value.recent_authentication_minutes,
    serviceEnabled: value.service_enabled, recoveryRequired: value.mfa_recovery_required,
    enrollmentRequired: value.mfa_enrollment_required,
    authenticationMethod: value.authentication_method,
    authenticationStrength: value.authentication_strength,
    recentlyAuthenticated: value.recently_authenticated,
    ...(value.pending_expires_at === undefined ? {} : { pendingExpiresAt: value.pending_expires_at as string }),
    ...(value.password_changed_at === undefined ? {} : { passwordChangedAt: value.password_changed_at as string }),
    ...(value.recently_authenticated_until === undefined ? {} : { recentlyAuthenticatedUntil: value.recently_authenticated_until as string }),
    ...(value.authentication_provider_id === undefined ? {} : { authenticationProviderID: value.authentication_provider_id as string }),
  };
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
export function boundedText(value: unknown, maximum: number): value is string {
  return typeof value === "string" && value.trim() !== "" && value.length <= maximum;
}
function nonnegativeInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}
function positiveInteger(value: unknown): value is number {
  return nonnegativeInteger(value) && value > 0;
}
