// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { expect, test, type Page } from "@playwright/test";

import desktopAuthorizationDocumentationFixture from "../fixtures/documentation-desktop-authorization.json" with {
  type: "json",
};

const canonicalOrigin = "http://127.0.0.1:5173";

function requiredFixtureValue(value: string | null, name: string) {
  if (!value) {
    throw new Error(`Documentation fixture is missing ${name}`);
  }
  return value;
}

const desktopAuthorizationDocumentationRoute = new URL(
  desktopAuthorizationDocumentationFixture.route,
  canonicalOrigin,
);
const desktopAuthorizationDocumentationFragment = new URLSearchParams(
  desktopAuthorizationDocumentationRoute.hash.slice(1),
);

const defaultDiscovery = {
  discovery_version: 1,
  password_minimum_length: 14,
  canonical_origin: canonicalOrigin,
  initialized: true,
  capabilities: {
    local_login: true,
    public_registration: true,
    invitation_admission: true,
    desktop_authorization: true,
  },
  desktop_authorization: {
    protocol: "proctor-desktop-authorization",
    minimum_version: 1,
    maximum_version: 1,
  },
  institution: {
    id: "institution-1",
    name: "northbridge",
    display_name:
      desktopAuthorizationDocumentationFixture.synthetic_context.institution,
  },
  providers: [
    {
      id: "university-oidc",
      display_name: "University SSO",
      type: "oidc",
    },
  ],
};

const defaultDesktopAuthorization = {
  handle: requiredFixtureValue(
    desktopAuthorizationDocumentationRoute.searchParams.get("request"),
    "route request handle",
  ),
  state: requiredFixtureValue(
    desktopAuthorizationDocumentationRoute.searchParams.get("state"),
    "route state",
  ),
  browserProof: requiredFixtureValue(
    desktopAuthorizationDocumentationFragment.get("proof"),
    "route browser proof",
  ),
  account: {
    id: "user-1",
    username:
      desktopAuthorizationDocumentationFixture.synthetic_context.username,
    display_name:
      desktopAuthorizationDocumentationFixture.synthetic_context.display_name,
    email: "student.one@example.edu",
  },
  requestedAt: "2026-08-18T11:58:00.000Z",
  deviceName:
    desktopAuthorizationDocumentationFixture.synthetic_context.device_name,
};

async function mockDiscovery(
  page: Page,
  discovery: Record<string, unknown> = defaultDiscovery,
) {
  await page.route("**/api/v1/discovery", async (route) => {
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify(discovery),
    });
  });
}

async function mockSetupStatus(page: Page, initialized = false) {
  await page.route("**/api/v1/bootstrap", async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({ initialized }),
    });
  });
}

async function mockCurrentUser(
  page: Page,
  account = defaultDesktopAuthorization.account,
) {
  await page.route("**/api/v1/users/me", async (route) => {
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify(account),
    });
  });
}

async function mockProviders(page: Page) {
  await page.route("**/api/v1/auth/providers", async (route) => {
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({ items: defaultDiscovery.providers }),
    });
  });
}

async function mockDesktopAuthorization(
  page: Page,
  {
    currentSession = true,
    request = defaultDesktopAuthorization,
  }: {
    currentSession?: boolean;
    request?: typeof defaultDesktopAuthorization;
  } = {},
) {
  let authenticated = false;
  let bindings = 0;
  let sessionProofs = 0;
  const context = () => ({
    state: authenticated ? "authenticated" : "bound",
    ...(authenticated
      ? {
          account: {
            ...request.account,
          },
        }
      : {}),
    device_name: request.deviceName,
    requested_at: request.requestedAt,
    expires_at: new Date(Date.now() + 300_000).toISOString(),
    local_login_enabled: !authenticated,
    external_providers: authenticated ? [] : defaultDiscovery.providers,
  });

  await page.route(
    "**/api/v1/auth/desktop/authorizations/bind",
    async (route) => {
      bindings += 1;
      expect(await route.request().postDataJSON()).toEqual({
        handle: request.handle,
        browser_proof: request.browserProof,
        state: request.state,
      });
      await route.fulfill({ status: 204 });
    },
  );
  await page.route(
    "**/api/v1/auth/desktop/authorizations/context",
    async (route) => {
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify(context()),
      });
    },
  );
  await page.route(
    "**/api/v1/auth/desktop/authorizations/authenticate/session",
    async (route) => {
      sessionProofs += 1;
      if (!currentSession) {
        await route.fulfill({
          status: 401,
          contentType: "application/problem+json",
          body: JSON.stringify({
            type: "/problems/authentication-required",
            title: "Authentication required",
            status: 401,
            code: "authentication.required",
          }),
        });
        return;
      }
      authenticated = true;
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify(context()),
      });
    },
  );
  return {
    authenticate() {
      authenticated = true;
    },
    reset() {
      authenticated = false;
    },
    bindingCount() {
      return bindings;
    },
    sessionProofCount() {
      return sessionProofs;
    },
  };
}

const registrationAcknowledgment =
  "I understand that an account doesn’t by itself give me access to any classes or exams.";

async function submissionGeometry(page: Page, firstControl: string) {
  return page.evaluate((selector) => {
    const control = document.querySelector<HTMLElement>(selector)!;
    const button = document.querySelector<HTMLButtonElement>(
      'button[type="submit"]',
    )!;
    const feedback = document.querySelector<HTMLElement>(
      "[data-proctor-form-feedback]",
    )!;
    const documentTop = (element: HTMLElement) =>
      element.getBoundingClientRect().top + window.scrollY;

    return {
      buttonTop: documentTop(button),
      controlTop: documentTop(control),
      feedbackHeight: feedback.getBoundingClientRect().height,
    };
  }, firstControl);
}

async function expectPersistentSubmissionFailure(
  page: Page,
  expectedMessage: string,
  before: Awaited<ReturnType<typeof submissionGeometry>>,
  firstControl: string,
) {
  const feedback = page.locator("[data-proctor-form-feedback]");
  await expect(feedback).toHaveAttribute("role", "status");
  await expect(feedback).toHaveAttribute("aria-live", "polite");
  await expect(feedback).toContainText(expectedMessage);
  await expect(feedback.locator('[data-proctor-icon="error"]')).toBeVisible();
  await expect(feedback.locator("[data-proctor-notice]")).toHaveCount(0);
  await expect(feedback).not.toBeFocused();

  const after = await submissionGeometry(page, firstControl);
  // Firefox can re-round fractional layout by a few hundred-thousandths of a
  // pixel when the region below opens; any visible shift is far larger.
  expect(after.controlTop).toBeCloseTo(before.controlTop, 1);
  expect(after.buttonTop).toBeCloseTo(before.buttonTop, 1);
  // The empty region reserves no space; it opens only for the message.
  expect(before.feedbackHeight).toBe(0);
  expect(after.feedbackHeight).toBeGreaterThan(0);
  expect(
    await feedback.evaluate((element) => {
      const button = element.parentElement?.querySelector('button[type="submit"]');
      return (
        button !== null &&
        (button.compareDocumentPosition(element) &
          Node.DOCUMENT_POSITION_FOLLOWING) !==
          0
      );
    }),
  ).toBe(true);
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`${colorScheme} presentation selects the governed favicon and lockup`, { tag: "@cross-browser" }, async ({
    page,
  }) => {
    await page.emulateMedia({ colorScheme });
    await mockDiscovery(page);
    await page.goto("/login");

    const activeFavicons = await page.evaluate(() =>
      Array.from(
        document.querySelectorAll<HTMLLinkElement>('link[rel="icon"]'),
      )
        .filter((link) => link.media === "" || matchMedia(link.media).matches)
        .map((link) => new URL(link.href).pathname),
    );
    const expectedMark = `proctor-favicon-${colorScheme}`;
    expect(activeFavicons).toHaveLength(2);
    expect(activeFavicons.every((href) => href.includes(expectedMark))).toBe(
      true,
    );
    expect(activeFavicons.some((href) => href.includes("black"))).toBe(false);

    const lockup = page.getByRole("img", { name: "Proctor" });
    await expect(lockup).toBeVisible();
    const masthead = await lockup.evaluate((image) => {
      const header = image.closest("header");
      const identity = image.parentElement;
      return {
        first: header?.firstElementChild === identity && identity?.firstElementChild === image,
        children: Array.from(identity?.children ?? []).map((child) =>
          child === image ? "lockup" : child.textContent,
        ),
      };
    });
    expect(masthead.first).toBe(true);
    expect(masthead.children).toEqual([
      "lockup",
      defaultDiscovery.institution.display_name,
    ]);
    const currentSource = await lockup.evaluate(
      (image: HTMLImageElement) => image.currentSrc,
    );
    if (currentSource.startsWith("data:")) {
      const selectedLockup = decodeURIComponent(currentSource);
      expect(selectedLockup).toContain("fill='#5C00AA'");
      expect(selectedLockup).toContain(
        colorScheme === "dark" ? "fill='#FFFFFF'" : "fill='#161616'",
      );
    } else {
      expect(new URL(currentSource).pathname).toContain(
        colorScheme === "dark"
          ? "proctor-lockup-dark"
          : "proctor-lockup-light",
      );
    }
  });
}

