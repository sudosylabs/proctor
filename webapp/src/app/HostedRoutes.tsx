// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import type { ReactNode } from "react";

import type { BrowserHistory } from "../auth/fragments";
import { AuthorizationCompletePage } from "../features/authorization-complete/AuthorizationCompletePage";
import { AccountSecurityPage } from "../features/account-security/AccountSecurityPage";
import { ConnectProviderPage } from "../features/connect-provider/ConnectProviderPage";
import { DesktopAuthorizationPage } from "../features/desktop-authorization/DesktopAuthorizationPage";
import { DesktopReauthenticationPage } from "../features/desktop-reauthentication/DesktopReauthenticationPage";
import { ForgotPasswordPage } from "../features/forgot-password/ForgotPasswordPage";
import { JoinPage } from "../features/join/JoinPage";
import { LoginPage } from "../features/login/LoginPage";
import { LoginVerifyPage } from "../features/login-verify/LoginVerifyPage";
import { RegisterPage } from "../features/register/RegisterPage";
import { ReauthenticatePage } from "../features/reauthenticate/ReauthenticatePage";
import { ResetPasswordPage } from "../features/reset-password/ResetPasswordPage";
import { SetupPage } from "../features/setup/SetupPage";
import { UndoEmailChangePage } from "../features/undo-email-change/UndoEmailChangePage";
import { VerifyEmailPage } from "../features/verify-email/VerifyEmailPage";
import type { MessageID } from "../i18n/messages";
import {
  desktopProof,
  desktopProofOrNotice,
  desktopState,
  externalLoginNotice,
  fragmentToken,
  hostedRoute,
  noFragment,
  reauthenticationTask,
  type DesktopProof,
  type HostedLocation,
  type HostedRouteDescriptor,
} from "./hostedRoute";
import { isHostedRoute, type HostedRoute } from "./routes";

// One entry per hosted page. Its capture decides what the URL may carry, and
// its renderer receives exactly that data, so adding a page touches only this
// table, the server's serving declaration and the page's tests.
const definitions = {
  "/setup": hostedRoute({
    documentTitle: "webapp.setup.document_title",
    capture: noFragment,
    render: () => <SetupPage />,
  }),
  "/login": hostedRoute({
    documentTitle: "webapp.login.document_title",
    capture: externalLoginNotice,
    render: ({ notice }) => <LoginPage externalLoginFailed={notice === "external_login_failed"} />,
  }),
  "/login/verify": hostedRoute({
    documentTitle: "webapp.login_verify.document_title",
    capture: noFragment,
    render: () => <LoginVerifyPage />,
  }),
  "/register": hostedRoute({
    documentTitle: "webapp.register.document_title",
    capture: noFragment,
    render: () => <RegisterPage />,
  }),
  "/authorize/desktop": hostedRoute({
    documentTitle: "webapp.desktop_authorization.document_title",
    capture: desktopProof("desktop_browser_proof"),
    render: ({ state, credential }) => <DesktopAuthorizationPage state={state} proof={pageProof(state, credential)} />,
  }),
  "/authorize/desktop/verify": hostedRoute({
    documentTitle: "webapp.desktop_authorization.verify.document_title",
    capture: desktopState,
    render: ({ state }) => <DesktopAuthorizationPage state={state} />,
  }),
  "/reauthenticate/desktop": hostedRoute({
    documentTitle: "webapp.desktop_reauthentication.document_title",
    capture: desktopProofOrNotice("desktop_reauthentication_proof"),
    render: ({ state, credential, notice }) => (
      <DesktopReauthenticationPage
        state={state}
        providerFailed={notice === "external_login_failed"}
        proof={pageProof(state, credential)}
      />
    ),
  }),
  "/join": hostedRoute({
    documentTitle: "webapp.join.document_title",
    capture: fragmentToken("invitation_claim", "token"),
    render: ({ credential }) => <JoinPage claim={credential?.value} />,
  }),
  "/account/forgot-password": hostedRoute({
    documentTitle: "webapp.forgot_password.document_title",
    capture: noFragment,
    render: () => <ForgotPasswordPage />,
  }),
  "/account/reset-password": hostedRoute({
    documentTitle: "webapp.reset_password.document_title",
    capture: fragmentToken("password_reset_token", "token"),
    render: ({ credential }) => <ResetPasswordPage token={credential?.value} />,
  }),
  "/account/verify-email": hostedRoute({
    documentTitle: "webapp.verify_email.document_title",
    capture: fragmentToken("email_verification_token", "token"),
    render: ({ credential }) => <VerifyEmailPage token={credential?.value} />,
  }),
  "/account/undo-email-change": hostedRoute({
    documentTitle: "webapp.undo_email_change.document_title",
    capture: fragmentToken("email_change_undo_token", "token"),
    render: ({ credential }) => <UndoEmailChangePage token={credential?.value} />,
  }),
  "/account/connect-provider": hostedRoute({
    documentTitle: "webapp.connect_provider.document_title",
    capture: noFragment,
    render: () => <ConnectProviderPage />,
  }),
  "/authorization/complete": hostedRoute({
    documentTitle: "webapp.authorization_complete.document_title",
    capture: noFragment,
    render: () => <AuthorizationCompletePage />,
  }),
  "/account/security": hostedRoute({
    documentTitle: "webapp.security.document_title",
    capture: noFragment,
    render: () => <AccountSecurityPage />,
  }),
  "/account/reauthenticate": hostedRoute({
    documentTitle: "webapp.reauthenticate.document_title",
    capture: reauthenticationTask,
    render: ({ task, notice }) => (
      <ReauthenticatePage task={task} externalProofFailed={notice === "external_login_failed"} />
    ),
  }),
} satisfies { [R in HostedRoute]: unknown };

