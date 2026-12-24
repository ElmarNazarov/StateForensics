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
were approved by a second administrator, and are not revoked, can serve an action. A plugin
whose manifest lists projects serves only those projects. The handshake
(`GET /v1/lab/profile`) lists the actions of the approved plugins as the profile's adapters.
The fixture version and fingerprint are derived from the approved plugins and their digests.
The profile implements no fault actions, so cause-injection experiments are refused.

## Guards

The host enforces the same guards as the fixture service, before a plugin sees an action.
A plugin cannot switch them off.

- **Authentication:** every call except the handshake is signed for its project and trial
  with the runner's `SF_LAB_SECRET` (HMAC-SHA256). A run id must start with the trial id,
  and a run is visible only to the project that created it.
- **Synthetic state only:** lab ids (`<type>:lab-<hex>`), no source evidence.
- **Refused adapters:** direct state mutation and manual correction are refused (403).
  Their manifests are not approvable either.
- **Ordering:** an action whose prerequisites (`after`) were not acknowledged is refused
  (409).
- **Stale precondition:** an action pinned to an older version of the entity is refused
  (409). The version covers the source named by `SF_PLUGIN_LAB_AUTHORITY_SOURCE`, or the
  whole entity when it is unset.
- **Robustness runs:** `POST /restart` simulates a handler restart. Plugins keep no memory
  between calls, so only durable run state remains. `POST /upstream/{id}` moves the entity
  to a newer version by writing a lab-only version field (`lab_upstream_version`); no field
  the rules read is changed.

## Tests

- `internal/plugins/labprofile_test.go::TestLabProfileRunsAdapterPlugin`: guards of the
  profile.
- `internal/plugins/labprofile_test.go::TestPluginLabThroughRunner`: end to end through the
  lab runner, with handshake, authentication and the main, fresh, restart, reorder and
  newer-version runs.
- `internal/plugins/sandbox_test.go::TestSandboxIsIsolatedAndDeterministic`
- `internal/plugins/sandbox_test.go::TestConformanceSuiteIsReproducible`
- `internal/service/plugins_test.go::TestPluginRegistryAndApprovalWorkflow`

Guide: [writing an adapter or plugin](../../docs/guides/adapters.md).
