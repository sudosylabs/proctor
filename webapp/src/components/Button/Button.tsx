// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import {
  forwardRef,
  type AnchorHTMLAttributes,
  type ButtonHTMLAttributes,
  type ReactNode,
} from "react";

import { Loading } from "../Loading/Loading";
import styles from "./Button.module.css";

export type ButtonVariant = "primary" | "secondary" | "danger" | "text";

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  isLoading?: boolean;
  loadingLabel?: ReactNode;
  variant?: ButtonVariant;
}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(
  function Button(
    {
      children,
      className,
      disabled = false,
      isLoading = false,
      loadingLabel,
      // A submit owner must ask for "submit"; a stray button inside a form
      // must never submit it.
      type = "button",
      variant = "primary",
      ...props
    },
    ref,
  ) {
    return (
      <button
        {...props}
        ref={ref}
        aria-busy={isLoading || undefined}
        className={classes(styles.button, styles[variant], className)}
        data-proctor-button-variant={variant}
        disabled={disabled || isLoading}
        type={type}
      >
        {/* The content stays in layout while loading so the button never
            changes size, and the owning feature keeps the only live region. */}
        <span className={styles.content} aria-hidden={isLoading || undefined}>
          {children}
        </span>
        {isLoading ? (
          <Loading className={styles.loading} label={loadingLabel ?? children} announce={false} />
        ) : null}
      </button>
    );
  },
);

export interface ButtonLinkProps
  extends AnchorHTMLAttributes<HTMLAnchorElement> {
  variant?: Exclude<ButtonVariant, "text">;
}

export const ButtonLink = forwardRef<HTMLAnchorElement, ButtonLinkProps>(
  function ButtonLink(
    { className, variant = "primary", ...props },
    ref,
  ) {
    return (
      <a
        {...props}
        ref={ref}
        className={classes(styles.button, styles[variant], className)}
        data-proctor-button-variant={variant}
      />
    );
  },
);

function classes(...values: Array<string | undefined>) {
  return values.filter((value): value is string => value !== undefined).join(" ");
}
