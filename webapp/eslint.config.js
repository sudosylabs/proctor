// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import eslint from "@eslint/js";
import globals from "globals";
import tseslint from "typescript-eslint";

const licenseHeader = {
  create(context) {
    return {
      Program(node) {
        const [first, second, third] = context.sourceCode.text.split(/\r?\n/, 3);
        const copyright = /^\/\/ Copyright \(c\) \d{4}(?:-(?:\d{4}|present))? \S.*\. All rights reserved\.$/;
        const spdx = "// SPDX-License-Identifier: AGPL-3.0-only";
        const original = copyright.test(first) && second === spdx;
        const copied = /^\/\/ Copyright (?:\(c\) )?\d{4}(?:-(?:\d{4}|present))? \S/.test(first)
          && second?.startsWith("// Modifications Copyright ")
          && copyright.test(second.replace("// Modifications ", "// "))
          && third === spdx;
        if (!original && !copied) {
          context.report({ node, message: "Add the AGPL-3.0-only copyright and SPDX header." });
        }
      },
    };
  },
};

export default tseslint.config(
  { ignores: ["dist", "*.tsbuildinfo"] },
  {
    files: ["**/*.{js,mjs,ts,tsx}"],
    plugins: { proctor: { rules: { "license-header": licenseHeader } } },
    rules: { "proctor/license-header": "error" },
  },
  {
    files: ["src/api/generated/**/*.ts"],
    extends: [tseslint.configs.disableTypeChecked],
    rules: { "@typescript-eslint/no-empty-object-type": "off" },
  },
  eslint.configs.recommended,
  ...tseslint.configs.recommended,
  {
    files: [
      "**/*.{js,mjs}",
      "vite.config.ts",
      "vitest.config.ts",
      "playwright.config.ts",
      "playwright.e2e.config.ts",
      "tests/e2e/**/*.ts",
    ],
    languageOptions: {
      globals: globals.node,
    },
  },
  {
    files: ["**/*.{ts,tsx}"],
    languageOptions: {
      ecmaVersion: 2023,
      globals: globals.browser,
    },
    rules: {
      "no-restricted-imports": [
        "error",
        {
          paths: [
            {
              name: "lucide-react",
              message:
                "Import product icons through components/Icon/Icon instead.",
            },
          ],
        },
      ],
    },
  },
  {
    files: ["src/components/Icon/Icon.tsx"],
    rules: {
      "no-restricted-imports": "off",
    },
  },
);
