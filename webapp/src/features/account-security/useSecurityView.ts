// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { useEffectEvent, useLayoutEffect, useRef } from "react";

/**
 * A sign-in in another tab can replace the Session while this view is
 * hidden. Refresh on return, and discard secrets and in-flight completions
 * before rendering a different account.
 */
export function useSecurityView(userID: string | undefined, refresh: () => void, clear: () => void) {
  const generation = useRef(0);
  const clearView = useEffectEvent(clear);
  const refreshView = useEffectEvent(refresh);
  useLayoutEffect(() => {
    function discard() {
      generation.current += 1;
      clearView();
    }
    function restore(event: PageTransitionEvent) {
      if (event.persisted) { discard(); refreshView(); }
    }
    function resume() {
      if (document.visibilityState === "visible") refreshView();
    }
    discard();
    window.addEventListener("pagehide", discard);
    window.addEventListener("pageshow", restore);
    document.addEventListener("visibilitychange", resume);
    return () => {
      generation.current += 1;
      window.removeEventListener("pagehide", discard);
      window.removeEventListener("pageshow", restore);
      document.removeEventListener("visibilitychange", resume);
    };
  }, [userID]);
  return generation;
}
