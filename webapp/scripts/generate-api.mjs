// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

import { writeFile } from "node:fs/promises";
import openapiTS, { astToString, COMMENT_HEADER } from "openapi-typescript";

const schema = new URL("../../server/openapi.json", import.meta.url);
const output = new URL("../src/api/generated/schema.ts", import.meta.url);
const licenseHeader = `// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only

`;

await writeFile(output, licenseHeader + COMMENT_HEADER + astToString(await openapiTS(schema)));
