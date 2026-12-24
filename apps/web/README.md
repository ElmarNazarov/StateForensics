# StateForensics web UI

The browser console for StateForensics, in English and Russian. It lets the people who own
the data review what the engine found and make the decisions that need a human: approve
read access to a source, approve rules, review identity matches, accept a documented data
loss, approve a schedule, review a case and approve a recovery rehearsal in the lab.

It is a static Next.js export (App Router). The Go API serves the exported `out/` directory
on its own origin (`SF_WEB_DIR`), so the bundle contains no API address and no secrets.

## Signing in and what the browser keeps

- You paste a personal API token once. The console exchanges it for a short-lived browser
  session (`POST /v1/sessions`) and forgets the token immediately; it is never stored.
- The session itself lives in an `HttpOnly`, `SameSite=Strict` cookie that page scripts
  cannot read.
- The tab keeps only the session's CSRF token in `sessionStorage`. Every state-changing
  request sends it in the `X-SF-CSRF` header; on its own it is useless without the cookie.
- Signing out revokes the session on the server and clears cached data. Global
  administrator and service tokens are refused here: they are for the CLI and API only.

## Screens

The screens follow an investigation from data to recovery:

| Screen | What you see and decide |
|---|---|
| Overview | Latest reconciliation, open findings, members, AI assistance on/off. |
| Sources | Read scopes to approve, snapshot pulls, quarantine, **spec revisions** to approve, **gaps**: request or approve an accepted-loss attestation, or close a gap after a full re-read. |
| Rules | Rule sets and their field mapping (four-eyes approval), and the **identity review queue**: accept or reject fuzzy match candidates. |
| Reconciliations | Start a run (cutoff, completeness per source) and **schedules**: create, approve, revoke. |
| Findings / case | The workbench, then one case: divergence, evidence, causal timeline, hypotheses, your **review disposition**, and **lab experiments** to approve, reject or run. |
| Recovery lab | Plan candidates, what policy rejected, approval for the lab only, rehearsals, mocked effects, verify current state, export. |
| Audit trail | The tamper-evident log of who did what. Operations is for operators. |

## Rules the UI keeps

- **No false green.** Status is always a glyph plus text, never colour alone. Only
  `CONFIRMED_MISMATCH` and `MATCHED` are verdicts; everything else is labelled "not a
  verdict". An accepted data loss stays "still incomplete"; a lab reproduction is "not proof
  of the production cause".
- **The server decides every approval.** The UI shows a hint when you are the author of what
  you are about to approve, but it never hides or fakes a result. When the server refuses
  (for example four eyes: a different person must approve), the reason is shown in the
  dialog together with the request id.
- **Keyboard first.** Every action is a real button or form control reachable with Tab;
  confirmations are native modal dialogs. Pending and error states are explicit, slow
  requests can be cancelled, failed ones retried.
- **Data fetching** goes through TanStack Query (`useGet` in `lib/api.ts`); query keys follow
  the resource path, requests are not retried silently, and the cache is cleared on sign-in
  and sign-out.
- **Evidence graph.** A read-only React Flow (`@xyflow/react`) view
  (`components/Timeline.tsx`, layout in `lib/timeline.ts` and `lib/flow.ts`). Causation
  (solid), partition order (thin), hypotheses (dotted) and mere "happened before" (dashed)
  differ by line style and width; missing events are shape plus text; every node is a
  button reachable with Tab, and a table view carries the same data.
- **Lab only.** There is no control that executes a recovery outside the lab, because the API
  has none.
- **Content-Security-Policy.** Each HTML page is served with a policy that allows only its own
  inline bootstrap scripts, by SHA-256 hash (`internal/api/webcsp.go`), and styles only from
  the bundle's own stylesheets; there is no `'unsafe-inline'` at all. Do not add inline
  `style` attributes or `<style>` elements to server-rendered markup: they would be blocked.
  API responses and other files get a policy that allows nothing to run.

## Code map

- `app/` – one folder per screen; `components/` – shared building blocks (`ui.tsx`:
  confirmation and decision dialogs, job buttons, error notes).
- `lib/http.ts` – framework-free HTTP helpers (session, CSRF, problem+json errors).
- `lib/review.ts` – review logic (which approval controls to offer, how to explain a refusal).
- `lib/dict.ts` – all strings; English is the source and Russian must have the same keys.

## Develop and test

```sh
just web-test          # typecheck, unit tests (lib/web.test.ts), static build, in a node:22 container
just web-e2e           # keyboard-only Playwright review with axe-core against the real API (apps/web-e2e)
NEXT_PUBLIC_SF_API=http://127.0.0.1:8080 npm run dev   # against a local API
```

The console sends its session cookie only to its own origin. For `next dev` on another port,
put the dev server and the API behind one origin (a local reverse proxy); the supported setup
is the API serving the exported bundle itself.
