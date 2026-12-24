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
  id: string; project_id?: string; finding_ids: string[]; case_digest?: string; precondition_hash?: string; evidence_hash?: string; verdict: string; state: string; selected?: string;
  candidates?: unknown[] | null; rejected?: unknown[] | null; model_result?: Record<string, unknown>; approved_by?: string; approval_id?: string;
  expires_at?: string; created_by?: string; created_at?: string; live_state_warning?: string;
  cancelled_by?: string; cancelled_at?: string; cancel_reason?: string;
}
/**
 * VERIFIED_CURRENT_STATE: every target invariant passes and no other invariant of the case
 * regressed. PARTIAL: some, not all, hold (see `reason`). UNKNOWN: nothing can be said about
 * the current state (see `reason`). Former values: RESOLVED → VERIFIED_CURRENT_STATE;
 * STILL_MISMATCHED → UNKNOWN or PARTIAL with reason STILL_MISMATCHED; INCONCLUSIVE → UNKNOWN or
 * PARTIAL with reason INCONCLUSIVE; UNKNOWN → UNKNOWN with reason NOT_EVALUATED.
 */
/** A controlled lab cause-injection experiment (§8.4); supports a hypothesis for one lab profile and fixture version only. */
export interface Experiment {
  id: string; project_id?: string; finding_id: string; finding_signature?: string; hypothesis_kind: string; fault: string; profile: string;
  fixture_version: string; status: "COMPLETED" | "ERROR"; reproduced: boolean; checks: unknown[] | null; environment?: Record<string, unknown>;
  state_digests?: Record<string, string>; artifact?: string; approval_id?: string; job_id?: string; note: string; created_by?: string;
  started_at?: string; finished_at?: string;
}
export interface ExperimentRequest { hypothesis: string; fault?: string; profile?: string }
export type VerifyStatus = "VERIFIED_CURRENT_STATE" | "PARTIAL" | "UNKNOWN";
export type VerifyReason = "STILL_MISMATCHED" | "INCONCLUSIVE" | "NOT_EVALUATED" | "UNAFFECTED_REGRESSION";
export interface VerificationResult {
  id: string; project_id?: string; plan_id: string; status: VerifyStatus; reason?: VerifyReason; snapshot_digest?: string; created_at?: string; note: string;
  details: { logical_id: string; rule_id: string; category: string }[] | null;
  /** Each target's outcome and field values at plan time (before) and now (after); no operator action is inferred. */
  changes?: Record<string, unknown>[] | null;
  /** The other invariants of the case entities that passed at plan time, re-checked now. */
  unaffected?: { logical_id: string; rule_id: string; before: string; after: string }[] | null;
  /** Source id → the ingest batch (snapshot) this verification read. */
  source_batches?: Record<string, string>;
}
/** An API token or browser session as listed by the API; the secret and its hash are never returned. */
export interface APIToken {
  id: string; subject: string; scopes?: string[] | null; projects?: string[] | null; sources?: string[] | null; expires_at: string; created_at: string;
  /** "" for an API token, "session" for a browser session. */
  kind?: "" | "session"; parent_id?: string; origin?: string; revoked?: boolean; revoked_at?: string; revoked_by?: string;
  /** Break-glass token an administrator issued for a project member, with its reason. */
  impersonation?: boolean; reason?: string;
}
/** A newly issued token: `token` is the secret, shown once. */
export interface TokenIssued { token: string; id: string; expires_at: string; scopes?: string[] | null; projects?: string[] | null; sources?: string[] | null }
/** `reason` is required when a global administrator issues a token for a human subject that is already a project member (break-glass impersonation: at most 24 hours, no evidence, export or approvals). */
export interface TokenRequest { subject?: string; scopes?: string[]; projects?: string[]; sources?: string[]; ttl_hours?: number; reason?: string }
/**
 * `trusted` is true only when the deployment's own key signed the bundle. A key passed to
 * `replay(zip, key)` is the caller's claim: a match is reported in `signer_matches_supplied_key`.
 */
export interface ReplayResult {
  case_id: string; valid: boolean; signer: string; trusted: boolean; signer_matches_supplied_key?: boolean;
  finding_reproduced: boolean; reproduced_category: string; graph_digest_match: boolean; files: string[] | null; notes: string[] | null;
  /** Parquet tables the replay read its events and views from, and whether they read back to the JSONL members' exact bytes. */
  tables_read?: string[]; table_digest_match?: boolean;
}
/** Identifier tokens (idt_...) of the project's bundles reversed with the project key. */
export interface DetokenizeResult { identifiers: Record<string, string>; unresolved: string[] }