type CapturedData<Descriptor> = Descriptor extends HostedRouteDescriptor<infer Data> ? Data : never;

/** HostedPageData names what each hosted page captured from its URL. */
export type HostedPageData = { [R in HostedRoute]: CapturedData<(typeof definitions)[R]> };

// Restating the table over HostedPageData lets TypeScript pair each route's
// renderer with that route's data.
const descriptors: { [R in HostedRoute]: HostedRouteDescriptor<HostedPageData[R]> } = definitions;

export type HostedPageBootstrapFor<R extends HostedRoute> = { route: R; data: HostedPageData[R] };

// A bootstrap pairs a route with the data its own capture produced; only
// bootstrapHostedPage builds one outside tests.
export type HostedPageBootstrap = HostedPageBootstrapFor<HostedRoute>;

// bootstrapHostedPage runs before React renders so fragment credentials leave
// browser history first. Unknown paths get no bootstrap, not a fallback page.
export function bootstrapHostedPage(location: HostedLocation, history: BrowserHistory): HostedPageBootstrap | undefined {
  if (!isHostedRoute(location.pathname)) {
    return undefined;
  }
  return capture(location.pathname, location, history);
}

function capture<R extends HostedRoute>(route: R, location: HostedLocation, history: BrowserHistory): HostedPageBootstrapFor<R> {
  return { route, data: descriptors[route].capture(location, history) };
}

export function hostedRouteDocumentTitle(route: HostedRoute): MessageID {
  return descriptors[route].documentTitle;
}

export function renderHostedPage<R extends HostedRoute>(bootstrap: HostedPageBootstrapFor<R>): ReactNode {
  return descriptors[bootstrap.route].render(bootstrap.data);
}

export const authoredHostedRoutes = Object.freeze(Object.keys(descriptors) as HostedRoute[]);

function pageProof(state: string | undefined, credential: DesktopProof<string>["credential"]) {
  return credential !== undefined && state !== undefined
    ? { browserProof: credential.value, handle: credential.handle, state }
    : undefined;
}
