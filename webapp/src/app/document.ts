// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import type {
  ResolvedProductTheme,
  ThemeColorMetadata,
} from "../theme/ProductTheme";

export type DocumentDirection = "ltr" | "rtl";

export interface DocumentDescriptor {
  language: string;
  direction: DocumentDirection;
  title: string;
}

export const defaultDocumentDescriptor: DocumentDescriptor = {
  language: "en",
  direction: "ltr",
  title: "Proctor",
};

function themeColorMetadataMatches(
  elements: HTMLMetaElement[],
  desired: ThemeColorMetadata[],
): boolean {
  return (
    elements.length === desired.length &&
    elements.every((element, index) => {
      const metadata = desired[index];
      return (
        metadata !== undefined &&
        element.content === metadata.content &&
        (element.getAttribute("media") ?? undefined) === metadata.media
      );
    })
  );
}

function synchronizeThemeColorMetadata(
  document: Document,
  desired: ThemeColorMetadata[],
) {
  const existing = Array.from(
    document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]'),
  );
  if (themeColorMetadataMatches(existing, desired)) {
    return;
  }

  for (const element of existing) {
    element.remove();
  }
  for (const metadata of desired) {
    const element = document.createElement("meta");
    element.name = "theme-color";
    element.content = metadata.content;
    if (metadata.media !== undefined) {
      element.media = metadata.media;
    }
    document.head.append(element);
  }
}

export function synchronizeDocument(
  document: Document,
  descriptor: DocumentDescriptor,
  theme: ResolvedProductTheme,
) {
  const root = document.documentElement;
  root.lang = descriptor.language;
  root.dir = descriptor.direction;
  document.title = descriptor.title;

  if (theme.rootTheme === undefined) {
    root.removeAttribute("data-theme");
  } else {
    root.dataset.theme = theme.rootTheme;
  }
  synchronizeThemeColorMetadata(document, theme.themeColorMetadata);
}
