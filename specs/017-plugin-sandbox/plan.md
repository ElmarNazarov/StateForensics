# Plan — Plugin sandbox, registry and scheduled alerts

## Decision: WebAssembly under wazero

Alternatives considered:

| Option | Isolation | Portability | Determinism | Verdict |
|---|---|---|---|---|
| Native subprocess with rlimits, Landlock and seccomp | kernel-dependent (Landlock ABI, seccomp filters per architecture) | Linux only | no (real clocks, randomness, scheduling) | rejected |
| Container per run (docker/podman) | strong, but needs a container runtime and socket access from the API/worker | needs Docker | no | rejected |
| WebAssembly in wazero (pure Go, no cgo) | capability-free by construction: only WASI preview1, no pre-opens | every platform the Go binaries build for | yes (virtual clocks, fixed randomness) | **chosen** |

wazero adds one dependency (`github.com/tetratelabs/wazero`, Apache-2.0, no transitive
dependencies).

## Components

- `internal/plugins/wasm.go` — `WasmRunner`: one wazero runtime per memory limit, compiled
  modules cached by artifact sha256, a fresh module instance per run with capped stdio,
  virtual clocks and deterministic randomness; import policy check at compile time.
- `internal/plugins/host.go`, `protocol.go`, `manifest.go` — envelope protocol
  `sf-plugin/1`, typed contracts, manifest preflight, digest pinning, retries.
- `internal/plugins/conformance.go` — contract suite with reproducible digest.
- `internal/plugins/labprofile.go` — `plugin-lab@1` profile served on loopback.
- `internal/service/plugins.go` — registry, conformance runs, approval, revocation,
  transform during ingest.
- `internal/service/schedules.go`, `alerts.go`, `internal/api/alerts.go` — signed
  schedules, scoped principal, suspension, sanitized alerts, list/SSE/metrics.
- `internal/plugins/plugintest` — builds the synthetic sample plugin to WebAssembly for
  tests (Go toolchain required at test time).
- `deploy/prometheus/schedule-alerts.rules.yml` — example alerting rules.

## Configuration

`SF_PLUGIN_DIR` enables execution. `SF_SCHEDULE_SIGNING_KEY` (or a key derived from
`SF_BUNDLE_SIGNING_KEY`) signs schedules.
