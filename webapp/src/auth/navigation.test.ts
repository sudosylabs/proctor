// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it, vi } from "vitest";

import { navigateToProvider } from "./navigation";

describe("provider start navigation", () => {
  const origin = "https://campus.example.test";
  it("uses the absolute address on the installation's origin", () => {
    const assign = vi.fn<(url: string) => void>();
    navigateToProvider("/api/v1/auth/providers/cas/login?client_type=web", { origin, assign });
    expect(assign).toHaveBeenCalledExactlyOnceWith(origin + "/api/v1/auth/providers/cas/login?client_type=web");
  });

  it("reports an invalid destination and leaves the page in place", () => {
    const assign = vi.fn<(url: string) => void>();
    expect(() => navigateToProvider("https://other.example/login", { origin, assign })).toThrow();
    expect(assign).not.toHaveBeenCalled();
  });
});