test("setup validates and atomically submits the installation", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await page.route("**/api/v1/bootstrap", async (route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({ initialized: false }),
      });
      return;
    }
    expect(await route.request().postDataJSON()).toEqual({
      bootstrap_secret: "operator-secret",
      institution: {
        name: "northbridge-university",
        display_name: "Northbridge University",
        description: "Examination services",
      },
      administrator: {
        email: "initial-admin@example.edu",
        username: "initial-admin",
        display_name: "Initial Administrator",
      },
      password: "private-bootstrap-password",
    });
    await route.fulfill({
      status: 201,
      contentType: "application/json",
      body: JSON.stringify({ state: {} }),
    });
  });

  await page.goto("/setup#unexpected=private");
  await expect(page).toHaveURL(`${canonicalOrigin}/setup`);
  await expect(page).toHaveTitle("Set up Proctor · Proctor");
  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "Set up your institution",
    }),
  ).toBeVisible();
  await expect(page.getByText("Set up Proctor", { exact: true })).toHaveCount(0);

  await page.getByRole("button", { name: "Create institution" }).click();
  await expect(page.locator("#institution-display-name")).toBeFocused();
  await expect(page.getByText("Enter the institution’s name.")).toBeVisible();
  await expect(page.getByText("Enter the setup key.")).toBeVisible();

  await page.getByLabel("Institution name").fill("Northbridge University");
  await page.getByLabel("Short name").fill("northbridge-university");
  await page.getByLabel("Description (optional)").fill("Examination services");
  await page
    .getByLabel("Your full name (optional)")
    .fill("Initial Administrator");
  await page.getByLabel("Your email").fill("initial-admin@example.edu");
  await page.getByLabel("Username").fill("initial-admin");
  await page.locator("#administrator-password").fill("private-bootstrap-password");
  await page.getByRole("textbox", { name: "Setup key" }).fill("operator-secret");
  await page.getByRole("button", { name: "Create institution" }).click();

  const done = page.getByRole("heading", {
    level: 1,
    name: "Northbridge University is ready",
  });
  await expect(done).toBeVisible();
  await expect(done).toBeFocused();
  await expect(page.locator("body")).not.toContainText("already");
  const facts = page.getByRole("main").locator("[data-proctor-fact-list]");
  await expect(facts).toHaveAttribute("aria-label", "What setup created");
  await expect(facts.locator("dt")).toHaveText(["Institution", "Administrator"]);
  await expect(facts.locator("dd")).toHaveText([
    "Northbridge University",
    "Initial Administrator · initial-admin@example.edu",
  ]);
  await expect(page.getByRole("link", { name: "Sign in" })).toHaveAttribute(
    "href",
    "/login",
  );
  await expect(page.locator("body")).not.toContainText("operator-secret");
  await expect(page.locator("body")).not.toContainText("private-bootstrap-password");
});

test("setup refuses to replace an initialized installation", async ({ page }) => {
  await mockSetupStatus(page, true);
  await page.goto("/setup");

  await expect(
    page.getByRole("heading", { level: 1, name: "Proctor is already set up" }),
  ).toBeVisible();
  await expect(page.getByLabel("Setup key")).toHaveCount(0);
  await expect(page.locator("[data-proctor-fact-list]")).toHaveCount(0);
});

test("public registration submits only account input and enters verification", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await mockDiscovery(page);
  await page.route("**/api/v1/auth/register", async (route) => {
    expect(await route.request().postDataJSON()).toEqual({
      email: "student.one@example.edu",
      first_name: "Ada",
      last_name: "Okafor",
      username: "student.one",
      password: "private-registration-password",
    });
    await route.fulfill({ status: 202 });
  });

  await page.goto("/register#unexpected=private");
  await expect(page).toHaveURL(`${canonicalOrigin}/register`);
  await expect(page).toHaveTitle("Create an account · Proctor");
  await expect(
    page.getByRole("banner").getByText("Northbridge Institute", { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("complementary", { name: "About this page" })).toContainText(
    "Need help? Contact Northbridge Institute.",
  );

  await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
  await expect(
    page.getByRole("heading", { level: 1, name: "Create your Proctor account" }),
  ).toBeVisible();
  await expect(
    page.getByText(
      "For Northbridge Institute. You’ll confirm your email before you can sign in.",
    ),
  ).toBeVisible();
  // Password rules are read before the person types.
  await expect(page.locator("#registration-password")).toHaveAccessibleDescription(
    "At least 14 characters. Use a password you don’t use anywhere else.",
  );
  await expect(
    page.getByRole("heading", { level: 2, name: "Already have an account?" }),
  ).toBeVisible();

  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page.getByLabel("First name")).toBeFocused();

  await page.getByLabel("First name").fill("Ada");
  await page.getByLabel("Last name").fill("Okafor");
  await page.getByRole("textbox", { name: "Email", exact: true }).fill("student.one@example.edu");
  await page.getByLabel("Username").fill("student.one");
  await page.locator("#registration-password").fill("private-registration-password");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page.getByLabel(registrationAcknowledgment)).toBeFocused();

  await page.getByLabel(registrationAcknowledgment).check();
  await page.getByRole("button", { name: "Create account" }).click();

  const accepted = page.getByRole("heading", { level: 1, name: "Check your email" });
  await expect(accepted).toBeVisible();
  await expect(accepted).toBeFocused();
  await expect(page.getByText("Request received")).toBeVisible();
  await expect(page.locator("body")).not.toContainText(
    "private-registration-password",
  );
});

test("registration explains Invitation admission without accepting account input", async ({
  page,
}) => {
  await mockDiscovery(page, {
    ...defaultDiscovery,
    capabilities: {
      ...defaultDiscovery.capabilities,
      public_registration: false,
    },
  });
  await page.goto("/register");

  await expect(
    page.getByRole("heading", { level: 1, name: "You need an invitation" }),
  ).toBeVisible();
  await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
  await expect(page.getByRole("main")).toContainText(
    "Northbridge Institute adds people to Proctor by invitation.",
  );
  // Nothing on the page may suggest that public registration is open.
  await expect(page.getByRole("main")).not.toContainText("Create your Proctor account");
  await expect(page.getByRole("button", { name: "Create account" })).toHaveCount(0);
  await expect(page.getByRole("textbox", { name: "Email", exact: true })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Sign in" })).toHaveAttribute(
    "href",
    "/login",
  );
});

test("login presents the admitted methods and sanitizes provider failure state", async ({
  page,
}) => {
  await mockDiscovery(page);
  await page.goto("/login#external_login=failed");

  await expect(page).toHaveURL(`${canonicalOrigin}/login`);
  await expect(page).toHaveTitle("Sign in · Proctor");
  await expect(
    page.getByRole("heading", { level: 1, name: "Sign in to Proctor" }),
  ).toBeVisible();
  await expect(page.getByText("Use your Northbridge Institute account.")).toBeVisible();
  await expect(
    page.getByRole("banner").getByText("Northbridge Institute", { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("complementary", { name: "About this page" })).toContainText(
    "Need help? Contact Northbridge Institute.",
  );
  await expect(page.getByLabel("Email or username")).toBeVisible();
  await expect(page.locator("#password")).toHaveAttribute(
    "autocomplete",
    "current-password",
  );
  await expect(
    page.getByText(
      "Signing in with your institution wasn’t completed. Choose how to sign in and try again.",
    ),
  ).toBeVisible();
  await expect(
    page.locator('[data-proctor-notice-tone="warning"]'),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Continue with University SSO" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { level: 2, name: "New to Proctor?" }),
  ).toBeVisible();
  await expect(
    page.getByRole("complementary", { name: "About this page" }),
  ).toContainText(
    "Students and staff join through an invitation from Northbridge Institute. Create an account if your institution allows it.",
  );
  await expect(page.getByRole("link", { name: "Create an account" })).toHaveAttribute(
    "href",
    "/register",
  );

  // No empty feedback lane separates the primary action from the other method.
  const gap = await page.evaluate(() => {
    const button = document.querySelector('button[type="submit"]')!;
    const separator = button.closest("form")!.nextElementSibling!;
    return (
      separator.getBoundingClientRect().top -
      button.getBoundingClientRect().bottom
    );
  });
  expect(gap).toBeLessThanOrEqual(24.5);
});

test("login offers account creation only while public registration is open", async ({
  page,
}) => {
  await mockDiscovery(page, {
    ...defaultDiscovery,
    capabilities: {
      ...defaultDiscovery.capabilities,
      public_registration: false,
    },
  });
  await page.goto("/login");

  await expect(
    page.getByRole("complementary", { name: "About this page" }),
  ).toContainText(
    "Students and staff join through an invitation from Northbridge Institute.",
  );
  await expect(page.getByRole("link", { name: "Create an account" })).toHaveCount(0);
});

test("login retry reloads discovery after an empty set of sign-in methods", async ({ page }) => {
  let requests = 0;
  await page.route("**/api/v1/discovery", async (route) => {
    requests++;
    await route.fulfill({ json: requests === 1 ? {
      ...defaultDiscovery,
      capabilities: { ...defaultDiscovery.capabilities, local_login: false },
      providers: [],
    } : defaultDiscovery });
  });
  await page.goto("/login");
  await expect(page.getByRole("heading", { name: "Sign-in isn’t available" })).toBeVisible();
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByLabel("Email or username")).toBeVisible();
  expect(requests).toBe(2);
});

test("local validation focuses the first invalid field", { tag: "@cross-browser" }, async ({ page }) => {
  await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
  await page.goto("/login");
  await page.getByRole("button", { name: "Sign in" }).click();

  await expect(page.getByLabel("Email or username")).toBeFocused();
  await expect(page.getByText("Enter your email or username.")).toBeVisible();
  await expect(page.getByText("Enter your password.")).toBeVisible();
});

for (const flow of [
  {
    name: "login",
    url: "/login",
    endpoint: "**/api/v1/auth/login",
    fields: [["#login-id", "student@example.edu"], ["#password", "private-password"]],
    button: "Sign in",
  },
  {
    name: "password reset",
    url: "/account/reset-password#token=private-reset-token",
    endpoint: "**/api/v1/auth/password-reset/complete",
    fields: [["#new-password", "new-private-password"], ["#confirm-new-password", "new-private-password"]],
    button: "Save password",
  },
] as const) {
  test(`${flow.name} keeps submitted credentials unchanged until the response arrives`, { tag: "@cross-browser" }, async ({ page }) => {
    await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
    let release!: () => void;
    const held = new Promise<void>((resolve) => { release = resolve; });
    await page.route(flow.endpoint, async (route) => {
      await held;
      await route.fulfill({ status: 500 });
    });
    await page.goto(flow.url);
    for (const [selector, value] of flow.fields) {
      await page.locator(selector).fill(value);
    }
    await page.getByRole("button", { name: flow.button }).click();
    try {
      for (const [selector, value] of flow.fields) {
        const field = page.locator(selector);
        await expect(field).not.toBeEditable();
        await field.focus();
        await page.keyboard.type("B");
        await expect(field).toHaveValue(value);
      }
    } finally {
      release();
    }
    for (const [selector] of flow.fields) {
      await expect(page.locator(selector)).toBeEditable();
    }
  });
}

test("login failure stays beside the action without moving the credentials", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
  await page.route("**/api/v1/auth/login", async (route) => {
    await route.fulfill({
      status: 500,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/internal",
        title: "Internal failure",
        status: 500,
        code: "authentication.internal",
      }),
    });
  });
  await page.goto("/login");
  await page.getByLabel("Email or username").fill("student@example.edu");
  await page.locator("#password").fill("private-password");

  const before = await submissionGeometry(page, "#login-id");
  await page.getByRole("button", { name: "Sign in" }).click();

  await expectPersistentSubmissionFailure(
    page,
    "Something went wrong and you weren’t signed in. Try again.",
    before,
    "#login-id",
  );
});

