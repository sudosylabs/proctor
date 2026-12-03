// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { type FormEvent, useEffect, useRef, useState } from "react";

import { desktopAccountName, type DesktopAuthorizationAccount, type DesktopAuthorizationContext, type DesktopAuthorizationProvider, type DesktopLocalAuthenticationSubmission } from "../../features/desktop-authorization/DesktopAuthorizationApi";
import type { DesktopAuthorizationJourney, DesktopJourneySnapshot, DesktopLocalFeedback, DesktopSecondFactorFeedback, DesktopTerminalState } from "../../features/desktop-authorization/DesktopAuthorizationJourney";
import { SecurityCodeForm } from "../SecurityCode/SecurityCodeForm";
import { formatDateTime } from "../../i18n/dateTime";
import { message } from "../../i18n/messages";
import { RailItem, TaskRail } from "../AccessPageShell/AccessPageShell";
import { AccessTaskIntro } from "../AccessTaskIntro/AccessTaskIntro";
import { AuthenticationCodeField, isCompleteAuthenticationCode, type AuthenticationCodeValue } from "../AuthenticationCodeField/AuthenticationCodeField";
import { Button, ButtonLink } from "../Button/Button";
import { Fact, FactList } from "../FactList/FactList";
import { FormFeedback } from "../FormFeedback/FormFeedback";
import { InputField } from "../InputField/InputField";
import { PasswordField } from "../InputField/PasswordField";
import { Loading } from "../Loading/Loading";
import {
  TaskState,
  TaskStateActions,
  TaskStateAnnouncement,
  type TaskStatus,
} from "../TaskState/TaskState";
import styles from "./DesktopAuthorization.module.css";

export interface DesktopAuthorizationContentProps {
  journey: DesktopAuthorizationJourney;
}

export function DesktopAuthorizationContent({ journey }: DesktopAuthorizationContentProps) {
  const { view, pending, focusHeading } = journey.snapshot;
  const feedback = journey.snapshot.feedback === "unavailable"
    ? message("webapp.desktop_authorization.error.unavailable") : undefined;
  const effectiveTerminal = view.kind === "approved" || view.kind === "canceled" ||
    view.kind === "invalid" || view.kind === "locked" || view.kind === "second_factor_expired" ? view.kind : undefined;
  if (effectiveTerminal !== undefined) {
    const heading = terminalCopy(effectiveTerminal).heading;
    return (
      <>
        <TaskStateAnnouncement
          message={focusHeading ? heading : ""}
        />
        <TerminalContent
          focusHeading={focusHeading}
          state={effectiveTerminal}
        />
      </>
    );
  }
  if (view.kind === "checking") {
    return (
      <>
        <TaskStateAnnouncement
          message={message("webapp.desktop_authorization.checking.heading")}
        />
        <TaskState
          body={message("webapp.desktop_authorization.checking.body")}
          busy
          heading={message("webapp.desktop_authorization.checking.heading")}
          headingID="desktop-heading"

        />
      </>
    );
  }
  if (view.kind === "unavailable") {
    return (
      <>
        <TaskStateAnnouncement
          message={message("webapp.desktop_authorization.unavailable.heading")}
        />
        <TaskState
          body={message("webapp.desktop_authorization.unavailable.body")}
          focusHeading={focusHeading}
          heading={message("webapp.desktop_authorization.unavailable.heading")}
          headingID="desktop-heading"
          status={{ label: message("webapp.desktop_authorization.status.unavailable"), tone: "warning" }}
        >
          <TaskStateActions>
            <Button disabled={pending !== undefined} onClick={journey.retry}>
              {message("webapp.desktop_authorization.unavailable.retry")}
            </Button>
          </TaskStateActions>
        </TaskState>
      </>
    );
  }
  if (view.kind === "authentication") {
    return (
      <AuthenticationContent
        authenticate={journey.authenticate}
        cancel={journey.cancel}
        context={view.context}
        onProvider={(provider) => journey.chooseProvider(provider.id)}
        pending={pending}
        feedback={feedback}
        focusHeading={focusHeading}
      />
    );
  }
  if (view.kind === "second_factor") {
    return (
      <SecondFactorContent
        cancel={journey.cancel}
        codeFeedback={journey.snapshot.codeFeedback}
        context={view.context}
        feedback={feedback}
        focusHeading={focusHeading}
        pending={pending}
        provider={view.secondFactor.provider}
        expiresAt={view.secondFactor.expiresAt}
        verify={journey.verifyCode}
      />
    );
  }
  if (view.kind !== "confirmation") return null;

  if (view.context.account === undefined) {
    return null;
  }
  return (
    <>
      <TaskStateAnnouncement
        message={message("webapp.desktop_authorization.heading")}
      />
      <section className={styles.page} aria-labelledby="desktop-heading">
        <AccessTaskIntro

          focusHeading={focusHeading}
          heading={message("webapp.desktop_authorization.heading")}
          body={message("webapp.desktop_authorization.lede", {
            Institution: view.context.installation,
          })}
          headingID="desktop-heading"
        />
        <AuthorizationDetails
          account={view.context.account}
          context={view.context}
        />
        <div className={styles.decision}>
          <TaskStateActions>
            <Button
              disabled={pending !== undefined && pending !== "approve"}
              isLoading={pending === "approve"}
              loadingLabel={message("webapp.desktop_authorization.approving")}
              onClick={journey.approve}
            >
              {message("webapp.desktop_authorization.approve")}
            </Button>
            <Button
              disabled={pending === "approve" || pending === "cancel"}
              isLoading={pending === "reset"}
              loadingLabel={message("webapp.desktop_authorization.resetting")}
              variant="secondary"
              onClick={journey.useAnotherAccount}
            >
              {message("webapp.desktop_authorization.use_another_account")}
            </Button>
            <Button
              disabled={pending === "approve" || pending === "reset"}
              isLoading={pending === "cancel"}
              loadingLabel={message("webapp.desktop_authorization.canceling")}
              variant="text"
              onClick={journey.cancel}
            >
              {message("webapp.desktop_authorization.cancel")}
            </Button>
          </TaskStateActions>
          <FormFeedback message={feedback} />
          <TaskRail>
            <RailItem heading={message("webapp.desktop_authorization.note.lead")}>
              <p>{message("webapp.desktop_authorization.note.body")}</p>
            </RailItem>
            <RailItem>
              <FactList>
                <Fact label={message("webapp.desktop_authorization.rail.expires")}>
                  <time dateTime={view.context.expiresAt}>{formatDateTime(view.context.expiresAt)}</time>
                </Fact>
              </FactList>
            </RailItem>
          </TaskRail>
        </div>
      </section>
    </>
  );
}

