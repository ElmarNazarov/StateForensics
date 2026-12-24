# Tasks — Plugin sandbox, registry and scheduled alerts

Checked = implemented and covered by the tests in the test plan.

- [x] WebAssembly runner: no filesystem, network or environment; foreign imports refused
- [x] Deterministic clocks and randomness; reproducible output
- [x] Memory, time/CPU and output limits with typed errors; cancellation
- [x] Digest pinning at registration and before every run
- [x] Manifest preflight; no grantable capability
- [x] Contract suite through the sandbox with reproducible digest
- [x] Registry: admin-only registration, immutable name@version, four-eyes approval bound to
      a passing suite run of the pinned artifact, revocation
- [x] Transform plugins applied during ingest; rejects quarantined; fail closed when revoked
      or mispinned
- [x] Lab-adapter plugins served by the `plugin-lab@1` profile with mocked outbound effects
- [x] `plugin-lab@1` speaks the full lab protocol: typed handshake (approved plugins' actions),
      per-trial HMAC authentication and per-project runs, host-enforced ordering and
      stale-pin refusals, `/restart` and `/upstream`, direct and manual adapters refused
      (`labprofile_test.go::TestPluginLabThroughRunner`)
- [x] Signed schedules with scoped run-as principal, per-slot re-checks, budget,
      source-revocation suspension
- [x] Sanitized S10 alerts: list (cursor), SSE (resume), Prometheus counters, example rules
- [ ] Independent acceptance (SD-08)
