# Examples

All data is synthetic. Each `run.sh` uses the CLI in local mode (no server) and asserts the
expected exit codes, so they double as end-to-end tests.

| Example | Shows |
|---|---|
| [erp-demo](erp-demo) | Reference scenario S1: CSV + JSONL, confirmed mismatch, plan, lab rehearsal, live check, signed bundle, offline replay |
| [events-demo](events-demo) | Debezium CDC + Kafka events, explicit causation → mechanism-supported explanation |
| [late-data](late-data) | Allowed lateness: pending first, revised to matched after the late event |
| [ambiguous](ambiguous) | Identity collision is reported as ambiguous, never as a mismatch |
| [1c-odata-mock](1c-odata-mock) | 1C-style OData v3 feed with paging and an egress allowlist |