function AuthenticationContent({
  authenticate, cancel, context, feedback, onProvider, pending, focusHeading,
}: {
  authenticate(submission: DesktopLocalAuthenticationSubmission): Promise<DesktopLocalFeedback>;
  cancel(): void;
  context: DesktopAuthorizationContext;
  feedback?: string;
  onProvider(provider: DesktopAuthorizationProvider): void;
  pending: DesktopJourneySnapshot["pending"];
  focusHeading: boolean;
}) {
  return (
    <>
      <TaskStateAnnouncement
        message={message("webapp.desktop_authorization.authentication.heading")}
      />
      <section className={styles.page} aria-labelledby="desktop-heading">
        <AccessTaskIntro

          focusHeading={focusHeading}
          heading={message("webapp.desktop_authorization.authentication.heading")}
          body={message("webapp.desktop_authorization.authentication.body", {
            Institution: context.installation,
          })}
          headingID="desktop-heading"
        />
        {context.localLoginEnabled ? (
          <DesktopLocalLoginForm
            authenticate={authenticate}
            busy={pending !== undefined}
            authenticating={pending === "authenticate"}
          />
        ) : null}
        {context.externalProviders.length > 0 ? (
          <section
            className={context.localLoginEnabled
              ? `${styles.providerGroup} ${styles.afterLocal}`
              : styles.providerGroup}
            aria-labelledby="desktop-provider-heading"
          >
            <h2 id="desktop-provider-heading">
              {message("webapp.desktop_authorization.provider.group")}
            </h2>
            {context.externalProviders.map((provider) => (
              <Button
                key={provider.id}
                className={styles.provider}
                disabled={pending !== undefined}
                variant="secondary"
                onClick={() => onProvider(provider)}
              >
                {message("webapp.desktop_authorization.provider.continue", {
                  Provider: provider.display_name,
                })}
              </Button>
            ))}
          </section>
        ) : null}
        <Button
          disabled={pending !== undefined && pending !== "cancel"}
          isLoading={pending === "cancel"}
          loadingLabel={message("webapp.desktop_authorization.canceling")}
          variant="text"
          onClick={cancel}
        >
          {message("webapp.desktop_authorization.cancel")}
        </Button>
        <FormFeedback message={feedback} />
      </section>
    </>
  );
}

