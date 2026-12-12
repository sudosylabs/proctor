// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState } from "react";

import { apiClient } from "../../api/client";
import { boundedText, isRecord, type SecurityContext } from "./AccountSecurityApi";

/**
 * Reads the current User's display name for the hosted-shell footer. It
 * returns undefined for any failure; the footer then simply omits the
 * signed-in line. The value is presentation only and never retained beyond
 * component memory.
 */
export async function requestSignedInName(userID: string): Promise<string | undefined> {
  try {
    const { data, response } = await apiClient.GET("/api/v1/users/me");
    return response.status === 200 && data?.id === userID ? signedInName(data) : undefined;
  } catch { return undefined; }
}

export function signedInName(value: unknown): string | undefined {
  if (!isRecord(value)) return undefined;
  if (boundedText(value.display_name, 256)) return value.display_name.trim();
  if (boundedText(value.username, 256)) return value.username.trim();
  return undefined;
}

/**
 * Bind the label to this status snapshot. An older response cannot label
 * another account or survive a failed refresh or a restricted Session.
 */
export function useSignedInName(context: SecurityContext | undefined): string | undefined {
  const [label, setLabel] = useState<{ context: SecurityContext; name: string | undefined }>();
  useEffect(() => {
    setLabel(undefined);
    if (!context?.userID || context.recoveryRequired || context.enrollmentRequired) return;
    let current = true;
    function discard() { current = false; setLabel(undefined); }
    window.addEventListener("pagehide", discard);
    void requestSignedInName(context.userID).then((name) => {
      if (current) setLabel({ context, name });
    });
    return () => {
      current = false;
      window.removeEventListener("pagehide", discard);
    };
  }, [context]);
  return label?.context === context ? label?.name : undefined;
}