/** A rule component resource: each one is a key of the rule document, stored as rule-set versions. */
export type RuleComponentKind = "mappings" | "authorities" | "invariants";
export const RULE_COMPONENTS: readonly RuleComponentKind[] = ["mappings", "authorities", "invariants"];
/** One component of one rule-set version (mappings = entityTypes, authorities, invariants of the rule document). */
export interface RuleComponent {
  id: string; component: RuleComponentKind; ruleset: string; version: number; status: string; spec: unknown; hash: string; ruleset_hash: string;
  created_by: string; created_at: string; approved_by?: string; approved_at?: string; errors?: string[] | null; warnings?: string[] | null;
}
export interface RuleComponentRequest { ruleset: string; spec: unknown; base_version?: number }
/** Evidence reference of a source view: a ledger event the state was projected from. */
export interface ViewEvidence { source: string; event_id: string; partition: string; offset?: number; digest: string }
/** What one source says about an entity at the reconciliation's cutoff. */
export interface EntitySourceView {
  source: string; present: boolean; fields: Record<string, unknown>; last_change?: string; order_basis?: string; completeness?: unknown; evidence: ViewEvidence[];
}
/** The state of one logical entity in every source of a completed reconciliation, with the provenance to reproduce it. */
export interface EntityViews {
  logical_id: string; entity_type: string; identity: "resolved" | "ambiguous" | "unmatched" | string; parent?: string; reconciliation_id: string; cutoff: string;
  known_at?: string; ruleset_id: string; rule_hash: string; crosswalk_revision: number; events_digest?: string; views: EntitySourceView[];
}
/** A reconciliation run; review fields are set once a reviewer accepted or rejected a completed run. */
export interface Reconciliation {
  id: string; project_id?: string; state: string; ruleset_id?: string; cutoff?: string; known_at?: string; resumed_from?: string;
  review?: "accepted" | "rejected" | ""; reviewed_by?: string; reviewed_at?: string; review_comment?: string; [k: string]: unknown;
}

export class APIError extends Error {
  constructor(public status: number, public code: ErrorCode, public detail: string, public requestId = "", public fields: Record<string, string> = {}) {
    super(`${code}: ${detail}`);
  }
}

const TERMINAL: JobState[] = ["SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED"];
const enc = encodeURIComponent;

export interface ClientOptions { fetch?: typeof fetch; timeoutMs?: number }