// After a provider that proved one factor, the person's own Proctor code
// finishes the sign-in before Proctor Desktop's request can be allowed.
function SecondFactorContent({
  cancel, codeFeedback, context, expiresAt, feedback, focusHeading, pending, provider, verify,
}: {
  cancel(): void;
  codeFeedback?: DesktopSecondFactorFeedback;
  context: DesktopAuthorizationContext;
  expiresAt: string;
  feedback?: string;
  focusHeading: boolean;
  pending: DesktopJourneySnapshot["pending"];
  provider: string;
  verify(code: string): Promise<void>;
}) {
  const formMessage = codeFeedback === "rate_limited"
    ? message("webapp.desktop_reauthentication.rate_limited") : feedback;
  return (
    <>
      <TaskStateAnnouncement
        message={pending === "verify" ? message("webapp.second_factor.verifying") : message("webapp.login.mfa.heading")}
      />
      <section className={styles.page} aria-labelledby="desktop-heading">
        <AccessTaskIntro
          focusHeading={focusHeading}
          heading={message("webapp.login.mfa.heading")}
          body={message("webapp.desktop_authorization.second_factor.lede", { Provider: provider })}
          headingID="desktop-heading"
        />
        <SecurityCodeForm
          pending={pending === "verify"}
          onSubmit={verify}
          errorMessage={codeFeedback === "code_invalid" ? message("webapp.second_factor.code_invalid") : undefined}
          cancel={
            <Button
              disabled={pending !== undefined && pending !== "cancel"}
              isLoading={pending === "cancel"}
              loadingLabel={message("webapp.desktop_authorization.canceling")}
              variant="text"
              onClick={cancel}
            >
              {message("webapp.desktop_authorization.cancel")}
            </Button>
          }
        />
        <FormFeedback message={formMessage} />
        <TaskRail>
          <RailItem heading={message("webapp.desktop_authorization.second_factor.rail.next.heading")}>
            <p>{message("webapp.desktop_authorization.second_factor.rail.next.body")}</p>
          </RailItem>
          <RailItem>
            <FactList>
              <Fact label={message("webapp.login_verify.rail.signed_in_with")}>{provider}</Fact>
              <Fact label={message("webapp.desktop_authorization.device")}>
                {context.deviceName || message("webapp.desktop_authorization.device_fallback")}
              </Fact>
              <Fact label={message("webapp.desktop_authorization.second_factor.rail.finish_by")}>
                <time dateTime={expiresAt}>{formatDateTime(expiresAt)}</time>
              </Fact>
            </FactList>
          </RailItem>
          <RailItem heading={message("webapp.desktop_authorization.note.lead")}>
            <p>{message("webapp.desktop_authorization.note.body")}</p>
          </RailItem>
        </TaskRail>
      </section>
    </>
  );
}

function DesktopLocalLoginForm({ authenticate, busy, authenticating }: {
  authenticate(submission: DesktopLocalAuthenticationSubmission): Promise<DesktopLocalFeedback>;
  busy: boolean;
  authenticating: boolean;
}) {
  const [loginID, setLoginID] = useState("");
  const [password, setPassword] = useState("");
  const [mfaCode, setMFACode] = useState<AuthenticationCodeValue>({ kind: "authenticator", code: "" });
  const [mfaRequired, setMFARequired] = useState(false);
  const [formError, setFormError] = useState<string>();
  const loginIDRef = useRef<HTMLInputElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const mfaCodeRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (mfaRequired) {
      mfaCodeRef.current?.focus();
    }
  }, [mfaRequired]);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) {
      return;
    }
    if (loginID.trim() === "") {
      setFormError(message("webapp.login.form.error.username_required"));
      loginIDRef.current?.focus();
      return;
    }
    if (password === "") {
      setFormError(message("webapp.login.form.error.password_required"));
      passwordRef.current?.focus();
      return;
    }
    if (mfaRequired && !isCompleteAuthenticationCode(mfaCode)) {
      setFormError(message("webapp.login.form.error.mfa_invalid"));
      mfaCodeRef.current?.focus();
      return;
    }

    setFormError(undefined);
    const result = await authenticate({
      loginID,
      password,
      ...(mfaRequired ? { mfaCode: mfaCode.code } : {}),
    });
    if (result === "authenticated") {
      setPassword("");
      setMFACode({ kind: "authenticator", code: "" });
      return;
    }
    if (result === "mfa_required") {
      setMFARequired(true);
      setMFACode({ kind: "authenticator", code: "" });
      return;
    }
    if (result === "mfa_invalid") {
      setFormError(message("webapp.login.form.error.mfa_invalid"));
      requestAnimationFrame(() => mfaCodeRef.current?.focus());
      return;
    }
    if (result === "invalid_credentials") {
      setFormError(message("webapp.login.form.error.invalid_credentials"));
      return;
    }
    if (result === "rate_limited") {
      setFormError(message("webapp.login.form.error.rate_limited"));
      return;
    }
  }

  return (
    <form className={styles.form} onSubmit={submit} aria-busy={busy} noValidate>
      <InputField
        ref={loginIDRef}
        id="desktop-login-id"
        name="login_id"
        label={message("webapp.login.form.email_or_username")}
        type="text"
        autoCapitalize="none"
        autoComplete="username"
        spellCheck={false}
        value={loginID}
        required
        onChange={(event) => {
          setLoginID(event.currentTarget.value);
          setFormError(undefined);
        }}
      />
      <PasswordField
        ref={passwordRef}
        id="desktop-password"
        name="password"
        label={message("webapp.login.form.password")}
        autoComplete="current-password"
        value={password}
        hidePasswordLabel={message("webapp.form.password_hide")}
        showPasswordLabel={message("webapp.form.password_show")}
        toggleDisabled={busy}
        required
        onChange={(event) => {
          setPassword(event.currentTarget.value);
          setFormError(undefined);
        }}
      />
      {mfaRequired ? (
        <AuthenticationCodeField
          ref={mfaCodeRef}
          id="desktop-mfa-code"
          name="mfa_code"
          value={mfaCode}
          disabled={busy}
          onChange={(value) => {
            setMFACode(value);
            setFormError(undefined);
          }}
        />
      ) : null}
      <Button
        disabled={busy}
        isLoading={authenticating}
        loadingLabel={message("webapp.login.form.signing_in")}
        type="submit"
      >
        {message("webapp.login.form.sign_in")}
      </Button>
      <FormFeedback message={formError} />
    </form>
  );
}

