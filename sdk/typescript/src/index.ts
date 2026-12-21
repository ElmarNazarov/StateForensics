/**
 * TypeScript client for the StateForensics `/v1` API. Uses the platform `fetch`.
 * There is deliberately no live-execution method: the API has no such endpoint.
 */

export type Category =
  | "MATCHED" | "EXPECTED_DIFFERENCE" | "PENDING_WINDOW" | "AMBIGUOUS_IDENTITY" | "SOURCE_GAP"
  | "UNKNOWN_RULE" | "POSSIBLE_MISMATCH" | "CONFIRMED_MISMATCH" | "INFRA_ERROR";

export type ErrorCode =
  | "INVALID_INPUT" | "POLICY_DENIED" | "APPROVAL_REQUIRED" | "CONFLICT" | "RESOURCE_LIMIT"
  | "UNSUPPORTED" | "INCONCLUSIVE" | "INTERNAL_ERROR" | "NOT_FOUND" | "UNAUTHENTICATED";

export type JobState = "QUEUED" | "RUNNING" | "SUCCEEDED" | "FAILED" | "CANCELLED" | "BLOCKED";

export interface Job {
  id: string; project_id?: string; kind: string; state: JobState; attempts?: number; result?: Record<string, unknown>; error?: string; error_code?: ErrorCode;
  idempotency_key?: string; input_hash?: string; cancel_requested?: boolean; created_by?: string; created_at?: string; updated_at?: string;
}
/** One page of a list resource. `next` is an opaque cursor (absent on the last page). */
export interface Page<T> { items: T[]; next?: string }
/** Paging options: `limit` is capped by the server; `cursor` is a previous page's `next`. */
export interface PageOptions { limit?: number; cursor?: string }
export interface Source {
  id: string; project_id?: string; spec: Record<string, unknown> & { sourceId?: string; adapter?: string }; state: string; approved?: boolean;
  revoked?: boolean; completeness?: string; created_at?: string; updated_at?: string;
}
export interface Project {
  id: string; name: string; ai_enabled?: boolean; ai_provider?: "off" | "local" | "openai" | "anthropic" | ""; created_by?: string; created_at?: string;
  retention?: Record<string, unknown>;
}
/** A stored finding (FindingRecord); `finding` is the finding.v1 document with its evidence. */
export interface Finding {
  id: string; project_id?: string; category: Category; status: string; logical_id: string; entity_type: string; rule_id: string; rule_version: number;
  severity: string; revision: number; signature: string; reconciliation_id: string; superseded: boolean; superseded_by?: string;
  review?: string; reviewed_by?: string; finding?: Record<string, unknown>; created_at?: string;
}
export interface Hypothesis { id: string; kind: string; statement: string; evidence_class: string; origin: string; supporting_refs: string[]; missing_evidence: string[] }
export interface RecoveryPlan {
  id: string; project_id?: string; finding_ids: string[]; case_digest?: string; precondition_hash?: string; verdict: string; state: string; selected?: string;
  candidates?: unknown[] | null; rejected?: unknown[] | null; model_result?: Record<string, unknown>; approved_by?: string; approval_id?: string;
  expires_at?: string; created_by?: string; created_at?: string; live_state_warning?: string;
}
/** UNKNOWN: no verification target was evaluated, so nothing can be said about the current state. */
export type VerifyStatus = "RESOLVED" | "STILL_MISMATCHED" | "INCONCLUSIVE" | "UNKNOWN";
export interface VerificationResult {
  id: string; project_id?: string; plan_id: string; status: VerifyStatus; snapshot_digest?: string; created_at?: string; note: string;
  details: { logical_id: string; rule_id: string; category: string }[] | null;
  /** Source id → the ingest batch (snapshot) this verification read. */
  source_batches?: Record<string, string>;
}
/**
 * `trusted` is true only when the deployment's own key signed the bundle. A key passed to
 * `replay(zip, key)` is the caller's claim: a match is reported in `signer_matches_supplied_key`.
 */
