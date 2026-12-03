// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

export interface ApiResultOptions {
  data?: unknown;
  problemCode?: string;
  problemValue?: unknown;
}

export function apiResult(
  status: number,
  options: ApiResultOptions = {},
): never {
  const error =
    options.problemValue ??
    (options.problemCode === undefined
      ? undefined
      : {
          type: "/problems/test",
          title: "Test problem",
          status,
          code: options.problemCode,
        });
  return {
    data: options.data,
    error,
    response: new Response(null, { status }),
  } as never;
}