function AuthorizationDetails({
  account,
  context,
}: {
  account: DesktopAuthorizationAccount;
  context: DesktopAuthorizationContext;
}) {
  const name = desktopAccountName(account);
  return (
    <FactList aria-label={message("webapp.desktop_authorization.facts.label")}>
      <Fact label={message("webapp.desktop_authorization.account")}>
        {name === account.username ? <span translate="no">{account.username}</span> : name}
        <span className={styles.accountEmail}>
          {" · "}
          <span translate="no">{account.email}</span>
        </span>
      </Fact>
      <Fact label={message("webapp.desktop_authorization.device")}>
        {context.deviceName || message("webapp.desktop_authorization.device_fallback")}
      </Fact>
      <Fact label={message("webapp.desktop_authorization.requested")}>
        <time dateTime={context.requestedAt}>{formatDateTime(context.requestedAt)}</time>
      </Fact>
    </FactList>
  );
}

function TerminalContent({
  focusHeading,
  state,
}: {
  focusHeading: boolean;
  state: DesktopTerminalState;
}) {
  const content = terminalCopy(state);
  return (
    <TaskState
      body={content.body}
      focusHeading={focusHeading}
      heading={content.heading}
      headingID="desktop-heading"
      status={content.status}
    >
      {state === "approved" ? (
        <Loading
          announce={false}
          className={styles.returning}
          label={message("webapp.desktop_authorization.approved.returning")}
          showLabel
        />
      ) : null}
      {state === "invalid" ? (
        <TaskStateActions>
          <ButtonLink href="/login" variant="secondary">
            {message("webapp.desktop_authorization.return_to_sign_in")}
          </ButtonLink>
        </TaskStateActions>
      ) : null}
    </TaskState>
  );
}

function terminalCopy(state: DesktopTerminalState): {
  body: string;
  heading: string;
  status?: TaskStatus;
} {
  switch (state) {
    case "approved":
      return {
        status: { label: message("webapp.desktop_authorization.status.approved"), tone: "success" },
        heading: message("webapp.desktop_authorization.approved.heading"),
        body: message("webapp.desktop_authorization.approved.body"),
      };
    case "canceled":
      return {
        heading: message("webapp.desktop_authorization.canceled.heading"),
        body: message("webapp.desktop_authorization.canceled.body"),
      };
    case "locked":
      return {
        status: { label: message("webapp.desktop_authorization.status.locked"), tone: "warning" },
        heading: message("webapp.desktop_authorization.locked.heading"),
        body: message("webapp.desktop_authorization.locked.body"),
      };
    case "invalid":
      return {
        status: { label: message("webapp.desktop_authorization.status.invalid"), tone: "danger" },
        heading: message("webapp.desktop_authorization.invalid.heading"),
        body: message("webapp.desktop_authorization.invalid.body"),
      };
    case "second_factor_expired":
      return {
        status: { label: message("webapp.desktop_authorization.second_factor.expired.status"), tone: "danger" },
        heading: message("webapp.desktop_authorization.second_factor.expired.heading"),
        body: message("webapp.desktop_authorization.second_factor.expired.body"),
      };
  }
}
