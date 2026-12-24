# Recovery labs

The recovery lab rehearses approved recovery plans against synthetic state, never against a
live system (see the [recovery lab guide](../docs/guides/recovery-lab.md)). This directory
is the catalog of the lab pieces named in section 10 of the
master specification (the list is in `layout` of `specs/revision-manifest.json`) and of every lab profile
the code registers. The Go and Rust code is not moved here; each README points to it.

| Directory | What it is | Profile |
|---|---|---|
| [state-model](state-model/README.md) | deterministic reference state model (`MODEL_ONLY` results) | none (in-engine) |
| [approved-action-sdk](approved-action-sdk/README.md) | SDK and contract suite for typed lab action adapters | none |
| [compose-demo](compose-demo/README.md) | ERP order lines and warehouse reservations | `compose-demo@1` |
| [shipping-demo](shipping-demo/README.md) | order service and shipping service | `shipping-demo@1` |
| [plugin-lab](plugin-lab/README.md) | actions executed by approved, sandboxed lab-adapter plugins | `plugin-lab@1` |

A fixture profile runs as `stateforensics-labsvc` (`cmd/labsvc`) on an isolated network
(Compose: the `lab` network with `internal: true`; Helm: a NetworkPolicy that denies all lab
egress), or in process for local CLI runs. Every lab call is signed per project and trial with
`SF_LAB_SECRET`. Outbound effects are recorded in a mock outbox.

`just spec-check` runs `scripts/spec/layout.py`, which fails when the profiles documented
here differ from the profiles registered in `internal/lab/profiles.go` (`Fixtures`) and
`internal/plugins/labprofile.go`, when a fixture profile's README misses an action adapter,
a fault or the fixture version the code defines, or when a named path or test does not exist.
