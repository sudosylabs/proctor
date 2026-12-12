// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState, useSyncExternalStore } from "react";

import { sharedPublicAccessDiscovery } from "../../auth/PublicAccessDiscovery";

/** A localized whole-minute duration such as “10 minutes” or “1 minute”. */
export function formatMinutes(minutes: number): string {
  return new Intl.NumberFormat(documentLocale(), {
    style: "unit", unit: "minute", unitDisplay: "long", maximumFractionDigits: 0,
  }).format(minutes);
}

/** Whole minutes left until `deadline`, rounded up; zero once it has passed. */
export function minutesUntil(deadline: string, now = Date.now()): number {
  return Math.max(0, Math.ceil((Date.parse(deadline) - now) / 60_000));
}

/** Update exactly when the displayed minute changes, including expiration. */
export function useMinutesUntil(deadline: string | undefined): number | undefined {
  const [, setTick] = useState(0);
  useEffect(() => {
    if (deadline === undefined) return;
    const expires = Date.parse(deadline);
    let timer: number | undefined;
    function tick() {
      window.clearTimeout(timer);
      setTick((tick) => tick + 1);
      const remaining = expires - Date.now();
      if (remaining > 0) timer = window.setTimeout(tick, remaining % 60_000 || 60_000);
    }
    tick();
    document.addEventListener("visibilitychange", tick);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", tick);
    };
  }, [deadline]);
  return deadline === undefined ? undefined : minutesUntil(deadline);
}

/** Groups a base32 setup key in fours so it can be read and typed. */
export function groupSetupKey(secret: string): string {
  return secret.match(/.{1,4}/g)?.join(" ") ?? secret;
}

/**
 * Display name of a public external provider from the shared discovery
 * document the hosted shell already loads. Undefined until discovery resolves
 * or when the ID is not published.
 */
export function useProviderName(providerID: string | undefined): string | undefined {
  const result = useSyncExternalStore(
    sharedPublicAccessDiscovery.subscribe,
    sharedPublicAccessDiscovery.current,
    sharedPublicAccessDiscovery.current,
  );
  if (providerID === undefined || result?.kind !== "ready") return undefined;
  const name = result.discovery.providers.find((provider) => provider.id === providerID)?.display_name.trim();
  return name === "" ? undefined : name;
}

function documentLocale(): string | undefined {
  return typeof document === "undefined" || document.documentElement.lang === "" ? undefined : document.documentElement.lang;
}
