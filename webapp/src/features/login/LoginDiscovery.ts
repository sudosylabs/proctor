// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import {
  sharedPublicAccessDiscovery,
  type PublicAccessDiscovery,
  type PublicAccessDiscoveryResult,
} from "../../auth/PublicAccessDiscovery";

export type LoginDiscoveryState =
  | { kind: "loading" }
  | { kind: "ready"; discovery: PublicAccessDiscovery }
  | { kind: "setup"; discovery: PublicAccessDiscovery }
  | { kind: "unavailable"; discovery: PublicAccessDiscovery }
  | { kind: "origin_mismatch" }
  | { kind: "failure" };

export function resolveLoginDiscovery(
  result: PublicAccessDiscoveryResult,
): LoginDiscoveryState {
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
  if (!discovery.capabilities.local_login && discovery.providers.length === 0) {
    return { kind: "unavailable", discovery };
  }
  return { kind: "ready", discovery };
}

// Discovery is the only initial source for login methods; also fetching the
// provider list on render would race it.
export async function requestLoginDiscovery(
  servingOrigin: string,
): Promise<LoginDiscoveryState> {
  return resolveLoginDiscovery(
    await sharedPublicAccessDiscovery.load(servingOrigin),
  );
}
