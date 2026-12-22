# Security suites

| Test | Proves | Requirements |
|---|---|---|
| `TestCrossProjectAttackOnEveryRoute` | a member of project B walks every API route that takes an id (taken from the router, so new routes are covered automatically) with project A's real ids and every A id in every parameter, on A's and on B's paths, with and without bodies carrying A's ids (including identifier tokens from A's bundle for detokenization). Every request on A's paths is answered as for a project that does not exist, no response carries an A id or A's data, and A's objects, jobs and ledger are unchanged (about 6,500 requests) | SF-T-33 (cross-project lab attacks), SF-T-01, SF-NFR-14 |
| `TestLabWorkerOfAnotherProjectCannotReachFixtures` | with a valid lab signature for its own project, even naming A's trial id, B cannot read, reset, act on, restart, change upstream, deliver to or tear down A's lab run on any lab profile, and A's run is unchanged; other trials, unsigned and wrongly keyed calls are refused; what the service sent to the lab for A holds no source location, secret reference or clear business key | SF-T-33, SF-NFR-14, SF-FR-39 (independent lab workers) |
| `TestTokensAndSessionSecretsStoredOnlyAsHashes` | after issuing a user token, a project-restricted token and a browser session through the API, neither the store dump nor any file under the data directory holds a token, session secret or CSRF token in clear, and each one's hash is present | §11, SF-NFR-14 |
| `TestAuditChainTamperIsDetected` | on a copy of the real on-disk store after scenario S1, editing an event's action, actor, detail or project, deleting the first, a middle or the next-to-last event, swapping two events or duplicating one makes `VerifyAuditTrail` fail | §11, SF-FR-38 |

Limit: the audit chain is a hash chain; signed checkpoints cover only the pruned head. Someone
able to rewrite the whole store can recompute a consistent chain from the genesis event, which
these tests do not (and cannot) detect.