export interface ReplayResult {
  case_id: string; valid: boolean; signer: string; trusted: boolean; signer_matches_supplied_key?: boolean;
  finding_reproduced: boolean; reproduced_category: string; graph_digest_match: boolean; files: string[] | null; notes: string[] | null;
}

export class APIError extends Error {
  constructor(public status: number, public code: ErrorCode, public detail: string, public requestId = "", public fields: Record<string, string> = {}) {
    super(`${code}: ${detail}`);
  }
}

const TERMINAL: JobState[] = ["SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED"];
const enc = encodeURIComponent;

export interface ClientOptions { fetch?: typeof fetch; timeoutMs?: number }

export class Client {
  private f: typeof fetch;
  private timeoutMs: number;
  constructor(private base: string, private token: string, opts: ClientOptions = {}) {
    this.base = base.replace(/\/+$/, "");
    this.f = opts.fetch ?? fetch;
    this.timeoutMs = opts.timeoutMs ?? 60_000;
  }

  async request<T>(method: string, path: string, body?: unknown, headers: Record<string, string> = {}): Promise<T> {
    const h: Record<string, string> = { Authorization: `Bearer ${this.token}`, Accept: "application/json", ...headers };
    let payload: BodyInit | undefined;
    if (body instanceof Uint8Array) { payload = body as unknown as BodyInit; h["Content-Type"] = "application/octet-stream"; }
    else if (body !== undefined) { payload = JSON.stringify(body); h["Content-Type"] = "application/json"; }
    const res = await this.f(this.base + path, { method, headers: h, body: payload, signal: AbortSignal.timeout(this.timeoutMs) });
    if (!res.ok) {
      let p: { code?: ErrorCode; detail?: string; request_id?: string; fields?: Record<string, string> } = {};
      try { p = await res.json(); } catch { /* non-JSON error */ }
      throw new APIError(res.status, p.code ?? "INTERNAL_ERROR", p.detail ?? res.statusText, p.request_id ?? "", p.fields ?? {});
    }
    const ct = res.headers.get("content-type") ?? "";
    if (ct.includes("application/zip")) return new Uint8Array(await res.arrayBuffer()) as T;
    const text = await res.text();
    return (text ? JSON.parse(text) : undefined) as T;
  }

  private p(project: string, ...parts: string[]): string {
    return `/v1/projects/${enc(project)}` + parts.map((x) => "/" + enc(x)).join("");
  }
  private idem(key?: string): Record<string, string> { return key ? { "Idempotency-Key": key } : {}; }

  /** Reads one page of a list resource. */
  page<T>(path: string, opts: PageOptions = {}): Promise<Page<T>> {
    const q: string[] = [];
    if (opts.limit) q.push(`limit=${opts.limit}`);
    if (opts.cursor) q.push(`cursor=${enc(opts.cursor)}`);
    const sep = path.includes("?") ? "&" : "?";
    return this.request<Page<T>>("GET", q.length ? path + sep + q.join("&") : path);
  }

  /** Iterates every item of a list resource, following the opaque cursors. */
  async *paginate<T>(path: string, opts: { limit?: number } = {}): AsyncGenerator<T> {
    let cursor = "";
    for (;;) {
      const page = await this.page<T>(path, { limit: opts.limit, cursor });
      yield* page.items;
      if (!page.next || page.next === cursor) return;
      cursor = page.next;
    }
  }

  private async all<T>(path: string): Promise<T[]> {
    const out: T[] = [];
    for await (const x of this.paginate<T>(path)) out.push(x);
    return out;
  }

  /** Revokes a token by id (admins: any token; others: their own). */
  revokeToken(id: string) { return this.request<{ id: string; subject: string; revoked: boolean }>("POST", `/v1/tokens/${enc(id)}/revoke`); }