test("rejected credentials stay beside the action and keep both values", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
  await page.route("**/api/v1/auth/login", async (route) => {
    await route.fulfill({
      status: 401,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/invalid-credentials",
        title: "Credentials were not accepted",
        status: 401,
        code: "authentication.credentials_invalid",
      }),
    });
  });
  await page.goto("/login");
  await page.getByLabel("Email or username").fill("student@example.edu");
  await page.locator("#password").fill("private-password");

  const before = await submissionGeometry(page, "#login-id");
  await page.getByRole("button", { name: "Sign in" }).click();

  await expectPersistentSubmissionFailure(
    page,
    "That email or password isn’t right. Check both and try again.",
    before,
    "#login-id",
  );
  const password = page.locator("#password");
  await expect(password).not.toHaveAttribute("aria-invalid", "true");
  await expect(page.locator("#login-id")).not.toHaveAttribute("aria-invalid", "true");
  // The rail offers the reset route only once credentials were rejected.
  const rail = page.getByRole("complementary", { name: "About this page" });
  await expect(rail.getByRole("heading", { name: "Can’t remember your password?" })).toBeVisible();
  await expect(rail.getByRole("link", { name: "Reset it by email" })).toHaveAttribute(
    "href",
    "/account/forgot-password",
  );
  await expect(password).toHaveValue("private-password");
  await expect(page.getByLabel("Email or username")).toHaveValue(
    "student@example.edu",
  );
});

test("setup failure stays below the action without moving the atomic form", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await page.route("**/api/v1/bootstrap", async (route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({ initialized: false }),
      });
      return;
    }
    await route.fulfill({
      status: 503,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/installation-unavailable",
        title: "Installation unavailable",
        status: 503,
        code: "installation.unavailable",
      }),
    });
  });
  await page.goto("/setup");
  await page.getByLabel("Institution name").fill("Northbridge University");
  await page.getByLabel("Short name").fill("northbridge-university");
  await page.getByLabel("Your email").fill("initial-admin@example.edu");
  await page.getByLabel("Username").fill("initial-admin");
  await page.locator("#administrator-password").fill("private-password");
  await page.getByRole("textbox", { name: "Setup key" }).fill("operator-secret");

  const before = await submissionGeometry(page, "#institution-display-name");
  await page.getByRole("button", { name: "Create institution" }).click();

  await expectPersistentSubmissionFailure(
    page,
    "Proctor couldn’t create the institution, and nothing was changed. Check the details and try again.",
    before,
    "#institution-display-name",
  );
});

test("a rejected setup key sits under the setup key field", { tag: "@cross-browser" }, async ({ page }) => {
  await page.route("**/api/v1/bootstrap", async (route) => {
    if (route.request().method() === "GET") {
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({ initialized: false }),
      });
      return;
    }
    await route.fulfill({
      status: 403,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/bootstrap-denied",
        title: "Bootstrap denied",
        status: 403,
        code: "installation.bootstrap_denied",
      }),
    });
  });
  await page.goto("/setup");
  await page.getByLabel("Institution name").fill("Northbridge University");
  await page.getByLabel("Short name").fill("northbridge-university");
  await page.getByLabel("Your email").fill("initial-admin@example.edu");
  await page.getByLabel("Username").fill("initial-admin");
  await page.locator("#administrator-password").fill("private-password");
  await page.getByRole("textbox", { name: "Setup key" }).fill("wrong-secret");
  await page.getByRole("button", { name: "Create institution" }).click();

  const secret = page.locator("#bootstrap-secret");
  await expect(secret).toBeFocused();
  await expect(secret).toHaveAttribute("aria-invalid", "true");
  await expect(page.locator("#bootstrap-secret-error")).toHaveText(
    "That setup key isn’t right. Check it with whoever runs the server.",
  );
  await expect(page.locator("[data-proctor-form-feedback]")).toBeEmpty();
});

test("registration failure stays below the action without moving account input", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await mockDiscovery(page);
  await page.route("**/api/v1/auth/register", async (route) => {
    await route.fulfill({
      status: 500,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/internal",
        title: "Internal failure",
        status: 500,
        code: "authentication.internal",
      }),
    });
  });
  await page.goto("/register");
  await page.getByLabel("First name").fill("Ada");
  await page.getByLabel("Last name").fill("Okafor");
  await page.getByRole("textbox", { name: "Email", exact: true }).fill("student.one@example.edu");
  await page.getByLabel("Username").fill("student.one");
  await page.locator("#registration-password").fill("private-password");
  await page.getByLabel(registrationAcknowledgment).check();

  const before = await submissionGeometry(page, "#registration-first-name");
  await page.getByRole("button", { name: "Create account" }).click();

  await expectPersistentSubmissionFailure(
    page,
    "Something went wrong and your account wasn’t created. Try again.",
    before,
    "#registration-first-name",
  );
});

test("local login enters MFA without placing credentials in the URL", async ({ page }) => {
  await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
  await page.route("**/api/v1/auth/login", async (route) => {
    await route.fulfill({
      status: 401,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/mfa-required",
        title: "MFA required",
        status: 401,
        code: "authentication.mfa.required",
      }),
    });
  });
  await page.goto("/login");
  await page.getByLabel("Email or username").fill("student@example.edu");
  await page.locator("#password").fill("private-password");
  await page.getByRole("button", { name: "Sign in" }).click();

  await expect(page.getByLabel("Authenticator code")).toBeFocused();
  await expect(
    page.getByRole("heading", { level: 1, name: "Enter your code" }),
  ).toBeVisible();
  await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
  await expect(page.getByText("Sign in", { exact: true })).toHaveCount(0);
  await expect(page.locator("#login-id")).toHaveCount(0);
  await expect(page.locator("#password")).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Verify" })).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Use a recovery code instead" }),
  ).toBeVisible();
  await expect(page.locator("#mfa-code")).toHaveAttribute("required", "");
  await expect(
    page.locator('label[for="mfa-code"] [data-required-indicator]'),
  ).toHaveCount(0);
  await expect(page).toHaveURL(`${canonicalOrigin}/login`);
  await expect(page.locator("body")).not.toContainText("private-password");

  await page.getByRole("button", { name: "Use a different account" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Sign in to Proctor" }),
  ).toBeVisible();
  await expect(page.locator("#password")).toBeFocused();
  await expect(page.locator("#password")).toHaveValue("");
  await expect(page.getByLabel("Email or username")).toHaveValue(
    "student@example.edu",
  );
});

test("successful local login replaces the form with Session confirmation", async ({
  page,
}) => {
  await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
  await page.route("**/api/v1/auth/login", async (route) => {
    expect(await route.request().postDataJSON()).toEqual({
      login_id: "student@example.edu",
      password: "private-password",
      client_type: "web",
    });
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        session: { id: "session-1", client_type: "web" },
      }),
    });
  });
  await page.route("**/api/v1/users/me", async (route) => {
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        id: "user-1",
        username: "student",
        display_name: "Student",
      }),
    });
  });
  await page.goto("/login");
  await page.getByLabel("Email or username").fill("student@example.edu");
  await page.locator("#password").fill("private-password");
  await page.getByRole("button", { name: "Sign in" }).click();

  await expect(page).toHaveURL(`${canonicalOrigin}/authorization/complete`);
  await expect(
    page.getByRole("heading", { level: 1, name: "You’re signed in" }),
  ).toBeVisible();
  await expect(page.getByText("Sign-in confirmed")).toBeVisible();
  await expect(page.locator("body")).not.toContainText("Student");
});

