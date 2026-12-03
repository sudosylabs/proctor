// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { isValidElement, type ReactElement } from "react";
import { describe, expect, it } from "vitest";

import { DesktopAuthorizationPage } from "../features/desktop-authorization/DesktopAuthorizationPage";
import { JoinPage } from "../features/join/JoinPage";
import { ResetPasswordPage } from "../features/reset-password/ResetPasswordPage";
import { UndoEmailChangePage } from "../features/undo-email-change/UndoEmailChangePage";
import { VerifyEmailPage } from "../features/verify-email/VerifyEmailPage";
import {
  authoredHostedRoutes,
  bootstrapHostedPage,
  hostedRouteDocumentTitle,
  renderHostedPage,
  type HostedPageBootstrap,
} from "./HostedRoutes";
import { fragmentToken, hostedRoute } from "./hostedRoute";
import { hostedRoutes } from "./routes";

function bootstrap(path: string, hash = "") {
  const replacements: string[] = [];
  const value = bootstrapHostedPage(
    {
      href: `https://proctor.example${path}${hash}`,
      hash,
      pathname: path.split("?", 1)[0] ?? path,
    },
    {
      state: null,
      replaceState: (_state, _unused, url) => replacements.push(String(url)),
    },
  );
  return { replacements, value };
}

describe("hosted route descriptors", () => {
  it("is exhaustive against the generated server route catalog", () => {
    expect(authoredHostedRoutes).toEqual(hostedRoutes);
  });

  it("assigns one localized document purpose to every hosted route", () => {
    expect(
      Object.fromEntries(
        hostedRoutes.map((route) => [
          route,
          hostedRouteDocumentTitle(route),
        ]),
      ),
    ).toEqual({
      "/setup": "webapp.setup.document_title",
      "/login": "webapp.login.document_title",
      "/login/verify": "webapp.login_verify.document_title",
      "/register": "webapp.register.document_title",
      "/authorize/desktop": "webapp.desktop_authorization.document_title",
      "/authorize/desktop/verify": "webapp.desktop_authorization.verify.document_title",
      "/reauthenticate/desktop": "webapp.desktop_reauthentication.document_title",
      "/join": "webapp.join.document_title",
      "/account/forgot-password": "webapp.forgot_password.document_title",
      "/account/reset-password": "webapp.reset_password.document_title",
      "/account/verify-email": "webapp.verify_email.document_title",
      "/account/undo-email-change": "webapp.undo_email_change.document_title",
      "/account/connect-provider": "webapp.connect_provider.document_title",
      "/account/security": "webapp.security.document_title",
      "/account/reauthenticate": "webapp.reauthenticate.document_title",
      "/authorization/complete":
        "webapp.authorization_complete.document_title",
    });
  });

  it("renders every route and no unknown fallback", () => {
    const bootstraps: HostedPageBootstrap[] = hostedRoutes.map((route) => bootstrap(route).value!);
    for (const value of bootstraps) {
      expect(isValidElement(renderHostedPage(value))).toBe(true);
    }
    expect(bootstrap("/").value).toBeUndefined();
  });
});

