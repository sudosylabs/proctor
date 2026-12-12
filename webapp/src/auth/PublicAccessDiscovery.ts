// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { apiClient } from "../api/client";
import type { components } from "../api/generated/schema";

export type PublicAccessDiscovery =
  components["schemas"]["PublicAccessDiscoveryResponse"];

export type PublicAccessDiscoveryResult =
  | { kind: "ready"; discovery: PublicAccessDiscovery }
  | { kind: "origin_mismatch" }
  | { kind: "unavailable" };

export interface PublicAccessDiscoveryTransport {
  request(): Promise<{ data: unknown; status: number }>;
}

export type PublicAccessDiscoveryLoader = (
  servingOrigin: string,
) => Promise<PublicAccessDiscoveryResult>;

const httpTransport: PublicAccessDiscoveryTransport = {
  async request() {
    const { data, response } = await apiClient.GET("/api/v1/discovery");
    return { data, status: response.status };
  },
};

export function createPublicAccessDiscoveryLoader(
  transport: PublicAccessDiscoveryTransport,
): PublicAccessDiscoveryLoader {
  return async (servingOrigin) => {
    try {
      const response = await transport.request();
      if (response.status !== 200) {
        return { kind: "unavailable" };
      }
      return resolvePublicAccessDiscovery(response.data, servingOrigin);
    } catch {
      return { kind: "unavailable" };
    }
  };
}

export const requestPublicAccessDiscovery =
  createPublicAccessDiscoveryLoader(httpTransport);

export function hasLoginMethod(discovery: PublicAccessDiscovery): boolean {
  return discovery.capabilities.local_login || discovery.providers.length > 0;
}

/**
 * One page-lifetime discovery request shared by the hosted shell and any
 * route that only needs the same initial document. Failed requests and
 * initialized sites with no login method are retried, so the next load
 * performs a fresh request and republishes its result to subscribers.
 * Routes that must observe current policy, such as registration, Desktop
 * authorization and Invitation acceptance, request discovery directly.
 */
export interface SharedPublicAccessDiscovery {
  current(): PublicAccessDiscoveryResult | undefined;
  load(servingOrigin: string): Promise<PublicAccessDiscoveryResult>;
  subscribe(listener: () => void): () => void;
}

export function createSharedPublicAccessDiscovery(
  loader: PublicAccessDiscoveryLoader,
): SharedPublicAccessDiscovery {
  let request:
    | { servingOrigin: string; promise: Promise<PublicAccessDiscoveryResult> }
    | undefined;
  let latest: PublicAccessDiscoveryResult | undefined;
  const listeners = new Set<() => void>();

  return {
    current() {
      return latest;
    },
    load(servingOrigin) {
      if (request?.servingOrigin === servingOrigin) {
        return request.promise;
      }
      const promise = loader(servingOrigin)
        .catch((): PublicAccessDiscoveryResult => ({ kind: "unavailable" }))
        .then((result) => {
          if (request?.promise === promise) {
            if (result.kind !== "ready" ||
              (result.discovery.initialized && !hasLoginMethod(result.discovery))) {
              request = undefined;
            }
            latest = result;
            for (const listener of listeners) {
              listener();
            }
          }
          return result;
        });
      request = { servingOrigin, promise };
      return promise;
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

export const sharedPublicAccessDiscovery = createSharedPublicAccessDiscovery(
  requestPublicAccessDiscovery,
);

// A document whose canonical origin differs from the serving origin is never
// presented, so another deployment's discovery cannot steer this page.
export function resolvePublicAccessDiscovery(
  value: unknown,
  servingOrigin: string,
): PublicAccessDiscoveryResult {
  if (!isPublicAccessDiscovery(value)) {
    return { kind: "unavailable" };
  }

  let canonicalOrigin: string;
  try {
    canonicalOrigin = new URL(value.canonical_origin).origin;
  } catch {
    return { kind: "unavailable" };
  }
  if (canonicalOrigin !== servingOrigin) {
    return { kind: "origin_mismatch" };
  }
  return { kind: "ready", discovery: value };
}

function isPublicAccessDiscovery(
  value: unknown,
): value is PublicAccessDiscovery {
  if (
    !isRecord(value) ||
    value.discovery_version !== 1 ||
    typeof value.canonical_origin !== "string" ||
    typeof value.initialized !== "boolean" ||
    !isCapabilities(value.capabilities) ||
    !isDesktopAuthorizationCompatibility(value.desktop_authorization) ||
    !Array.isArray(value.providers) ||
    !value.providers.every(isProvider) ||
    (value.installation_id !== undefined &&
      typeof value.installation_id !== "string") ||
    (value.policy_revision !== undefined &&
      typeof value.policy_revision !== "number") ||
    (value.support_address !== undefined &&
      typeof value.support_address !== "string") ||
    (value.password_minimum_length !== undefined &&
      !isPasswordMinimumLength(value.password_minimum_length))
  ) {
    return false;
  }
  return value.institution === undefined || isInstitution(value.institution);
}

function isCapabilities(value: unknown): boolean {
  return (
    isRecord(value) &&
    typeof value.local_login === "boolean" &&
    typeof value.public_registration === "boolean" &&
    typeof value.invitation_admission === "boolean" &&
    typeof value.desktop_authorization === "boolean"
  );
}

function isDesktopAuthorizationCompatibility(value: unknown): boolean {
  return (
    isRecord(value) &&
    value.protocol === "proctor-desktop-authorization" &&
    typeof value.minimum_version === "number" &&
    typeof value.maximum_version === "number"
  );
}

function isInstitution(value: unknown): boolean {
  return (
    isRecord(value) &&
    typeof value.id === "string" &&
    typeof value.name === "string" &&
    typeof value.display_name === "string"
  );
}

function isProvider(value: unknown): boolean {
  return (
    isRecord(value) &&
    typeof value.id === "string" &&
    value.id !== "" &&
    typeof value.display_name === "string" &&
    value.display_name !== "" &&
    typeof value.type === "string"
  );
}

function isPasswordMinimumLength(value: unknown): boolean {
  return (
    typeof value === "number" &&
    Number.isSafeInteger(value) &&
    value >= 1 &&
    value <= 1024
  );
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