test("Session confirmation distinguishes 401 from a retryable failure", async ({
  page,
}) => {
  let attempt = 0;
  await page.route("**/api/v1/users/me", async (route) => {
    attempt += 1;
    if (attempt === 1) {
      await route.fulfill({
        status: 500,
        contentType: "application/problem+json",
        body: JSON.stringify({
          type: "/problems/internal",
          title: "Internal failure",
          status: 500,
          code: "authentication.internal",
        }),
      });
      return;
    }
    await route.fulfill({
      status: 401,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/authentication-required",
        title: "Authentication required",
        status: 401,
        code: "authentication.required",
      }),
    });
  });
  await page.goto("/authorization/complete#private-state");

  await expect(page).toHaveURL(`${canonicalOrigin}/authorization/complete`);
  await expect(
    page.getByRole("heading", { name: "We couldn’t check your sign-in" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(
    page.getByRole("heading", { name: "You’re not signed in" }),
  ).toBeVisible();
  await expect(page.getByRole("link", { name: "Sign in" })).toHaveAttribute(
    "href",
    "/login",
  );
  expect(attempt).toBe(2);
});

test("password recovery keeps its accepted response generic", async ({ page }) => {
  let requests = 0;
  await page.route("**/api/v1/auth/password-reset/request", async (route) => {
    requests += 1;
    expect(await route.request().postDataJSON()).toEqual({
      email: "student.one@example.edu",
    });
    await route.fulfill({ status: 202 });
  });
  await page.goto("/account/forgot-password");

  await expect(page).toHaveTitle("Reset your password · Proctor");
  await expect(
    page.getByRole("heading", { level: 1, name: "Reset your password" }),
  ).toBeVisible();
  await expect(page.getByRole("heading")).toHaveCount(1);
  await expect(
    page.getByText(
      "Enter the email on your Proctor account and we’ll send a reset link. It works for 1 hour.",
    ),
  ).toBeVisible();
  await page.getByLabel("Email").fill("student.one@example.edu");
  await page.getByRole("button", { name: "Send reset link" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Check your email" }),
  ).toBeFocused();
  await expect(page.getByRole("status")).toContainText("Check your email");
  await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
  await expect(page.locator('[data-proctor-status-tone]')).toHaveText("Request received");
  await expect(page.locator('[data-proctor-status-tone]')).toHaveCSS("color", "rgb(11, 118, 110)");
  // The typed address is echoed from page memory inside the same generic
  // sentence for every address; it never claims that an account exists.
  await expect(page.locator("main")).toContainText(
    "If an account uses student.one@example.edu, a reset link is on its way. It works once, for 1 hour.",
  );
  await expect(page.getByRole("status")).not.toContainText("student.one@example.edu");
  await expect(page).toHaveURL(`${canonicalOrigin}/account/forgot-password`);
  await expect(page.getByRole("link", { name: "Back to sign in" })).toHaveAttribute(
    "href",
    "/login",
  );

  await page.getByRole("button", { name: "send it again" }).click();
  const email = page.getByLabel("Email");
  await expect(email).toBeFocused();
  await expect(email).toHaveValue("student.one@example.edu");
  expect(requests).toBe(1);
});

test("password reset consumes only the sanitized fragment credential", async ({
  page,
}) => {
  await mockDiscovery(page, {
    ...defaultDiscovery,
    support_address: "help@northbridge.example",
  });
  await page.route("**/api/v1/auth/password-reset/complete", async (route) => {
    expect(await route.request().postDataJSON()).toEqual({
      token: "private-reset-token",
      password: "new-private-password",
    });
    await route.fulfill({ status: 204 });
  });
  await page.goto("/account/reset-password#token=private-reset-token");

  await expect(page).toHaveURL(`${canonicalOrigin}/account/reset-password`);
  await expect(page).toHaveTitle("Choose a new password · Proctor");
  await expect(
    page.getByRole("heading", { level: 1, name: "Choose a new password" }),
  ).toBeVisible();
  await expect(page.getByRole("main").getByRole("heading")).toHaveCount(1);
  await expect(
    page.getByRole("complementary", { name: "About this page" }).getByRole("heading", { name: "This link works once" }),
  ).toBeVisible();
  await expect(page.locator("#new-password")).toHaveAccessibleDescription(
    "At least 14 characters. You can’t reuse a recent password.",
  );
  // A published support address turns the Institution name into a contact.
  await expect(
    page.getByRole("complementary", { name: "About this page" }).getByRole("link", { name: defaultDiscovery.institution.display_name }),
  ).toHaveAttribute("href", "mailto:help@northbridge.example");
  await expect(page.locator("#confirm-new-password")).not.toHaveAttribute(
    "aria-describedby",
    /.+/,
  );
  await expect(page.locator("main")).not.toContainText("single-use link");
  await page.locator("#new-password").fill("new-private-password");
  await page.locator("#confirm-new-password").fill("new-private-password");
  await page.getByRole("button", { name: "Save password" }).click();

  await expect(
    page.getByRole("heading", { name: "Your password was changed" }),
  ).toBeFocused();
  await expect(page.getByRole("link", { name: "Sign in", exact: true })).toHaveAttribute(
    "href",
    "/login",
  );
  await expect(page.getByRole("status")).toContainText(
    "Your password was changed",
  );
  await expect(page.locator("body")).not.toContainText("private-reset-token");
  await expect(page.locator("body")).not.toContainText("new-private-password");
});

test("password reset announces an unusable link returned after submission", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await page.route("**/api/v1/auth/password-reset/complete", async (route) => {
    await route.fulfill({
      status: 400,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/account-token-invalid",
        title: "Reset link unavailable",
        status: 400,
        code: "authentication.account_token.invalid",
      }),
    });
  });
  await page.goto("/account/reset-password#token=private-reset-token");
  await page.locator("#new-password").fill("new-private-password");
  await page.locator("#confirm-new-password").fill("new-private-password");

  await page.getByRole("button", { name: "Save password" }).click();

  const heading = page.getByRole("heading", {
    level: 1,
    name: "This reset link has expired",
  });
  await expect(heading).toBeFocused();
  await expect(page.getByRole("status")).toContainText(
    "This reset link has expired",
  );
  const status = page.locator('[data-proctor-status-tone="danger"]');
  await expect(status).toHaveText("Link expired");
  await expect(status).toHaveCSS("color", "rgb(165, 31, 55)");
  await expect(status.locator('[data-proctor-icon="stateDanger"]')).toBeVisible();
  await expect(page.getByRole("link", { name: "Send a new link" })).toHaveAttribute(
    "href",
    "/account/forgot-password",
  );
  await expect(page.getByRole("link", { name: "Back to sign in" })).toHaveAttribute(
    "href",
    "/login",
  );
  await expect(page.locator("body")).not.toContainText("private-reset-token");
  await expect(page.locator("body")).not.toContainText("new-private-password");
});

test("Invitation acceptance exchanges the claim before account creation", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await mockDiscovery(page);
  await page.route("**/api/v1/auth/browser/invitations", async (route) => {
    expect(await route.request().postDataJSON()).toEqual({
      claim: "private-invitation-claim",
    });
    await route.fulfill({
      status: 201,
      contentType: "application/json",
      body: JSON.stringify({
        handle: "private-browser-handle",
        purpose: "student_class",
        requirement: "account",
        expires_at: new Date(Date.now() + 300_000).toISOString(),
        email: "ada.okafor@example.edu",
        class_display_name: "Biology 101",
      }),
    });
  });
  await page.route("**/api/v1/auth/browser/invitations/accept", async (route) => {
    expect(await route.request().postDataJSON()).toEqual({
      handle: "private-browser-handle",
      first_name: "Ada",
      last_name: "Okafor",
      username: "ada.okafor",
      password: "private-invitation-password",
    });
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        invitation_id: "invitation-1",
        user_id: "user-1",
        replayed: false,
      }),
    });
  });
  await page.goto("/join#token=private-invitation-claim");

  await expect(page).toHaveURL(`${canonicalOrigin}/join`);
  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "Join Northbridge Institute on Proctor",
    }),
  ).toBeVisible();
  await expect(page.getByRole("main")).toContainText(
    "You’ve been invited as a student. Create your account to see your exams.",
  );
  const details = page.getByRole("definition");
  await expect(page.getByRole("term")).toHaveText(["Invited as", "Class", "Expires"]);
  await expect(details.first()).toHaveText("Student");
  await expect(details.nth(1)).toHaveText("Biology 101");
  const expiry = details.nth(2).locator("time");
  const expiresAt = await expiry.getAttribute("datetime");
  expect(Date.parse(expiresAt ?? "")).not.toBeNaN();
  await expect(expiry).not.toHaveText(expiresAt ?? "");
  await expect(expiry).toHaveText(
    await page.evaluate(
      (value) =>
        new Intl.DateTimeFormat(undefined, {
          weekday: "long",
          day: "numeric",
          month: "long",
          year: "numeric",
          hour: "numeric",
          minute: "2-digit",
          timeZoneName: "short",
        }).format(new Date(value)),
      expiresAt ?? "",
    ),
  );
  // The invited address is shown but cannot be edited or submitted.
  const email = page.getByLabel("Email");
  await expect(email).toHaveValue("ada.okafor@example.edu");
  await expect(email).toHaveAttribute("readonly", "");
  await expect(email).not.toHaveAttribute("name", /.*/);
  await expect(email).toHaveAccessibleDescription(
    "From your invitation. You can’t change it here.",
  );
  const firstNameBox = await page
    .locator("#invitation-first-name")
    .boundingBox();
  const lastNameBox = await page.locator("#invitation-last-name").boundingBox();
  expect(firstNameBox).not.toBeNull();
  expect(lastNameBox).not.toBeNull();
  expect(lastNameBox!.y).toBeGreaterThanOrEqual(
    firstNameBox!.y + firstNameBox!.height,
  );
  await page.getByLabel("First name (optional)").fill("Ada");
  await page.getByLabel("Last name (optional)").fill("Okafor");
  await page.getByLabel("Username").fill("ada.okafor");
  await page.locator("#invitation-password").fill("private-invitation-password");
  await page.getByRole("button", { name: "Accept and create account" }).click();

  await expect(
    page.getByRole("heading", { name: "Welcome to Proctor" }),
  ).toBeFocused();
  await expect(page.getByRole("status")).toContainText("Welcome to Proctor");
  await expect(page.getByRole("main")).toContainText(
    "Your account is ready and you’ve joined your class.",
  );
  await expect(page.getByRole("link", { name: "Sign in" })).toHaveAttribute(
    "href",
    "/login",
  );
  await expect(
    page.getByRole("button", { name: "Accept and create account" }),
  ).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("private-invitation-claim");
  await expect(page.locator("body")).not.toContainText("private-browser-handle");
  await expect(page.locator("body")).not.toContainText(
    "private-invitation-password",
  );
});