describe("hosted route bootstrap", () => {
  it("limits reauthentication to exact tasks and removes arbitrary return targets", () => {
    expect(bootstrap("/account/reauthenticate?task=connect-provider&return_to=https://elsewhere.example", "#external_login=failed")).toEqual({
      replacements: ["https://proctor.example/account/reauthenticate?task=connect-provider"],
      value: { route: "/account/reauthenticate", data: { task: "connect-provider", notice: "external_login_failed" } },
    });
    for (const query of ["", "?task=unknown", "?task=security&task=connect-provider", "?return_to=//elsewhere.example"]) {
      expect(bootstrap(`/account/reauthenticate${query}`, "#token=secret")).toEqual({
        replacements: ["https://proctor.example/account/reauthenticate?task=security"],
        value: { route: "/account/reauthenticate", data: { task: "security" } },
      });
    }
  });

  it("sanitizes unexpected fragments on every credential-free route", () => {
    for (const route of [
      "/setup",
      "/register",
      "/account/forgot-password",
      "/account/connect-provider",
      "/account/security",
      "/authorization/complete",
    ] as const) {
      const result = bootstrap(route, "#unexpected=secret");
      expect(result.replacements).toEqual([
        `https://proctor.example${route}`,
      ]);
      expect(result.value).toEqual({ route, data: {} });
    }
  });

  it("captures only the exact login notice and sanitizes everything else", () => {
    expect(bootstrap("/login", "#external_login=failed")).toEqual({
      replacements: ["https://proctor.example/login"],
      value: { route: "/login", data: { notice: "external_login_failed" } },
    });
    expect(bootstrap("/login", "#token=secret")).toEqual({
      replacements: ["https://proctor.example/login"],
      value: { route: "/login", data: {} },
    });
  });

  it.each([
    ["/join", "invitation_claim"],
    ["/account/reset-password", "password_reset_token"],
    ["/account/verify-email", "email_verification_token"],
    ["/account/undo-email-change", "email_change_undo_token"],
  ] as const)("purpose-types and sanitizes %s tokens", (route, kind) => {
    const result = bootstrap(route, "#token=secret");
    expect(result.replacements).toEqual([`https://proctor.example${route}`]);
    expect(result.value).toEqual({
      route,
      data: { credential: { kind, value: "secret" } },
    });
  });

  it.each([
    "/join",
    "/account/reset-password",
    "/account/verify-email",
    "/account/undo-email-change",
  ] as const)("rejects and removes a wrong credential on %s", (route) => {
    const result = bootstrap(route, "#proof=secret");
    expect(result.replacements).toEqual([`https://proctor.example${route}`]);
    expect(result.value).toEqual({ route, data: {} });
  });

  it("captures the Desktop proof and bounds its query evidence", () => {
    expect(
      bootstrap(
        "/authorize/desktop?request=handle&state=state",
        "#proof=secret",
      ),
    ).toEqual({
      replacements: [
        "https://proctor.example/authorize/desktop?state=state",
      ],
      value: {
        route: "/authorize/desktop",
        data: {
          state: "state",
          credential: {
            kind: "desktop_browser_proof",
            handle: "handle",
            value: "secret",
          },
        },
      },
    });

    const oversizedState = "s".repeat(129);
    expect(
      bootstrap(
        `/authorize/desktop?request=handle&state=${oversizedState}`,
        "#proof=secret",
      ).value,
    ).toEqual({
      route: "/authorize/desktop",
      data: {},
    });

    expect(bootstrap("/authorize/desktop?state=state")).toEqual({
      replacements: [],
      value: { route: "/authorize/desktop", data: { state: "state" } },
    });

    expect(bootstrap("/authorize/desktop", "#token=secret")).toEqual({
      replacements: ["https://proctor.example/authorize/desktop"],
      value: { route: "/authorize/desktop", data: {} },
    });
  });

  it("keeps only the request state on the Desktop code step", () => {
    // The provider callback has already bound this browser by cookie; a
    // handle or proof here is never a credential and leaves history at once.
    expect(bootstrap("/authorize/desktop/verify?state=state&request=handle", "#proof=secret")).toEqual({
      replacements: ["https://proctor.example/authorize/desktop/verify?state=state"],
      value: { route: "/authorize/desktop/verify", data: { state: "state" } },
    });
    expect(bootstrap("/authorize/desktop/verify", "").value).toEqual({ route: "/authorize/desktop/verify", data: {} });
  });

  it("captures the Desktop reauthentication proof and the provider failure notice", () => {
    expect(
      bootstrap("/reauthenticate/desktop?request=handle&state=state", "#proof=secret"),
    ).toEqual({
      replacements: ["https://proctor.example/reauthenticate/desktop?state=state"],
      value: {
        route: "/reauthenticate/desktop",
        data: {
          state: "state",
          credential: { kind: "desktop_reauthentication_proof", handle: "handle", value: "secret" },
        },
      },
    });
    expect(bootstrap("/reauthenticate/desktop?state=state", "#external_login=failed")).toEqual({
      replacements: ["https://proctor.example/reauthenticate/desktop?state=state"],
      value: { route: "/reauthenticate/desktop", data: { state: "state", notice: "external_login_failed" } },
    });
    expect(bootstrap("/reauthenticate/desktop?state=state", "#proof=secret").value).toEqual({
      route: "/reauthenticate/desktop", data: { state: "state" },
    });
  });
});

describe("purpose-specific page projection", () => {
  it("passes each one-time credential only to its owning page", () => {
    const join = renderHostedPage({
      route: "/join",
      data: { credential: { kind: "invitation_claim", value: "claim" } },
    }) as ReactElement<{ claim?: string }>;
    expect(join.type).toBe(JoinPage);
    expect(join.props.claim).toBe("claim");

    const reset = renderHostedPage({
      route: "/account/reset-password",
      data: { credential: { kind: "password_reset_token", value: "reset" } },
    }) as ReactElement<{ token?: string }>;
    expect(reset.type).toBe(ResetPasswordPage);
    expect(reset.props.token).toBe("reset");

    const verify = renderHostedPage({
      route: "/account/verify-email",
      data: { credential: { kind: "email_verification_token", value: "verify" } },
    }) as ReactElement<{ token?: string }>;
    expect(verify.type).toBe(VerifyEmailPage);
    expect(verify.props.token).toBe("verify");

    const undo = renderHostedPage({
      route: "/account/undo-email-change",
      data: { credential: { kind: "email_change_undo_token", value: "undo" } },
    }) as ReactElement<{ token?: string }>;
    expect(undo.type).toBe(UndoEmailChangePage);
    expect(undo.props.token).toBe("undo");

    const desktop = renderHostedPage({
      route: "/authorize/desktop",
      data: {
        credential: {
          kind: "desktop_browser_proof",
          handle: "handle",
          value: "proof",
        },
        state: "state",
      },
    }) as ReactElement<{ proof?: { browserProof: string } }>;
    expect(desktop.type).toBe(DesktopAuthorizationPage);
    expect(desktop.props.proof?.browserProof).toBe("proof");
  });
});

describe("adding a hosted page", () => {
  it("needs only a descriptor for another one-time credential page", () => {
    // A new page reuses the shared capture; its data type and the credential
    // kind its renderer may read come from that descriptor alone.
    const descriptor = hostedRoute({
      documentTitle: "webapp.undo_email_change.document_title",
      capture: fragmentToken("example_confirmation_token", "token"),
      render: ({ credential }) => <UndoEmailChangePage token={credential?.value} />,
    });
    const replacements: string[] = [];
    const data = descriptor.capture(
      { href: "https://proctor.example/account/example#token=secret", hash: "#token=secret", pathname: "/account/example" },
      { state: null, replaceState: (_state, _unused, url) => replacements.push(String(url)) },
    );

    expect(replacements).toEqual(["https://proctor.example/account/example"]);
    expect(data).toEqual({ credential: { kind: "example_confirmation_token", value: "secret" } });
    const page = descriptor.render(data) as ReactElement<{ token?: string }>;
    expect(page.props.token).toBe("secret");
  });
});
