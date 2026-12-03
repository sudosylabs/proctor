// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import type { ReactNode } from "react";

import {
  captureFragmentCredential,
  type BrowserHistory,
  type BrowserLocation,
  type FragmentCredentialName,
} from "../auth/fragments";
import type { ReauthenticationTask } from "../features/reauthenticate/ReauthenticationApi";
import type { MessageID } from "../i18n/messages";

export type HostedLocation = BrowserLocation & { pathname: string };

// A hosted page reads what its URL may carry, removes everything else from
// browser history before React renders, and renders from that data alone.
export interface HostedRouteDescriptor<Data> {
  documentTitle: MessageID;
  capture(location: HostedLocation, history: BrowserHistory): Data;
  render(data: Data): ReactNode;
}

// hostedRoute keeps a page's captured data type attached to its renderer. The
// data type comes from capture alone; render only receives it.
export function hostedRoute<Data>(descriptor: {
  documentTitle: MessageID;
  capture(location: HostedLocation, history: BrowserHistory): Data;
  render(data: NoInfer<Data>): ReactNode;
}): HostedRouteDescriptor<Data> {
  return descriptor;
}

export type ExternalLoginNotice = { notice?: "external_login_failed" };

// Each credential keeps its own kind so a token captured for one purpose can
// never be handed to another route's request; there is no general token field.
export type FragmentToken<Kind extends string> = { credential?: { kind: Kind; value: string } };

export type DesktopProof<Kind extends string> = {
  state?: string;
  credential?: { kind: Kind; handle: string; value: string };
};

// noFragment accepts nothing from the URL fragment and removes any that came.
export function noFragment(location: HostedLocation, history: BrowserHistory): Record<never, never> {
  clearFragment(location, history);
  return {};
}

// externalLoginNotice accepts only the exact provider failure notice.
export function externalLoginNotice(location: HostedLocation, history: BrowserHistory): ExternalLoginNotice {
  const failed = location.hash === "#external_login=failed";
  clearFragment(location, history);
  return failed ? { notice: "external_login_failed" } : {};
}

// desktopState keeps only the request state. The provider callback has
// already bound this browser by cookie, so a handle or proof here is never a
// credential and leaves history at once.
export function desktopState(location: HostedLocation, history: BrowserHistory): { state?: string } {
  const sanitized = new URL(location.href);
  const state = boundedParameter(sanitized.searchParams.get("state"));
  sanitized.hash = "";
  sanitized.searchParams.delete("request");
  if (sanitized.href !== location.href) history.replaceState(history.state, "", sanitized);
  return state === undefined ? {} : { state };
}

// fragmentToken captures one purpose-typed, one-time credential from the
// fragment under name.
export function fragmentToken<Kind extends string>(
  kind: Kind,
  name: FragmentCredentialName,
): (location: HostedLocation, history: BrowserHistory) => FragmentToken<Kind> {
  return (location, history) => {
    const value = captureFragmentCredential(location, history, name);
    return value === undefined ? {} : { credential: { kind, value } };
  };
}

// desktopProof removes the one-use request handle and every fragment from
// browser history and keeps the bounded state and the purpose-typed proof.
export function desktopProof<Kind extends string>(
  kind: Kind,
): (location: HostedLocation, history: BrowserHistory) => DesktopProof<Kind> {
  return (location, history) => {
    const { state, credential } = captureDesktopProof(location, history, "proof");
    return {
      ...(state === undefined ? {} : { state }),
      ...(credential === undefined ? {} : { credential: { kind, ...credential } }),
    };
  };
}

// desktopProofOrNotice serves a page entered first with a one-use handle and
// proof, and again on the provider's return with only the failure notice.
export function desktopProofOrNotice<Kind extends string>(
  kind: Kind,
): (location: HostedLocation, history: BrowserHistory) => DesktopProof<Kind> & ExternalLoginNotice {
  const proof = desktopProof(kind);
  return (location, history) => {
    const failed = location.hash === "#external_login=failed";
    return { ...proof(location, history), ...(failed ? { notice: "external_login_failed" as const } : {}) };
  };
}

// reauthenticationTask accepts only fixed local tasks; a return URL or
// sensitive action must never ride in through the query.
export function reauthenticationTask(
  location: HostedLocation,
  history: BrowserHistory,
): { task: ReauthenticationTask } & ExternalLoginNotice {
  const url = new URL(location.href);
  const tasks = url.searchParams.getAll("task");
  const task = tasks.length === 1 && tasks[0] === "connect-provider" ? "connect-provider" : "security";
  const failed = url.hash === "#external_login=failed";
  url.hash = "";
  url.search = new URLSearchParams({ task }).toString();
  if (url.href !== location.href) history.replaceState(history.state, "", url);
  return { task, ...(failed ? { notice: "external_login_failed" as const } : {}) };
}

function captureDesktopProof(
  location: BrowserLocation,
  history: BrowserHistory,
  name: FragmentCredentialName,
): { state?: string; credential?: { handle: string; value: string } } {
  const url = new URL(location.href);
  const handle = boundedParameter(url.searchParams.get("request"));
  const state = boundedParameter(url.searchParams.get("state"));
  const fragmentParameters = new URLSearchParams(location.hash.startsWith("#") ? location.hash.slice(1) : location.hash);
  const value = fragmentParameters.get(name);
  const sanitized = new URL(location.href);
  sanitized.hash = "";
  sanitized.searchParams.delete("request");
  if (sanitized.href !== location.href) {
    history.replaceState(history.state, "", sanitized);
  }
  return {
    ...(state === undefined ? {} : { state }),
    ...(value === null || value === "" || fragmentParameters.size !== 1 || handle === undefined || state === undefined
      ? {}
      : { credential: { handle, value } }),
  };
}

function clearFragment(location: BrowserLocation, history: BrowserHistory): void {
  if (location.hash === "") {
    return;
  }
  const sanitized = new URL(location.href);
  sanitized.hash = "";
  history.replaceState(history.state, "", sanitized);
}

function boundedParameter(value: string | null): string | undefined {
  if (value === null || value === "" || value.length > 128) {
    return undefined;
  }
  return value;
}
