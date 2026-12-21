# Contract — approved-action SDK (`internal/lab/sdk`)

A lab profile is a Go value `sdk.Profile{Name, FixtureVersion, EntityType, AuthoritySource,
Adapters, Faults, PreFault, Deliver, Bump}`.

- `sdk.Adapter` — `Spec() Spec{ID, Kind, Idempotency, Description, NegativeControl}` and
  `Apply(run, entity, Action) (Result, error)`. The id is the catalog adapter id
  (`name@version`). Errors are typed: `Denied` (403), `Conflict` (409), `Invalid` (400).
- Helpers: `CheckPinned` (refuse a stale authority version), `CheckAfter` (refuse until every
  dependency key was accepted), `Run.Effect` / `Run.Noop` (ledger and acknowledgements),
  `Run.Notify` (mock outbound only), `VersionDigest`.
- `sdk.Apply` refuses direct and manual actions (403) whatever the catalog says, unknown
  adapters (404), missing entities (409) and keyed actions without a key (400).
- `sdk.FaultSpec{ID, Description, Hypotheses}` — typed lab faults for cause-injection
  experiments; `Deliver` applies the upstream event with the fault and reports whether it was
  injected; `PreFault` returns the entity before delivery (the invariant holds).
- Contract tests: `sdk.RunContract(profile, cases)` and `sdk.Coverage(profile, cases)` — every
  adapter needs a positive and a negative case, and every action kind except
  `manual_correction` needs a non-negative-control adapter.
