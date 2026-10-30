# @stateforensics/sdk

Typed `fetch`-based client for the StateForensics `/v1` API.

```ts
import { Client } from "@stateforensics/sdk";
const c = new Client("http://127.0.0.1:8080", token);
const job = await c.wait(await c.reconcile(project, rulesetId, "", "nightly-2026-12-20"));
for await (const f of c.findings(project, "CONFIRMED_MISMATCH")) console.log(f.id, f.logical_id);
```

Errors throw `APIError` with the stable `code`. There is no live-execution method, by design.
