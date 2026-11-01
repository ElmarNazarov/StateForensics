# Case bundles and offline replay

`export` writes a **Forensic Case Bundle**. It is a zip with a manifest, the sanitized
canonical evidence, the rule version, the finding, the graph, the plan, the trials and the
limitations. It is signed with the deployment's Ed25519 key, and every member is listed by
SHA-256 digest. Export needs an approval with scope `export`. Restricted raw fields and
secrets are refused by the export policy.

```sh
stateforensics replay case.zip --trusted-key <base64 ed25519 public key>
```

Replay runs fully offline: no server, no network, no model. It reports:

- `valid`: manifest and digests intact (any tampering fails here);
- `trusted`: the signature matches a key you trust;
- `finding_reproduced`: the engine re-derives the same finding from the bundled evidence
  and rules;
- `graph_digest_match`: the evidence graph is byte-identical.

The same check is available as `POST /v1/bundles/replay` and in the SDKs.
