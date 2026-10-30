# stateforensics (Python SDK)

Standard-library client for the StateForensics `/v1` API.

```python
from stateforensics import Client
c = Client("http://127.0.0.1:8080", token)
job = c.wait(c.reconcile(project, ruleset_id, idempotency_key="nightly-2026-12-20"))
for f in c.findings(project, category="CONFIRMED_MISMATCH"):
    print(f["id"], f["logical_id"])
```

Errors raise `APIError` with the stable `code` (`POLICY_DENIED`, `APPROVAL_REQUIRED`,
`CONFLICT`, ...). There is no method for live execution, by design.
