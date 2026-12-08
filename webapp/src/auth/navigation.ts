// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

export function navigateSameOrigin(value: string, origin: string, navigate: (url: string) => void): boolean {
  let target: URL;
  try {
    target = new URL(value, origin);
  } catch {
    return false;
  }
  if (target.origin !== origin || target.protocol !== new URL(origin).protocol || target.username || target.password) {
    return false;
  }
  navigate(target.href);
  return true;
}

export function navigateToProvider(url: string, location: Pick<Location, "origin" | "assign"> = window.location): void {
  if (!navigateSameOrigin(url, location.origin, target => location.assign(target))) {
    throw new Error("provider navigation must begin on the Proctor origin");
  }
}

export function externalProviderRedirect(value: unknown): string | undefined {
  if (typeof value !== "string" || value.length > 8192 || value.includes("\\") || !/^https?:\/\//i.test(value)) {
    return undefined;
  }
  try {
    const target = new URL(value);
    const loopback = target.hostname === "localhost" || target.hostname === "[::1]" ||
      /^127(?:\.\d{1,3}){3}$/.test(target.hostname);
    if (target.username || target.password || (target.protocol !== "https:" && !loopback)) {
      return undefined;
    }
    return target.href;
  } catch {
    return undefined;
  }
}
