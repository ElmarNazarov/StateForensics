# Approved-action SDK

- **Code:** `internal/lab/sdk/sdk.go` (types), `internal/lab/sdk/contract.go` (contract suite)
- **Used by:** `internal/lab/profiles.go` (built-in fixture profiles) and
  `internal/lab/labsvc.go` (the lab HTTP service)

A lab profile (`sdk.Profile`) is a synthetic system: an entity type, the authority source
that actions are pinned to, a list of typed action adapters, typed faults for
cause-injection experiments and the hooks `PreFault`, `Deliver` and `Bump`.

An action adapter implements `sdk.Adapter`:

```go
type Adapter interface {
    Spec() Spec                                          // id, kind, idempotency, negative control
    Apply(run *Run, ent *EntityView, a Action) (Result, error)
}
```

Rules the SDK enforces in `sdk.Apply`, whatever the profile does:

- direct state mutation and `manual_correction` are never executed (403);
- a `keyed` adapter refuses an action without an idempotency key;
- an action on an entity that is not in the lab state is a conflict;
- `CheckPinned` refuses an action planned on another version of the authority record;
  `CheckAfter` enforces the plan's dependency order.

Effects go only to the run's synthetic state, its idempotency ledger and the mock outbox
(`Run.Effect`, `Run.Notify`); there is no other output.

## Contract suite

`sdk.RunContract` runs a profile's positive and negative cases, and `sdk.Coverage` fails
unless every adapter has both and every executable action kind (all but
`manual_correction`) has an implementation. A new profile must pass both before it can be
registered in `Fixtures` (`internal/lab/profiles.go`); `scripts/spec/layout.py` then requires a
README for it under `labs/`.

## Tests

- `internal/lab/contract_test.go::TestAdapterContracts`
- `internal/lab/contract_test.go::TestManualAndDirectNeverExecute`
- `internal/lab/contract_test.go::TestFaultsInjectDocumentedEffects`

Plugin authors write lab adapters as WebAssembly modules instead; see
[plugin-lab](../plugin-lab/README.md).
