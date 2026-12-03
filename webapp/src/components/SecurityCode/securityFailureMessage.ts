// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import type { SecurityFailure } from "../../features/account-security/AccountSecurityApi";
import { message } from "../../i18n/messages";

// Account Security and every second-factor step present the same refusals.
export function securityFailureMessage(failure: SecurityFailure): string {
  switch (failure.kind) {
    case "no_session": return message("webapp.security.error.no_session");
    case "primary_required": return message("webapp.security.error.primary_required");
    case "strong_required": return message("webapp.security.error.strong_required");
    case "invalid_code": return message("webapp.security.error.invalid_code");
    case "rate_limited": return message("webapp.security.error.rate_limited");
    case "disabled": return message("webapp.security.error.disabled");
    case "conflict": return message("webapp.security.error.conflict");
    case "required_by_policy": return message("webapp.security.error.required_by_policy");
    case "unavailable": return message("webapp.security.error.unavailable");
  }
}