test("Invitation retry preserves the live claim after a temporary exchange failure", async ({
  page,
}) => {
  let exchanges = 0;
  let documents = 0;
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      documents += 1;
    }
  });
  await mockDiscovery(page);
  await page.route("**/api/v1/auth/browser/invitations", async (route) => {
    exchanges += 1;
    expect(await route.request().postDataJSON()).toEqual({
      claim: "private-invitation-claim",
    });
    if (exchanges === 1) {
      await route.fulfill({ status: 503, body: "temporarily unavailable" });
      return;
    }
    await route.fulfill({
      status: 201,
      contentType: "application/json",
      body: JSON.stringify({
        handle: "private-browser-handle",
        purpose: "student_class",
        requirement: "account",
        expires_at: new Date(Date.now() + 300_000).toISOString(),
        email: "ada.okafor@example.edu",
        class_display_name: "Biology 101",
      }),
    });
  });
  await page.route("**/api/v1/auth/browser/invitations/accept", async (route) => {
    expect(await route.request().postDataJSON()).toEqual({
      handle: "private-browser-handle",
      username: "ada.okafor",
      password: "private-invitation-password",
    });
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        invitation_id: "invitation-1",
        user_id: "user-1",
        replayed: false,
      }),
    });
  });
  await page.goto("/join#token=private-invitation-claim");

  const unavailableHeading = page.getByRole("heading", {
    name: "We couldn’t check this invitation",
  });
  await expect(unavailableHeading).toBeVisible();
  await expect(unavailableHeading).not.toBeFocused();
  await expect(page).toHaveURL(`${canonicalOrigin}/join`);
  expect(exchanges).toBe(1);

  await page.getByRole("button", { name: "Try again" }).click();

  await expect(
    page.getByRole("heading", { name: "Join Northbridge Institute on Proctor" }),
  ).toBeFocused();
  await expect(page).toHaveURL(`${canonicalOrigin}/join`);
  expect(exchanges).toBe(2);
  expect(documents).toBe(1);
  await page.getByLabel("Username").fill("ada.okafor");
  await page.locator("#invitation-password").fill("private-invitation-password");
  await page.getByRole("button", { name: "Accept and create account" }).click();

  await expect(
    page.getByRole("heading", { name: "Welcome to Proctor" }),
  ).toBeFocused();
  await expect(page).toHaveURL(`${canonicalOrigin}/join`);
  await expect(page.locator("body")).not.toContainText("private-invitation-claim");
  await expect(page.locator("body")).not.toContainText("private-browser-handle");
  expect(documents).toBe(1);
});

test("Session Invitation preserves its handle while warning about new-tab sign in", async ({
  page,
}) => {
  await mockDiscovery(page);
  await page.route("**/api/v1/auth/browser/invitations", async (route) => {
    await route.fulfill({
      status: 201,
      contentType: "application/json",
      body: JSON.stringify({
        handle: "private-browser-handle",
        purpose: "student_class",
        requirement: "session",
        expires_at: new Date(Date.now() + 300_000).toISOString(),
        email: "ada.okafor@example.edu",
      }),
    });
  });
  await page.route(
    "**/api/v1/auth/browser/invitations/accept-session",
    async (route) => {
      expect(await route.request().postDataJSON()).toEqual({
        handle: "private-browser-handle",
      });
      await route.fulfill({
        status: 401,
        contentType: "application/problem+json",
        body: JSON.stringify({
          type: "/problems/authentication-required",
          title: "Authentication required",
          status: 401,
          code: "authentication.required",
        }),
      });
    },
  );
  await page.goto("/join#token=private-invitation-claim");

  await expect(
    page.getByRole("heading", { level: 1, name: "Join Northbridge Institute on Proctor" }),
  ).toBeVisible();
  await expect(page.getByRole("main")).toContainText(
    "You’ve been invited as a student. Accept with the account you’re signed in with to see your exams.",
  );
  await expect(page.getByRole("term")).toHaveText(["Invited as", "Sent to", "Expires"]);
  await expect(page.getByRole("definition").nth(1)).toHaveText("ada.okafor@example.edu");
  await expect(page.getByRole("textbox")).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Sign in" })).toHaveCount(0);
  await page.getByRole("button", { name: "Accept invitation" }).click();

  const signInLink = page.getByRole("link", { name: "Sign in", exact: true });
  await expect(signInLink).toBeVisible();
  await expect(signInLink).toHaveAttribute("target", "_blank");
  await expect(signInLink).toHaveAttribute("rel", "noopener noreferrer");
  await expect(signInLink).toHaveAccessibleDescription(
    "You need to be signed in first. Sign in opens in a new tab; when you’re done, come back here and choose Accept invitation.",
  );
});

test("Scoped Invitation explains a verified-address refusal", async ({ page }) => {
  await mockDiscovery(page);
  await page.route("**/api/v1/auth/browser/invitations", (route) => route.fulfill({
    status: 201,
    json: {
      handle: "private-browser-handle",
      purpose: "academic_unit_role",
      requirement: "session",
      expires_at: new Date(Date.now() + 300_000).toISOString(),
      email: "ada.okafor@example.edu",
    },
  }));
  await page.route("**/api/v1/auth/browser/invitations/accept-session", (route) => route.fulfill({
    status: 403,
    contentType: "application/problem+json",
    json: {
      type: "/problems/invitation-address-mismatch",
      title: "Forbidden",
      status: 403,
      code: "invitation.address_mismatch",
    },
  }));

  for (const viewport of [{ width: 1440, height: 1024 }, { width: 390, height: 844 }]) {
    await page.setViewportSize(viewport);
    await page.emulateMedia({ colorScheme: viewport.width === 390 ? "dark" : "light", reducedMotion: "reduce" });
    await page.goto("about:blank");
    await page.goto("/join#token=private-invitation-claim");
    if (viewport.width === 1440) {
      await page.evaluate(() => { document.documentElement.style.zoom = "2"; });
    }
    const accept = page.getByRole("button", { name: "Accept invitation" });
    await accept.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByText("Sign in with the account that has the verified email address shown on this invitation.")).toBeVisible();
  }
});

test("Desktop authorization approves the exact sanitized request", async ({
  page,
}) => {
  const fixtureRequest = defaultDesktopAuthorization;
  const loopbackRedirect = `http://127.0.0.1:055000/${"A".repeat(43)}?code=${"B".repeat(43)}&state=${fixtureRequest.state}`;
  const browserRedirect = new URL(loopbackRedirect).href;
  await page.route(browserRedirect, (route) => route.fulfill({
    contentType: "text/html",
    body: "<h1>Desktop authorization received</h1>",
  }));
  await mockDiscovery(page, {
    ...defaultDiscovery,
    institution: {
      ...defaultDiscovery.institution,
      display_name:
        desktopAuthorizationDocumentationFixture.synthetic_context.institution,
    },
  });
  const desktop = await mockDesktopAuthorization(page, {
    request: fixtureRequest,
  });
  await mockCurrentUser(page, fixtureRequest.account);
  await page.route(
    "**/api/v1/auth/desktop/authorizations/approve",
    async (route) => {
      expect(await route.request().postDataJSON()).toEqual({
        state: fixtureRequest.state,
      });
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({
          redirect_url: loopbackRedirect,
          expires_at: new Date(Date.now() + 60_000).toISOString(),
        }),
      });
    },
  );
  await page.goto(desktopAuthorizationDocumentationFixture.route);

  await expect(page).toHaveURL(
    `${canonicalOrigin}/authorize/desktop?state=${fixtureRequest.state}`,
  );
  await expect(
    page.getByRole("heading", {
      name: desktopAuthorizationDocumentationFixture.wait_for.name,
    }),
  ).toBeVisible();
  expect(desktop.bindingCount()).toBe(1);
  await expect(page.getByRole("main")).toContainText(
    `Proctor Desktop on this computer is asking to use your ${desktopAuthorizationDocumentationFixture.synthetic_context.institution} account.`,
  );
  const requestDetails = page.getByRole("main").locator("[data-proctor-fact-list]");
  await expect(requestDetails.getByRole("term")).toHaveText(["Account", "Device", "Requested"]);
  await expect(requestDetails.getByRole("definition")).toHaveText([
    `${desktopAuthorizationDocumentationFixture.synthetic_context.display_name} · ${defaultDesktopAuthorization.account.email}`,
    desktopAuthorizationDocumentationFixture.synthetic_context.device_name,
    await page.evaluate(
      (value) =>
        new Intl.DateTimeFormat(undefined, {
          weekday: "long", day: "numeric", month: "long", year: "numeric",
          hour: "numeric", minute: "2-digit", timeZoneName: "short",
        }).format(new Date(value)),
      defaultDesktopAuthorization.requestedAt,
    ),
  ]);
  await expect(requestDetails.locator("time")).toHaveAttribute("datetime", defaultDesktopAuthorization.requestedAt);
  await expect(
    page.getByText(defaultDesktopAuthorization.account.email, { exact: true }),
  ).toHaveAttribute(
    "translate",
    "no",
  );
  const rail = page.getByRole("complementary", { name: "About this page" });
  await expect(
    rail.getByRole("heading", { level: 2, name: "Didn’t start this?" }),
  ).toBeVisible();
  await expect(rail).toContainText(
    "Close this page. Nothing happens unless you choose Allow.",
  );
  await expect(page.getByRole("banner")).toContainText(
    `Signed in as ${desktopAuthorizationDocumentationFixture.synthetic_context.display_name}`,
  );
  const documentationCapture =
    process.env.PROCTOR_DOCS_DESKTOP_AUTHORIZATION_SCREENSHOT;
  if (documentationCapture) {
    await page.setViewportSize(
      desktopAuthorizationDocumentationFixture.viewport,
    );
    await page.emulateMedia({
      colorScheme: desktopAuthorizationDocumentationFixture.color_scheme as
        | "dark"
        | "light"
        | "no-preference",
      reducedMotion: desktopAuthorizationDocumentationFixture.reduced_motion as
        | "no-preference"
        | "reduce",
    });
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({
      path: documentationCapture,
      animations: "disabled",
      fullPage: false,
    });
  }
  await page.getByRole("button", { name: "Allow", exact: true }).click();

  await expect(page).toHaveURL(browserRedirect);
  await expect(
    page.getByRole("heading", { name: "Desktop authorization received" }),
  ).toBeVisible();
  await expect(page.locator("body")).not.toContainText("private-browser-proof");
});

