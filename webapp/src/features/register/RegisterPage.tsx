// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";

import { useAsyncResource } from "../../app/AsyncResource";
import { AccessPageShell } from "../../components/AccessPageShell/AccessPageShell";
import { RegistrationContent } from "../../components/Registration/RegistrationContent";
import { message } from "../../i18n/messages";
import {
  requestRegistrationDiscovery,
  type RegistrationDiscoveryState,
  submitRegistration,
} from "./RegistrationApi";

export function RegisterPage() {
  const discoveryResource = useAsyncResource<RegistrationDiscoveryState>(
    () => requestRegistrationDiscovery(window.location.origin),
    { kind: "loading" },
  );
  const state: RegistrationDiscoveryState = discoveryResource.loading
    ? { kind: "loading" }
    : discoveryResource.value;
  const [accepted, setAccepted] = useState(false);

  return (
    <AccessPageShell skipLabel={message("webapp.register.skip_to_main")}>
      <RegistrationContent
        accepted={accepted}
        state={state}
        submitRegistration={submitRegistration}
        onAccepted={() => setAccepted(true)}
        onPolicyChange={discoveryResource.replace}
        onRetry={discoveryResource.retry}
      />
    </AccessPageShell>
  );
}
