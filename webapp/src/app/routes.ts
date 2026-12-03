// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

// Generated from server/webui/hosted_routes.json. Do not edit.
export const hostedRoutes = [
  "/setup",
  "/login",
  "/login/verify",
  "/register",
  "/authorize/desktop",
  "/authorize/desktop/verify",
  "/reauthenticate/desktop",
  "/join",
  "/account/forgot-password",
  "/account/reset-password",
  "/account/verify-email",
  "/account/undo-email-change",
  "/account/connect-provider",
  "/authorization/complete",
  "/account/security",
  "/account/reauthenticate"
] as const;

export type HostedRoute = (typeof hostedRoutes)[number];

export function isHostedRoute(pathname: string): pathname is HostedRoute {
  return hostedRoutes.some((route) => route === pathname);
}
