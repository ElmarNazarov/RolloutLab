# @rolloutlab/sdk

Typed TypeScript client for the RolloutLab `/v1` API (Node ≥ 20 or browsers via `fetch`).

```ts
import { Client } from "@rolloutlab/sdk";
const c = new Client({ baseUrl: "https://rolloutlab.internal", token: process.env.ROLLOUTLAB_TOKEN, project: "demo-order" });
const rel = await c.createRelease("release.yaml");
const job = await c.wait((await c.startCampaign(rel.id)).id);
console.table(await c.matrix(job.id));
const gate = await c.gate(job.id);
process.exit(gate.exitCode);
```

* Every `startCampaign` sends an `Idempotency-Key` (generated if omitted).
* Errors are `RolloutLabError` with a stable `code` and `requestId`.
* Do not put admin or service tokens in browser code; the web UI talks to its own server.
* An owner or admin rotates a CI service token with
  `rotateServiceToken(principalId, { graceSeconds: 3600 })`: the new token is in the response once;
  the old one keeps working for the grace period (at most 7 days, `0` revokes it at once).