  job(id: string) { return this.request<Job>("GET", `/v1/jobs/${enc(id)}`); }
  cancel(id: string) { return this.request<Job>("POST", `/v1/jobs/${enc(id)}/cancel`); }
  async wait(job: Job | string, { timeoutMs = 600_000, pollMs = 500 } = {}): Promise<Job> {
    const id = typeof job === "string" ? job : job.id;
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      const j = await this.job(id);
      if (TERMINAL.includes(j.state)) return j;
      if (Date.now() > deadline) throw new Error(`job ${id} still ${j.state}`);
      await new Promise((r) => setTimeout(r, pollMs));
    }
  }

  createProject(name: string) { return this.request<Project>("POST", "/v1/projects", { name }); }
  /** Every project the caller is a member of (all pages). */
  projects() { return this.all<Project>("/v1/projects"); }
  projectsPage(opts: PageOptions = {}) { return this.page<Project>("/v1/projects", opts); }
  sources(project: string) { return this.paginate<Source>(this.p(project, "sources")); }
  sourcesPage(project: string, opts: PageOptions = {}) { return this.page<Source>(this.p(project, "sources"), opts); }
  createSource(project: string, spec: Record<string, unknown>) { return this.request<Record<string, unknown>>("POST", this.p(project, "sources"), spec); }
  validateSource(project: string, source: string) { return this.request<Record<string, unknown>>("POST", this.p(project, "sources", source, "validate")); }
  approveSource(project: string, source: string) { return this.request<Record<string, unknown>>("POST", this.p(project, "sources", source, "approve")); }
  snapshot(project: string, source: string, idempotencyKey?: string) {
    return this.request<Job>("POST", this.p(project, "sources", source, "snapshot"), {}, this.idem(idempotencyKey));
  }
  createRuleSet(project: string, doc: Record<string, unknown>) { return this.request<Record<string, unknown>>("POST", this.p(project, "rulesets"), doc); }
  approveRuleSet(project: string, id: string) { return this.request<Record<string, unknown>>("POST", this.p(project, "rulesets", id, "approve")); }
  reconcile(project: string, rulesetId: string, cutoff = "", idempotencyKey?: string) {
    return this.request<Job>("POST", this.p(project, "reconciliations"), { ruleset_id: rulesetId, cutoff }, this.idem(idempotencyKey));
  }
  reconciliation(project: string, id: string) { return this.request<Record<string, unknown>>("GET", this.p(project, "reconciliations", id)); }
  findings(project: string, category?: Category) {
    return this.paginate<Finding>(this.p(project, "findings") + (category ? `?category=${enc(category)}` : ""));
  }
  finding(project: string, id: string) { return this.request<Finding>("GET", this.p(project, "findings", id)); }
  investigate(project: string, id: string, useAI = false) {
    return this.request<{ id: string; hypotheses: Hypothesis[] }>("POST", this.p(project, "findings", id, "investigate"), { use_ai: useAI });
  }
  proposePlan(project: string, finding: string) { return this.request<RecoveryPlan>("POST", this.p(project, "findings", finding, "recovery-plans")); }
  approvePlan(project: string, plan: string, opts: { scope?: "lab_rehearsal" | "export"; comment?: string; reject?: boolean } = {}) {
    return this.request<Record<string, unknown>>("POST", this.p(project, "recovery-plans", plan, "approvals"),
      { decision: opts.reject ? "reject" : "approve", scope: opts.scope ?? "lab_rehearsal", comment: opts.comment ?? "" });
  }
  rehearse(project: string, plan: string, profile?: string, idempotencyKey?: string) {
    return this.request<Job>("POST", this.p(project, "recovery-plans", plan, "lab-rehearse"), profile ? { profile } : {}, this.idem(idempotencyKey));
  }
  trials(project: string, plan: string) { return this.all<Record<string, unknown>>(this.p(project, "recovery-plans", plan, "trials")); }
  verifyCurrentState(project: string, plan: string) {
    return this.request<VerificationResult>("POST", this.p(project, "recovery-plans", plan, "verify-current-state"));
  }
  exportPlan(project: string, plan: string) { return this.request<Record<string, unknown>>("POST", this.p(project, "recovery-plans", plan, "export")); }
  downloadBundle(project: string, bundle: string) { return this.request<Uint8Array>("GET", this.p(project, "bundles", bundle, "download")); }
  replay(zip: Uint8Array, trustedKey?: string) {
    return this.request<ReplayResult>("POST", "/v1/bundles/replay" + (trustedKey ? `?trusted_key=${enc(trustedKey)}` : ""), zip);
  }
}
