# rolloutlab (Python SDK)

Typed, dependency-free client for the RolloutLab `/v1` API.

```python
from rolloutlab import Client

c = Client("https://rolloutlab.internal", token, "demo-order")
rel = c.create_release("release.yaml")
job = c.wait(c.start_campaign(rel["id"])["id"])
print(c.matrix(job["id"]), c.gate(job["id"]))
```

* `start_campaign` always sends an `Idempotency-Key` (generated if you pass none) so retries return
  the same campaign; a different body with the same key is a `409 CONFLICT`.
* Errors are `RolloutLabError(status, code, detail, request_id)`; branch on `code`, never on text.
* `wait` returns on terminal **or** blocked states (`WAITING_APPROVAL`, `WAITING_INPUT`); a
  verdict is evidence only when the gate says `passed`.
* Approvals are refused for service tokens; a human reviewer approves in the UI, CLI or API.
* An owner or admin rotates a CI service token with
  `rotate_service_token(principal_id, grace_seconds=3600)`: the new token is in the response once;
  the old one keeps working for the grace period (at most 7 days, `0` revokes it at once).

See `examples/ci_gate.py`.
