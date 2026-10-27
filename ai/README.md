# stateforensics-ai

Optional, **off by default** AI assistance for StateForensics. It only proposes
hypotheses for a finding; the deterministic engine decides everything else.

* Input: one redacted case (finding + evidence graph) on stdin, from the control plane.
* Output: typed `{"provider", "hypotheses", "rejected", "redaction"}` on stdout.
* Redaction removes business values (typed placeholders), free text (labels, messages —
  which also neutralizes prompt injection planted in source data) and masks PII/secrets.
* Proposals must cite existing graph node ids, may only claim `CORRELATED` or `UNKNOWN`,
  may only name catalog intervention kinds, and are grounded again by the engine.

| `SF_AI_PROVIDER` | Behaviour |
|---|---|
| `off` (default) | returns no hypotheses, no network |
| `local` | deterministic structural heuristics, offline |
| `openai` | OpenAI-compatible `/chat/completions` (`SF_AI_BASE_URL`, `SF_AI_MODEL`, `OPENAI_API_KEY`) — works with local servers |
| `anthropic` | Anthropic Messages API (`SF_AI_MODEL`, `ANTHROPIC_API_KEY`) |

There is no default model: network providers require `SF_AI_MODEL` explicitly.

Enable for the control plane with `SF_AI_CMD="python -m stateforensics_ai"`; the project
must also opt in (`stateforensics project ai on local`).

```sh
pip install -e ".[test]" && pytest
```