test("Desktop approval confirms success before handing off", async ({
  page,
}) => {
  const redirect = `http://127.0.0.1:55000/${"A".repeat(43)}?code=${"B".repeat(43)}&state=desktop-state`;
  let handoffs = 0;
  // A 204 response leaves the current document in place, so the approved
  // state stays observable as it would if Proctor Desktop did not open.
  await page.route(redirect, async (route) => {
    handoffs += 1;
    await route.fulfill({ status: 204 });
  });
  await mockDiscovery(page);
  await mockDesktopAuthorization(page);
  await page.route(
    "**/api/v1/auth/desktop/authorizations/approve",
    async (route) => {
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({
          redirect_url: redirect,
          expires_at: new Date(Date.now() + 60_000).toISOString(),
        }),
      });
    },
  );
  await page.goto(
    "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
  );

  await page.getByRole("button", { name: "Allow", exact: true }).click();

  const heading = page.getByRole("heading", {
    level: 1,
    name: "You’re signed in to Proctor Desktop",
  });
  await expect(heading).toBeFocused();
  await expect(page.getByRole("status")).toContainText(
    "You’re signed in to Proctor Desktop",
  );
  await expect(page.getByRole("main")).toContainText(
    "You can close this tab and go back to the app.",
  );
  await expect(page.getByRole("main")).toContainText(
    "Returning to Proctor Desktop…",
  );
  await expect(page.getByRole("banner")).toContainText(
    `Signed in as ${defaultDesktopAuthorization.account.display_name}`,
  );
  await expect(page.getByRole("button", { name: "Allow", exact: true })).toHaveCount(0);
  expect(handoffs).toBe(1);
});

test("Desktop cancellation announces and focuses the replacement task", async ({
  page,
}) => {
  await mockDiscovery(page);
  await mockDesktopAuthorization(page);
  await page.route(
    "**/api/v1/auth/desktop/authorizations/cancel",
    async (route) => {
      expect(await route.request().postDataJSON()).toEqual({ state: "desktop-state" });
      await route.fulfill({ status: 204 });
    },
  );
  await page.goto(
    "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
  );

  await page.getByRole("button", { name: "Cancel sign-in" }).click();

  const heading = page.getByRole("heading", {
    level: 1,
    name: "Sign-in canceled",
  });
  await expect(heading).toBeFocused();
  await expect(page.getByRole("status")).toContainText(
    "Sign-in canceled",
  );
  await expect(
    page.getByRole("button", { name: "Allow", exact: true }),
  ).toHaveCount(0);
});

test("Desktop local authentication remains in the same tab and creates no browser Session", async ({
  page,
}) => {
  await mockDiscovery(page);
  const desktop = await mockDesktopAuthorization(page, {
    currentSession: false,
  });
  await page.route(
    "**/api/v1/auth/desktop/authorizations/authenticate/password",
    async (route) => {
      expect(await route.request().postDataJSON()).toEqual({
        login_id: "student.one",
        password: "private-password",
      });
      desktop.authenticate();
      await route.fulfill({
        contentType: "application/json",
        body: JSON.stringify({
          state: "authenticated",
          account: {
            id: "user-1",
            username: "student.one",
            display_name: "Student One",
            email: "student.one@example.edu",
          },
          device_name: "Exam laptop",
          requested_at: new Date(Date.now() - 60_000).toISOString(),
          expires_at: new Date(Date.now() + 300_000).toISOString(),
          local_login_enabled: false,
          external_providers: [],
        }),
      });
    },
  );
  await page.route("**/api/v1/auth/login", async (route) => {
    await route.fulfill({
      status: 500,
    });
  });
  await page.goto(
    "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
  );

  await expect(
    page.getByRole("heading", { name: "Sign in to Proctor Desktop", exact: true }),
  ).toBeVisible();
  await page.getByLabel("Email or username").fill("student.one");
  await page.locator("#desktop-password").fill("private-password");
  await page.getByRole("button", { name: "Sign in" }).click();

  await expect(
    page.getByRole("heading", { name: "Sign in to Proctor Desktop?", exact: true }),
  ).toBeVisible();
  expect(page.url()).toBe(`${canonicalOrigin}/authorize/desktop?state=desktop-state`);
});

test("Desktop provider authentication leaves and returns in the same tab", async ({
  page,
}) => {
  await mockDiscovery(page);
  const desktop = await mockDesktopAuthorization(page, {
    currentSession: false,
  });
  await page.route(
    "**/api/v1/auth/desktop/authorizations/authenticate/providers/university-oidc/login?state=desktop-state",
    async (route) => {
      expect(route.request().method()).toBe("GET");
      desktop.authenticate();
      await route.fulfill({
        contentType: "text/html",
        body: `<script>location.replace("/authorize/desktop?state=desktop-state")</script>`,
      });
    },
  );
  await page.goto(
    "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
  );

  await page
    .getByRole("button", { name: "Continue with University SSO" })
    .click();

  await expect(page).toHaveURL(
    `${canonicalOrigin}/authorize/desktop?state=desktop-state`,
  );
  await expect(
    page.getByRole("heading", { name: "Sign in to Proctor Desktop?", exact: true }),
  ).toBeVisible();
});

test("Desktop confirmation can return to account selection", async ({ page }) => {
  await mockDiscovery(page);
  const desktop = await mockDesktopAuthorization(page);
  await page.route(
    "**/api/v1/auth/desktop/authorizations/account/reset",
    async (route) => {
      desktop.reset();
      await route.fulfill({ status: 204 });
    },
  );
  await page.goto(
    "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
  );

  await page.getByRole("button", { name: "Use a different account" }).click();

  await expect(
    page.getByRole("heading", { name: "Sign in to Proctor Desktop", exact: true }),
  ).toBeVisible();
  await expect(page.getByLabel("Email or username")).toBeVisible();
});