function experimentBody(o: ExperimentRequest): Record<string, string> {
  const b: Record<string, string> = { hypothesis_kind: o.hypothesis };
  if (o.fault) b.fault = o.fault;
  if (o.profile) b.profile = o.profile;
  return b;
}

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

  /** Issue an API token; restrictions (scopes, projects, sources, lifetime) only narrow the caller's. */
  issueToken(req: TokenRequest = {}) { return this.request<TokenIssued>("POST", "/v1/tokens", req); }
  /** Your tokens and browser sessions (global admins: another subject, or "*"). */
  tokens(subject = "") { return this.all<APIToken>("/v1/tokens" + (subject ? `?subject=${enc(subject)}` : "")); }
  /** Revoke a token or session and every token minted with it; effective immediately and idempotent. */
  revokeToken(id: string) { return this.request<APIToken>("POST", `/v1/tokens/${enc(id)}/revoke`); }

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
  /** Re-run a FAILED or CANCELLED reconciliation (same rule set, cutoff and knowledge time) as a new job. */
  resumeReconciliation(project: string, id: string, idempotencyKey?: string) {
    return this.request<Job>("POST", this.p(project, "reconciliations", id, "resume"), undefined, this.idem(idempotencyKey));
  }
  /** Reviewer sign-off of a COMPLETED reconciliation (four-eyes: not by whoever ran it). */
  reviewReconciliation(project: string, id: string, decision: "accept" | "reject", comment?: string) {
    if (decision !== "accept" && decision !== "reject") throw new Error("decision must be accept or reject");
    return this.request<Reconciliation>("POST", this.p(project, "reconciliations", id, "review"), comment ? { decision, comment } : { decision });
  }
  /** State of one logical entity (`<entityType>:<key>`) in every source of a completed reconciliation (default: the latest one declaring the type). */
  entityViews(project: string, logicalId: string, reconciliation?: string) {
    return this.request<EntityViews>("GET", this.p(project, "entities", logicalId, "views") + (reconciliation ? `?reconciliation=${enc(reconciliation)}` : ""));
  }
  private componentPath(project: string, component: RuleComponentKind, ruleset?: string): string {
    if (!RULE_COMPONENTS.includes(component)) throw new Error(`component must be one of ${RULE_COMPONENTS.join(", ")}`);
    return this.p(project, component) + (ruleset ? `?ruleset=${enc(ruleset)}` : "");
  }
  /** One component of every rule-set version (optionally of one rule set name), following every page. */
  ruleComponents(project: string, component: RuleComponentKind, ruleset?: string) {
    return this.paginate<RuleComponent>(this.componentPath(project, component, ruleset));
  }
  ruleComponentsPage(project: string, component: RuleComponentKind, opts: PageOptions & { ruleset?: string } = {}) {
    return this.page<RuleComponent>(this.componentPath(project, component, opts.ruleset), opts);
  }
  ruleComponent(project: string, component: RuleComponentKind, rulesetId: string) {
    return this.request<RuleComponent>("GET", this.componentPath(project, component) + "/" + enc(rulesetId));
  }
  /** New draft version of the named rule set with only this component replaced; a different reviewer approves it. */
  proposeRuleComponent(project: string, component: RuleComponentKind, req: RuleComponentRequest) {
    const body: RuleComponentRequest = { ruleset: req.ruleset, spec: req.spec };
    if (req.base_version) body.base_version = req.base_version;
    return this.request<RuleComponent>("POST", this.componentPath(project, component), body);
  }
  approveRuleComponent(project: string, component: RuleComponentKind, rulesetId: string) {
    return this.request<RuleComponent>("POST", this.componentPath(project, component) + "/" + enc(rulesetId) + "/approve");
  }
  mappings(project: string, ruleset?: string) { return this.ruleComponents(project, "mappings", ruleset); }
  authorities(project: string, ruleset?: string) { return this.ruleComponents(project, "authorities", ruleset); }
  invariants(project: string, ruleset?: string) { return this.ruleComponents(project, "invariants", ruleset); }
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
  /** Withdraw a recovery plan (terminal CANCELLED, idempotent); queued rehearsals of it are cancelled. */
  cancelPlan(project: string, plan: string, reason?: string) {
    return this.request<RecoveryPlan>("POST", this.p(project, "recovery-plans", plan, "cancel"), reason ? { reason } : {});
  }
  verifyCurrentState(project: string, plan: string) {
    return this.request<VerificationResult>("POST", this.p(project, "recovery-plans", plan, "verify-current-state"));
  }
  /** The ValidatedPlan manifest of a lab-verified plan (schemas/plan/validated-plan.v1). */
  planManifest(project: string, plan: string) { return this.request<Record<string, unknown>>("GET", this.p(project, "recovery-plans", plan, "manifest")); }
  /** Approve (or reject) one lab cause-injection experiment; a reviewer other than the requester must approve. */
  approveExperiment(project: string, finding: string, opts: ExperimentRequest & { comment?: string; reject?: boolean }) {
    return this.request<Record<string, unknown>>("POST", this.p(project, "findings", finding, "experiments", "approvals"),
      { ...experimentBody(opts), decision: opts.reject ? "reject" : "approve", comment: opts.comment ?? "" });
  }
  /** Start an approved experiment in the lab (job kind `experiment`). Never touches a production source. */
  runExperiment(project: string, finding: string, opts: ExperimentRequest, idempotencyKey?: string) {
    return this.request<Job>("POST", this.p(project, "findings", finding, "experiments"), experimentBody(opts), this.idem(idempotencyKey));
  }
  experiments(project: string, finding: string) {
    return this.all<Experiment>(this.p(project, "findings", finding, "experiments"));
  }
  /** Reviewer export approval on a finding (any category that describes a case); another person exports. */
  approveFindingExport(project: string, finding: string, opts: { comment?: string; reject?: boolean } = {}) {
    return this.request<Record<string, unknown>>("POST", this.p(project, "findings", finding, "approvals"),
      { decision: opts.reject ? "reject" : "approve", scope: "export", comment: opts.comment ?? "" });
  }
  exportFinding(project: string, finding: string) { return this.request<Record<string, unknown>>("POST", this.p(project, "findings", finding, "export")); }
  detokenize(project: string, tokens: string[]) {
    return this.request<DetokenizeResult>("POST", this.p(project, "bundles", "detokenize"), { tokens });
  }
  exportPlan(project: string, plan: string) { return this.request<Record<string, unknown>>("POST", this.p(project, "recovery-plans", plan, "export")); }
  downloadBundle(project: string, bundle: string) { return this.request<Uint8Array>("GET", this.p(project, "bundles", bundle, "download")); }
  replay(zip: Uint8Array, trustedKey?: string) {
    return this.request<ReplayResult>("POST", "/v1/bundles/replay" + (trustedKey ? `?trusted_key=${enc(trustedKey)}` : ""), zip);
  }
}
