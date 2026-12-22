# plugin-lab@1: sandboxed lab-adapter plugins

- **Profile:** `plugin-lab@1`
- **Code:** `internal/plugins/labprofile.go` (profile), `internal/plugins/wasm.go` (sandbox),
  `internal/plugins/conformance.go` (contract suite); wired in `internal/runtime/runtime.go`
- **Reference plugin:** `internal/plugins/plugintest/testdata/sampleplugin/main.go`

An isolated lab profile with the same HTTP protocol as the fixture profiles, whose action
adapters are approved `sf.lab-action/v1` plugins. Each action runs in the wazero WebAssembly
sandbox (no filesystem, network or environment; deterministic clock and randomness; memory,
CPU, time and output quotas). Run state lives only in this process, and every outbound effect
a plugin reports must target `mock://`, so a rehearsal never sends a real message.

Only plugins that are registered with a pinned digest, have passed the conformance suite and
were approved by a second administrator, and are not revoked, can serve an action. The
fixture versions, adapters and faults of this profile are whatever approved plugins declare,
so they are not listed here.

## Tests

- `internal/plugins/labprofile_test.go::TestLabProfileRunsAdapterPlugin`
- `internal/plugins/sandbox_test.go::TestSandboxIsIsolatedAndDeterministic`
- `internal/plugins/sandbox_test.go::TestConformanceSuiteIsReproducible`
- `internal/service/plugins_test.go::TestPluginRegistryAndApprovalWorkflow`

Guide: [writing an adapter or plugin](../../docs/guides/adapters.md).
