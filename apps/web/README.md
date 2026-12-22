# StateForensics web UI

Next.js (App Router, static export) in English and Russian. The Go API serves the
exported `out/` directory on the same origin (`SF_WEB_DIR`), so the bundle holds no API
URL and no credentials; the API token lives only in the tab's `sessionStorage`.

Screens follow the investigation path: overview → sources (read scopes, gaps,
quarantine) → rules (four-eyes approval) → reconciliations (cutoff, completeness) →
findings workbench → case investigator (divergence, evidence, causal timeline,
hypotheses) → recovery lab (candidates, rejected-by-policy, approval, lab trials,
mocked effects, verify current state, export) → audit chain. Operations is admin-only.

Rules the UI keeps:
- Status is always glyph + text; only `CONFIRMED_MISMATCH` and `MATCHED` are verdicts,
  everything else is labelled "not a verdict".
- Data fetching goes through TanStack Query (`useGet` in `lib/api.ts`); query keys follow the
  resource path, requests are not retried silently, and the cache is cleared on sign-in and
  sign-out.
- The evidence graph is a read-only React Flow (`@xyflow/react`) view
  (`components/Timeline.tsx`, layout in `lib/timeline.ts` and `lib/flow.ts`). Causation
  (solid), partition order (thin), hypotheses (dotted) and mere "happened before" (dashed)
  differ by line style and width; missing events are shape plus text; every node is a
  button reachable with Tab, and a table view carries the same data.
- There is no control that executes a recovery outside the lab, because the API has none.

```sh
just web-test          # typecheck, unit tests, static build (in node:22 container)
just web-e2e           # keyboard-only Playwright review with axe-core against the real API (apps/web-e2e)
NEXT_PUBLIC_SF_API=http://127.0.0.1:8080 npm run dev   # against a local API (CORS-free via same host recommended)
```
