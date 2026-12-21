# Contract: per-source completeness passed to the engine

The `completeness` object of the `pipeline` and `reconcile` engine requests maps a source id
to:

| Field | Type | Meaning |
|---|---|---|
| `status` | `complete` \| `watermark` \| `heuristic` \| `partial` \| `gap` \| `unavailable` \| `unknown` \| `infra_error` | As known at the reconciliation's `known_at` |
| `as_of` | RFC 3339, optional | `complete` only: boundary (read start) of the complete read. The comparable cutoff is at most `as_of - clock_uncertainty_ms - allowed_late_ms` |
| `watermark` | RFC 3339, optional | `watermark`: provider-derived completion bound (stream: minimum caught-up read start). `heuristic`: annotation only |
| `clock_uncertainty_ms` | integer | Source clock uncertainty |
| `allowed_late_ms` | integer | Declared allowed lateness (`time.allowedLateSeconds` × 1000) |
| `note` | string | Human explanation |
| `by_entity_type` | map source entity type → the same object | Completeness of one entity type of the source (scoped gaps). Applies to rules that read that type |

Every field except `status` is optional. Older callers that send only `status`,
`watermark`, `clock_uncertainty_ms` and `note` keep their behaviour: `complete` without
`as_of` is unbounded, as before.