test("Desktop reset recovery removes the old account and does not reuse the Web Session", async ({ page }) => {
  await mockDiscovery(page);
  const desktop = await mockDesktopAuthorization(page);
  let contexts = 0;
  await page.route("**/api/v1/auth/desktop/authorizations/context", async (route) => {
    contexts += 1;
    if (contexts === 2) {
      await route.fulfill({ status: 503, body: "unavailable" });
    } else await route.fallback();
  });
  await page.route("**/api/v1/auth/desktop/authorizations/account/reset", async (route) => {
    desktop.reset();
    await route.fulfill({ status: 204 });
  });
  await page.goto("/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof");
  await page.getByRole("button", { name: "Use a different account" }).click();
  await expect(page.getByRole("heading", { name: "We couldn’t check this request" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Allow", exact: true })).toHaveCount(0);
  await expect(page.getByText(defaultDesktopAuthorization.account.username, { exact: true })).toHaveCount(0);
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByRole("heading", { name: "Sign in to Proctor Desktop", exact: true })).toBeFocused();
  expect(desktop.sessionProofCount()).toBe(1);
  expect(desktop.bindingCount()).toBe(1);
});

test("Desktop local authentication disables competing actions until completion", async ({ page }) => {
  await mockDiscovery(page);
  const desktop = await mockDesktopAuthorization(page, { currentSession: false });
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  let submissions = 0;
  await page.route("**/api/v1/auth/desktop/authorizations/authenticate/password", async (route) => {
    submissions += 1;
    await held;
    desktop.authenticate();
    await route.fulfill({ contentType: "application/json", body: JSON.stringify({
      state: "authenticated", account: defaultDesktopAuthorization.account, device_name: "Exam laptop",
      requested_at: new Date(Date.now() - 60_000).toISOString(), expires_at: new Date(Date.now() + 300_000).toISOString(), local_login_enabled: false, external_providers: [],
    }) });
  });
  await page.goto("/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof");
  await page.getByLabel("Email or username").fill("student");
  await page.locator("#desktop-password").fill("private-password");
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("button", { name: "Cancel sign-in", exact: true })).toBeDisabled();
  await expect(page.getByRole("button", { name: /Continue with/ })).toBeDisabled();
  release();
  await expect(page.getByRole("heading", { name: "Sign in to Proctor Desktop?", exact: true })).toBeVisible();
  expect(submissions).toBe(1);
});

test("Desktop authentication reports an active Exam Session lock safely", async ({
  page,
}) => {
  await mockDiscovery(page);
  await mockDesktopAuthorization(page, { currentSession: false });
  await page.route(
    "**/api/v1/auth/desktop/authorizations/authenticate/password",
    async (route) => {
      await route.fulfill({
        status: 409,
        contentType: "application/problem+json",
        body: JSON.stringify({
          type: "/problems/desktop-authorization-account-session-locked",
          title: "Account unavailable",
          status: 409,
          code: "authentication.desktop_authorization.account_session_locked",
        }),
      });
    },
  );
  await page.goto(
    "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
  );
  await page.getByLabel("Email or username").fill("student.one");
  await page.locator("#desktop-password").fill("private-password");
  await page.getByRole("button", { name: "Sign in" }).click();

  await expect(
    page.getByRole("heading", {
      name: "You’re already in an exam",
    }),
  ).toBeFocused();
  await expect(page.locator("body")).not.toContainText("private-password");
});

test("Desktop rejection announces and focuses the unusable request", async ({
  page,
}) => {
  await mockDiscovery(page);
  await mockDesktopAuthorization(page);
  await page.route(
    "**/api/v1/auth/desktop/authorizations/cancel",
    async (route) => {
      await route.fulfill({
        status: 409,
        contentType: "application/problem+json",
        body: JSON.stringify({
          type: "/problems/desktop-authorization-invalid",
          title: "Desktop request unavailable",
          status: 409,
          code: "authentication.desktop_authorization.invalid",
        }),
      });
    },
  );
  await page.goto(
    "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
  );

  await page.getByRole("button", { name: "Cancel sign-in" }).click();

  const heading = page.getByRole("heading", {
    level: 1,
    name: "This sign-in link doesn’t work",
  });
  await expect(heading).toBeFocused();
  await expect(page.getByRole("status")).toContainText(
    "This sign-in link doesn’t work",
  );
  await expect(
    page.getByRole("link", { name: "Return to sign in" }),
  ).toBeVisible();
});

test("provider connection requires an explicit provider selection action", async ({
  page,
}) => {
  await mockCurrentUser(page);
  await mockProviders(page);
  await page.route(
    "**/api/v1/authentication-methods/providers/university-oidc/connect",
    async (route) => {
      expect(await route.request().postDataJSON()).toEqual({
        return_to: "/authorization/complete",
      });
      await route.fulfill({
        status: 201,
        contentType: "application/json",
        body: JSON.stringify({
          redirect_url: `${canonicalOrigin}/authorization/complete`,
          expires_at: new Date(Date.now() + 300_000).toISOString(),
        }),
      });
    },
  );
  await page.goto("/account/connect-provider");

  await expect(page).toHaveTitle("Sign-in methods · Proctor");
  await expect(
    page.getByRole("heading", { level: 1, name: "Connect University SSO" }),
  ).toBeVisible();
  // One provider leaves nothing to choose: no radio group, one named action.
  await expect(page.getByRole("radio")).toHaveCount(0);
  await expect(page.getByRole("main").getByRole("button")).toHaveText([
    "Continue to University SSO",
  ]);
  await expect(page.getByRole("link", { name: "Cancel" })).toHaveAttribute(
    "href",
    "/account/security",
  );
  await expect(page.getByRole("banner")).toContainText(
    `Signed in as ${defaultDesktopAuthorization.account.display_name}`,
  );
  await page.getByRole("button", { name: "Continue to University SSO" }).click();

  await expect(page).toHaveURL(`${canonicalOrigin}/authorization/complete`);
  await expect(
    page.getByRole("heading", { name: "You’re signed in" }),
  ).toBeVisible();
});

for (const pageCase of [
  {
    route: "/account/reset-password",
    heading: "This reset link has expired",
    signIn: "Back to sign in",
  },
  { route: "/join", heading: "This invitation link doesn’t work", signIn: "Sign in" },
  {
    route: "/authorize/desktop",
    heading: "This sign-in link doesn’t work",
    signIn: "Return to sign in",
  },
] as const) {
  test(`${pageCase.route} rejects a missing one-time credential`, async ({
    page,
  }) => {
    await page.goto(pageCase.route);

    await expect(
      page.getByRole("heading", { level: 1, name: pageCase.heading }),
    ).toBeVisible();
    await expect(page.getByRole("link", { name: pageCase.signIn })).toBeVisible();
  });
}

test("several providers keep an explicit chooser with one action and adjacent errors", async ({
  page,
}) => {
  await mockCurrentUser(page);
  await page.route("**/api/v1/auth/providers", async (route) => {
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({
        items: [
          ...defaultDiscovery.providers,
          { id: "campus-cas", display_name: "Campus CAS", type: "cas" },
        ],
      }),
    });
  });
  const attempts: string[] = [];
  await page.route(
    "**/api/v1/authentication-methods/providers/*/connect",
    async (route) => {
      attempts.push(new URL(route.request().url()).pathname);
      await route.fulfill({
        status: 403,
        contentType: "application/problem+json",
        body: JSON.stringify({
          type: "about:blank",
          title: "Private server detail",
          status: 403,
          code: "authentication.strong_required",
        }),
      });
    },
  );
  await page.goto("/account/connect-provider");

  await expect(
    page.getByRole("heading", { level: 1, name: "Add a sign-in method" }),
  ).toBeVisible();
  await expect(page.getByRole("radio")).toHaveCount(2);
  await expect(page.getByText("OpenID Connect")).toHaveAttribute(
    "translate",
    "no",
  );
  await page.getByRole("radio", { name: /Campus CAS/ }).check();
  await page.getByRole("button", { name: "Continue to Campus CAS" }).click();
  await expect(
    page.getByText("This needs a recent sign-in. Confirm it’s you, then try again."),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Confirm it’s you" }),
  ).toHaveAttribute("href", "/account/reauthenticate?task=connect-provider");
  // The reauthentication follow-up is a link beside the error, not a second primary action.
  await expect(page.getByRole("main").getByRole("button")).toHaveCount(1);
  await expect(page.getByText("Private server detail")).toHaveCount(0);
  expect(attempts).toEqual([
    "/api/v1/authentication-methods/providers/campus-cas/connect",
  ]);
});

test("provider connection presents a signed-out state without shifting into a chooser", async ({
  page,
}) => {
  await page.route("**/api/v1/users/me", async (route) => {
    await route.fulfill({
      status: 401,
      contentType: "application/problem+json",
      body: JSON.stringify({
        type: "/problems/authentication-required",
        title: "Authentication required",
        status: 401,
        code: "authentication.required",
      }),
    });
  });
  await page.goto("/account/connect-provider");

  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "Sign in to add a sign-in method",
    }),
  ).toBeVisible();
  await expect(page.getByRole("link", { name: "Sign in" })).toHaveAttribute(
    "href",
    "/login",
  );
  await expect(page.getByRole("radio")).toHaveCount(0);
});

test("provider retry announces and focuses the resulting task", { tag: "@cross-browser" }, async ({
  page,
}) => {
  let providerAttempt = 0;
  await mockCurrentUser(page);
  await page.route("**/api/v1/auth/providers", async (route) => {
    providerAttempt += 1;
    if (providerAttempt === 1) {
      await route.fulfill({
        status: 500,
        contentType: "application/problem+json",
        body: JSON.stringify({
          type: "/problems/internal",
          title: "Internal failure",
          status: 500,
          code: "authentication.internal",
        }),
      });
      return;
    }
    await route.fulfill({
      contentType: "application/json",
      body: JSON.stringify({ items: defaultDiscovery.providers }),
    });
  });
  await page.goto("/account/connect-provider");

  const unavailableHeading = page.getByRole("heading", {
    level: 1,
    name: "We couldn’t load sign-in methods",
  });
  await expect(unavailableHeading).toBeVisible();
  await expect(unavailableHeading).not.toBeFocused();
  await page.getByRole("button", { name: "Try again" }).click();

  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "Connect University SSO",
    }),
  ).toBeFocused();
  await expect(page.getByRole("status").first()).toContainText(
    "Connect University SSO",
  );
  expect(providerAttempt).toBe(2);
});

for (const pageCase of [
  {
    route: "/account/forgot-password",
    heading: "Reset your password",
    notice: false,
  },
  {
    route: "/account/reset-password#token=private-reset-token",
    heading: "Choose a new password",
    notice: false,
  },
  {
    route: "/join#token=private-invitation-claim",
    heading: "Join Northbridge Institute on Proctor",
    evidence: "[data-proctor-fact-list]",
  },
  {
    route:
      "/authorize/desktop?request=desktop-handle&state=desktop-state#proof=private-browser-proof",
    heading: "Sign in to Proctor Desktop?",
    // The request is checked in the task's facts; the reassurance sits in the rail.
    evidence: "main [data-proctor-fact-list], aside [data-proctor-rail-item]",
  },
  {
    route: "/account/connect-provider",
    heading: "Connect University SSO",
    evidence: "aside [data-proctor-rail-item]",
  },
] as const) {
  test(`${pageCase.route} follows dark mode and stays one-dimensional when narrow`, { tag: "@cross-browser" }, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });

    if (pageCase.route.startsWith("/join")) {
      await mockDiscovery(page);
      await page.route("**/api/v1/auth/browser/invitations", async (route) => {
        await route.fulfill({
          status: 201,
          contentType: "application/json",
          body: JSON.stringify({
            handle: "private-browser-handle",
            purpose: "student_class",
            requirement: "account",
            expires_at: new Date(Date.now() + 300_000).toISOString(),
            email: "ada.okafor@example.edu",
            class_display_name: "Biology 101",
          }),
        });
      });
    } else if (pageCase.route.startsWith("/authorize/desktop")) {
      await mockDiscovery(page);
      await mockDesktopAuthorization(page);
    } else if (pageCase.route === "/account/connect-provider") {
      await mockCurrentUser(page);
      await mockProviders(page);
    }

    await page.goto(pageCase.route);
    await expect(
      page.getByRole("heading", { level: 1, name: pageCase.heading }),
    ).toBeVisible();
    await expect(page.locator("aside")).toHaveCount(1);
    await expect(page.locator("main aside")).toHaveCount(0);
    await expect(page.locator("main ol")).toHaveCount(0);
    if ("notice" in pageCase && !pageCase.notice) {
      // Password recovery states its evidence in the lede and field hint.
      await expect(page.locator("[data-proctor-notice]")).toHaveCount(0);
      await expect(page.locator("main input").first()).toBeVisible();
    } else {
      await expect(
        page
          .locator("evidence" in pageCase ? pageCase.evidence : "[data-proctor-notice]")
          .first(),
      ).toBeVisible();
    }
    await expect(page.locator("[data-proctor-evidence-note]")).toHaveCount(0);

    const theme = await page.evaluate(() => ({
      canvas: getComputedStyle(document.documentElement).backgroundColor,
      body: getComputedStyle(document.body).backgroundColor,
      colorScheme: getComputedStyle(document.documentElement).colorScheme,
    }));
    expect(theme.body).toBe(theme.canvas);
    expect(theme.colorScheme).toBe("dark");

    await page.evaluate(() => {
      document.body.style.zoom = "2";
    });
    const overflow = await page.evaluate(
      () =>
        document.documentElement.scrollWidth -
        document.documentElement.clientWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`login follows the ${colorScheme} system theme`, { tag: "@cross-browser" }, async ({ page }) => {
    await page.emulateMedia({ colorScheme });
    await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
    await page.goto("/login#external_login=failed");
    await expect(page.locator('button[type="submit"]')).toBeVisible();

    const colors = await page.evaluate(() => ({
      canvas: getComputedStyle(document.documentElement).backgroundColor,
      body: getComputedStyle(document.body).backgroundColor,
      primary: getComputedStyle(
        document.querySelector<HTMLButtonElement>('button[type="submit"]')!,
      ).backgroundColor,
      primaryText: getComputedStyle(
        document.querySelector<HTMLButtonElement>('button[type="submit"]')!,
      ).color,
      onPrimary: getComputedStyle(document.documentElement)
        .getPropertyValue("--proctor-color-action-on-primary")
        .trim(),
      noticeMarker: getComputedStyle(
        document.querySelector<HTMLElement>("[data-proctor-notice] > [aria-hidden='true']")!,
      ).backgroundColor,
      noticeRule: getComputedStyle(
        document.querySelector<HTMLElement>("[data-proctor-notice]")!,
      ).borderInlineStartWidth,
      noticeBackground: getComputedStyle(
        document.querySelector<HTMLElement>("[data-proctor-notice]")!,
      ).backgroundColor,
      noticeRadius: getComputedStyle(
        document.querySelector<HTMLElement>("[data-proctor-notice]")!,
      ).borderRadius,
      warningToken: getComputedStyle(document.documentElement)
        .getPropertyValue("--proctor-color-state-warning")
        .trim(),
    }));
    expect(colors.body).toBe(colors.canvas);
    expect(colors.primary).not.toBe(colors.canvas);
    expect(colors.primaryText).toBe(
      colorToRGB(colors.onPrimary),
    );
    expect(colors.noticeMarker).toBe(colorToRGB(colors.warningToken));
    expect(colors.noticeRule).toBe("0px");
    expect(colors.noticeBackground).toBe("rgba(0, 0, 0, 0)");
    expect(colors.noticeRadius).toBe("0px");
  });
}

