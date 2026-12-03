// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { FormFeedback } from "./FormFeedback";

describe("FormFeedback", () => {
  it("keeps an empty polite status region mounted before a result exists", () => {
    const markup = renderToStaticMarkup(<FormFeedback />);

    expect(markup).toContain('data-proctor-form-feedback=""');
    expect(markup).toContain('role="status"');
    expect(markup).toContain('aria-live="polite"');
    expect(markup).toContain('aria-atomic="true"');
    expect(markup).not.toContain("data-proctor-notice");
  });

  it("renders no children while empty so it reserves no space", () => {
    const markup = renderToStaticMarkup(<FormFeedback />);

    expect(markup).toMatch(/^<div [^>]*><\/div>$/);
  });

  it("presents a failure as an error mark and words, without a box", () => {
    const markup = renderToStaticMarkup(
      <FormFeedback message="Review the details and try again." />,
    );

    expect(markup).toContain("Review the details and try again.");
    expect(markup).toContain('data-proctor-icon="error"');
    expect(markup).not.toContain("data-proctor-notice");
  });
});
