// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import type { SecurityFailure } from "../../features/account-security/AccountSecurityApi";
import { message } from "../../i18n/messages";
import { ButtonLink } from "../Button/Button";
import { FormFeedback } from "../FormFeedback/FormFeedback";
import { securityFailureMessage } from "../SecurityCode/securityFailureMessage";
import styles from "./AccountSecurity.module.css";

export function SecurityFeedback({ failure, task = "security" }: {
  failure?: SecurityFailure;
  task?: "security" | "connect-provider";
}) {
  return (
    <>
      <FormFeedback message={failure === undefined ? undefined : securityFailureMessage(failure)} />
      {failure?.kind === "primary_required" || failure?.kind === "strong_required" ? (
        <ButtonLink className={styles.followUp} variant="secondary" href={`/account/reauthenticate?task=${task}`}>
          {message("webapp.reauthenticate.action")}
        </ButtonLink>
      ) : null}
      {failure?.kind === "no_session" ? (
        <ButtonLink className={styles.followUp} variant="secondary" href="/login">{message("webapp.security.sign_in")}</ButtonLink>
      ) : null}
    </>
  );
}