test("shared notices and password disclosure controls keep their contracts", async ({
  page,
}) => {
  await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
  await page.goto("/login");

  const loginPassword = page.locator("#password");
  const loginPasswordToggle = page.locator('button[aria-controls="password"]');
  await expect(loginPasswordToggle).toHaveAccessibleName("Show password");
  await expect(loginPasswordToggle).toHaveAttribute("title", "Show password");
  await expect(loginPasswordToggle).toHaveText("");
  await expect(loginPassword).toHaveAttribute("type", "password");
  await loginPasswordToggle.click();
  await expect(loginPasswordToggle).toHaveAccessibleName("Hide password");
  await expect(loginPasswordToggle).toHaveAttribute("title", "Hide password");
  await expect(loginPassword).toHaveAttribute("type", "text");

  await mockSetupStatus(page);
  await page.goto("/setup");

  // Setup carries no standing caution; amber is reserved for real state.
  await expect(page.locator("[data-proctor-notice]")).toHaveCount(0);
  await expect(page.locator("#bootstrap-secret")).toHaveAccessibleDescription(
    "The secret whoever runs the server set in PROCTOR_AUTHENTICATION_BOOTSTRAP_SECRET.",
  );

  const secretToggle = page.locator('button[aria-controls="bootstrap-secret"]');
  await expect(secretToggle).toHaveAccessibleName("Show setup key");
  await expect(secretToggle).toHaveAttribute("title", "Show setup key");
  await expect(secretToggle).toHaveText("");
  await expect(
    secretToggle.locator('[data-proctor-icon="showPassword"]'),
  ).toBeVisible();
  await secretToggle.click();
  await expect(secretToggle).toHaveAccessibleName("Hide setup key");
  await expect(
    secretToggle.locator('[data-proctor-icon="hidePassword"]'),
  ).toBeVisible();

  await mockDiscovery(page);
  await page.goto("/register");
  // The lede already says email confirmation follows; no separate notice.
  await expect(page.locator("[data-proctor-notice]")).toHaveCount(0);
  const passwordToggle = page.locator(
    'button[aria-controls="registration-password"]',
  );
  await expect(passwordToggle).toHaveAccessibleName("Show password");
  await expect(passwordToggle).toHaveAttribute("title", "Show password");
  await expect(passwordToggle).toHaveText("");
  await expect(
    passwordToggle.locator('[data-proctor-icon="showPassword"]'),
  ).toBeVisible();
  await passwordToggle.click();
  await expect(passwordToggle).toHaveAccessibleName("Hide password");
  await expect(
    passwordToggle.locator('[data-proctor-icon="hidePassword"]'),
  ).toBeVisible();
});

test("required controls rely on the native constraint and compound controls stay optically aligned", { tag: "@cross-browser" }, async ({
  page,
}) => {
  await mockDiscovery(page, { ...defaultDiscovery, providers: [] });
  await page.goto("/login");
  for (const id of ["login-id", "password"]) {
    await expect(page.locator(`#${id}`)).toHaveAttribute("required", "");
    await expect(
      page.locator(`label[for="${id}"] [data-required-indicator]`),
    ).toHaveCount(0);
  }

  await mockSetupStatus(page);
  await page.goto("/setup");

  for (const id of [
    "bootstrap-secret",
    "institution-name",
    "institution-display-name",
    "administrator-email",
    "administrator-username",
    "administrator-password",
  ]) {
    await expect(page.locator(`#${id}`)).toHaveAttribute("required", "");
    await expect(
      page.locator(`label[for="${id}"] [data-required-indicator]`),
    ).toHaveCount(0);
  }
  await expect(page.locator("#institution-description")).not.toHaveAttribute(
    "required",
    "",
  );

  const passwordAlignment = await page.evaluate(() => {
    const input = document.querySelector<HTMLInputElement>(
      "#administrator-password",
    )!;
    const toggle = document.querySelector<HTMLButtonElement>(
      'button[aria-controls="administrator-password"]',
    )!;
    const inputBox = input.getBoundingClientRect();
    const toggleBox = toggle.getBoundingClientRect();
    return Math.abs(
      inputBox.top + inputBox.height / 2 -
        (toggleBox.top + toggleBox.height / 2),
    );
  });
  expect(passwordAlignment).toBeLessThanOrEqual(1);

  await mockDiscovery(page);
  await page.goto("/register");
  for (const id of [
    "registration-first-name",
    "registration-last-name",
    "registration-email",
    "registration-username",
    "registration-password",
    "registration-acknowledgment",
  ]) {
    await expect(page.locator(`#${id}`)).toHaveAttribute("required", "");
    await expect(
      page.locator(`label[for="${id}"] [data-required-indicator]`),
    ).toHaveCount(0);
  }

  const firstNameBox = await page.locator("#registration-first-name").boundingBox();
  const lastNameBox = await page.locator("#registration-last-name").boundingBox();
  expect(firstNameBox).not.toBeNull();
  expect(lastNameBox).not.toBeNull();
  expect(Math.abs(firstNameBox!.y - lastNameBox!.y)).toBeLessThanOrEqual(1);

  const checkboxAlignment = await page.evaluate(() => {
    const checkbox = document.querySelector<HTMLInputElement>(
      "#registration-acknowledgment",
    )!;
    const copy = checkbox.parentElement!.querySelector<HTMLElement>("span")!;
    const checkboxBox = checkbox.getBoundingClientRect();
    const copyBox = copy.getBoundingClientRect();
    const lineHeight = Number.parseFloat(getComputedStyle(copy).lineHeight);
    return Math.abs(
      checkboxBox.top + checkboxBox.height / 2 -
        (copyBox.top + lineHeight / 2),
    );
  });
  expect(checkboxAlignment).toBeLessThanOrEqual(2);
});

for (const pageCase of [
  { route: "/setup", heading: "Set up your institution" },
  { route: "/register", heading: "Create your Proctor account" },
] as const) {
  test(`${pageCase.route} follows dark mode and stays one-dimensional when narrow`, { tag: "@cross-browser" }, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });
    if (pageCase.route === "/setup") {
      await mockSetupStatus(page);
    } else {
      await mockDiscovery(page);
    }
    await page.goto(pageCase.route);
    await expect(
      page.getByRole("heading", { level: 1, name: pageCase.heading }),
    ).toBeVisible();

    if (pageCase.route === "/register") {
      const firstNameBox = await page
        .locator("#registration-first-name")
        .boundingBox();
      const lastNameBox = await page
        .locator("#registration-last-name")
        .boundingBox();
      expect(firstNameBox).not.toBeNull();
      expect(lastNameBox).not.toBeNull();
      expect(lastNameBox!.y).toBeGreaterThanOrEqual(
        firstNameBox!.y + firstNameBox!.height,
      );
    }

    const theme = await page.evaluate(() => ({
      canvas: getComputedStyle(document.documentElement).backgroundColor,
      body: getComputedStyle(document.body).backgroundColor,
      colorScheme: getComputedStyle(document.documentElement).colorScheme,
    }));
    expect(theme.body).toBe(theme.canvas);
    expect(theme.colorScheme).toBe("dark");

    await page.evaluate(() => {
      document.body.style.zoom = "2";
    });
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
}

test("the access shell remains keyboard reachable and one-dimensional at zoom", { tag: "@cross-browser" }, async ({
  browserName,
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockDiscovery(page);
  await page.goto("/login");

  await page.keyboard.press(browserName === "webkit" ? "Alt+Tab" : "Tab");
  const skipLink = page.getByRole("link", { name: "Skip to sign in" });
  await expect(skipLink).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.locator("#main-content")).toBeFocused();

  await page.evaluate(() => {
    document.body.style.zoom = "2";
  });
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
  );
  expect(overflow).toBeLessThanOrEqual(1);
});

function colorToRGB(color: string): string {
  const value = color.replace("#", "");
  const channels = [0, 2, 4].map((index) =>
    Number.parseInt(value.slice(index, index + 2), 16),
  );
  return `rgb(${channels.join(", ")})`;
}
