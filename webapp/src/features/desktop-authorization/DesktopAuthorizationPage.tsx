// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { AccessPageShell } from "../../components/AccessPageShell/AccessPageShell";
import { DesktopAuthorizationContent } from "../../components/DesktopAuthorization/DesktopAuthorizationContent";
import { message } from "../../i18n/messages";
import { desktopAccountName, type DesktopAuthorizationProof } from "./DesktopAuthorizationApi";
import { useDesktopAuthorizationJourney } from "./DesktopAuthorizationJourney";

export interface DesktopAuthorizationPageProps {
  proof?: DesktopAuthorizationProof;
  state?: string;
}

export function DesktopAuthorizationPage({ proof, state }: DesktopAuthorizationPageProps) {
  const journey = useDesktopAuthorizationJourney({ proof, state, servingOrigin: window.location.origin });
  const { account } = journey.snapshot;
  return (
    <AccessPageShell
      skipLabel={message("webapp.desktop_authorization.skip_to_main")}
      {...(account === undefined ? {} : { signedIn: { name: desktopAccountName(account) } })}
    >
      <DesktopAuthorizationContent journey={journey} />
    </AccessPageShell>
  );
}
