// Review and approval logic shared by the screens (kept free of React so it can be unit-tested
// with node --test). The server decides every approval; these helpers only choose which
// controls to offer and how to explain a refusal. They never mark anything approved on their own.

export interface Problem {
  status: number;
  code: string;
  detail: string;
}

/**
 * Why the server refused a review action, when the UI can explain it better than the raw
 * problem: four eyes (the reviewer must differ from the author or requester), a conflict
 * (already decided, or the object changed since it was shown) or an unsupported request.
 */
export type Refusal = "four_eyes" | "conflict" | "unsupported" | null;

const FOUR_EYES = /four[ -]eyes|must differ|other than (its|the) (author|registrant|requester|creator)|different (subject|person|member)/i;

export function refusal(e: Problem): Refusal {
  if (e.status === 403 && (e.code === "APPROVAL_REQUIRED" || e.code === "POLICY_DENIED") && FOUR_EYES.test(e.detail)) return "four_eyes";
  if (e.status === 409 || e.code === "CONFLICT") return "conflict";
  if (e.code === "UNSUPPORTED") return "unsupported";
  return null;
}

/** True when the signed-in subject is the author: the server will refuse unless self-approval is allowed. */
export function selfReview(actor?: string, author?: string): boolean {
  return !!actor && !!author && actor === author;
}

// ---- schedules ---------------------------------------------------------------------------

export interface ScheduleLike {
  approved: boolean;
  revoked: boolean;
  suspended?: boolean;
  runs_used: number;
  budget_runs: number;
}

export type ScheduleState = "revoked" | "suspended" | "exhausted" | "approved" | "pending";

export function scheduleState(s: ScheduleLike): ScheduleState {
  if (s.revoked) return "revoked";
  if (s.suspended) return "suspended";
  if (!s.approved) return "pending";
  if (s.runs_used >= s.budget_runs) return "exhausted";
  return "approved";
}

/** Approve: a pending or suspended schedule (approving a suspended one resumes it). Revoke: anything not revoked. */
export function scheduleActions(s: ScheduleLike): { approve: boolean; revoke: boolean } {
  const st = scheduleState(s);
  return { approve: st === "pending" || st === "suspended", revoke: st !== "revoked" };
}

export const INTERVAL_MIN_S = 60;
export const INTERVAL_MAX_S = 31 * 24 * 3600;
export const BUDGET_MAX = 100000;

/** Request body for POST /schedules from the form (interval in minutes), or the invalid fields. */
export function scheduleBody(rulesetId: string, minutes: string, budget: string): { body?: { ruleset_id: string; interval_seconds: number; budget_runs: number }; errors: string[] } {
  const errors: string[] = [];
  const m = Number(minutes);
  const b = Number(budget);
  if (!rulesetId) errors.push("ruleset_id");
  if (!Number.isInteger(m) || m * 60 < INTERVAL_MIN_S || m * 60 > INTERVAL_MAX_S) errors.push("interval_seconds");
  if (!Number.isInteger(b) || b < 1 || b > BUDGET_MAX) errors.push("budget_runs");
  if (errors.length) return { errors };
  return { body: { ruleset_id: rulesetId, interval_seconds: m * 60, budget_runs: b }, errors };
}

// ---- gaps: accepted-loss attestation ------------------------------------------------------

export interface GapLike {
  resolved: boolean;
  closed_at?: string;
  attestation?: { requested_by: string; approved_by?: string; approved_at?: string } | null;
}

/**
 * closed: a later full read covers the gap. accepted_loss: a four-eyes attestation bounds the
 * loss; cutoffs inside it stay incomplete (never a green state). attestation_requested: waiting
 * for a second person. open: nothing yet.
 */
export type GapReview = "closed" | "accepted_loss" | "attestation_requested" | "open";

export function gapReview(g: GapLike): GapReview {
  if (g.closed_at) return "closed";
  if (g.attestation?.approved_at) return "accepted_loss";
  if (g.attestation) return "attestation_requested";
  return "open";
}

export function gapActions(g: GapLike): { request: boolean; approve: boolean; close: boolean } {
  const st = gapReview(g);
  const live = st === "open" || st === "attestation_requested";
  return { request: live, approve: st === "attestation_requested", close: live };
}

const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;

export function isRFC3339(s: string): boolean {
  return RFC3339.test(s) && !Number.isNaN(Date.parse(s));
}

/** Request body for POST /gaps/{gap}/attest, or the invalid fields (evidence and loss_from are required). */
export function attestBody(f: { evidence: string; note?: string; lossFrom: string; lossTo?: string }): {
  body?: { evidence: string; loss_from: string; loss_to?: string; note?: string };
  errors: string[];
} {
  const errors: string[] = [];
  const evidence = f.evidence.trim();
  const from = f.lossFrom.trim();
  const to = (f.lossTo ?? "").trim();
  if (!evidence) errors.push("evidence");
  if (!isRFC3339(from)) errors.push("loss_from");
  if (to && (!isRFC3339(to) || (isRFC3339(from) && Date.parse(to) < Date.parse(from)))) errors.push("loss_to");
  if (errors.length) return { errors };
  const body: { evidence: string; loss_from: string; loss_to?: string; note?: string } = { evidence, loss_from: from };
  if (to) body.loss_to = to;
  if (f.note?.trim()) body.note = f.note.trim();
  return { body, errors };
}

// ---- identity: match candidates (ambiguity queue) ----------------------------------------

/** A source's composite external id joins its key parts with U+001F; shown as "a · b". */
export function externalIdText(id: string): string {
  return id.split(String.fromCharCode(31)).join(" · ");
}

export interface CandidateLike {
  id: string;
  record_ref: string;
  source: string;
  external_id: string;
  entity_type: string;
  logical_id: string;
  score: number;
  decision: string;
}

export interface CandidateGroup<C extends CandidateLike> {
  recordRef: string;
  source: string;
  externalId: string;
  entityType: string;
  candidates: C[];
}

/**
 * Pending candidates grouped by the unresolved record, best score first (ties by logical id).
 * A score is never decisive: every candidate needs a human accept or reject.
 */
export function candidateGroups<C extends CandidateLike>(items: C[]): CandidateGroup<C>[] {
  const by = new Map<string, CandidateGroup<C>>();
  for (const c of items) {
    if (c.decision !== "pending") continue;
    let g = by.get(c.record_ref);
    if (!g) {
      g = { recordRef: c.record_ref, source: c.source, externalId: c.external_id, entityType: c.entity_type, candidates: [] };
      by.set(c.record_ref, g);
    }
    g.candidates.push(c);
  }
  const out = [...by.values()];
  for (const g of out) g.candidates.sort((a, b) => b.score - a.score || a.logical_id.localeCompare(b.logical_id));
  out.sort((a, b) => a.source.localeCompare(b.source) || a.externalId.localeCompare(b.externalId));
  return out;
}

// ---- findings: disposition review and cause-injection experiments ------------------------

export const DISPOSITIONS = ["confirmed", "false_positive", "expected_difference", "needs_rule_change", "acknowledged"] as const;
export type Disposition = (typeof DISPOSITIONS)[number];

/** Experiments test a hypothesis of a mismatch; the API refuses them for other categories. */
export function experimentAllowed(category: string): boolean {
  return category === "CONFIRMED_MISMATCH" || category === "POSSIBLE_MISMATCH";
}

export function experimentApprovalBody(kind: string, decision: "approve" | "reject", comment: string) {
  return { hypothesis_kind: kind, decision, comment: comment.trim() };
}

// ---- reconciliation runs: review and resume ------------------------------------------------

export interface RunLike {
  state: string;
  review?: string;
}

/** Review: a COMPLETED run not yet reviewed (a review is final). Resume: a FAILED or CANCELLED run. */
export function runActions(r: RunLike): { review: boolean; resume: boolean } {
  return { review: r.state === "COMPLETED" && !r.review, resume: r.state === "FAILED" || r.state === "CANCELLED" };
}

// ---- recovery plans: cancel ---------------------------------------------------------------

export const PLAN_CANCELLED = "CANCELLED";

/** A cancelled plan is terminal: nothing can be approved, rehearsed or cancelled again. */
export function planActions(pl: { state: string; approved_by?: string }): { approve: boolean; rehearse: boolean; cancel: boolean } {
  const live = pl.state !== PLAN_CANCELLED;
  return { approve: live && !pl.approved_by, rehearse: live && !!pl.approved_by, cancel: live };
}

// ---- entity views across sources ------------------------------------------------------------

/**
 * Why there is no entity view: the entity is not in that run (not_found), the run's frozen
 * inputs can no longer be reproduced (inconclusive) or the run is not completed (not_completed).
 * Each is shown as such, never as an empty or matching view.
 */
export function entityViewProblem(e: Problem): "not_found" | "inconclusive" | "not_completed" | null {
  if (e.code === "NOT_FOUND" || e.status === 404) return "not_found";
  if (e.code === "INCONCLUSIVE") return "inconclusive";
  if (e.code === "CONFLICT") return "not_completed";
  return null;
}

/** API path of an entity's views in one reconciliation (the logical id is one escaped segment). */
export function entityViewsPath(project: string, logicalId: string, reconciliation?: string): string {
  const base = `/v1/projects/${encodeURIComponent(project)}/entities/${encodeURIComponent(logicalId)}/views`;
  return reconciliation ? `${base}?reconciliation=${encodeURIComponent(reconciliation)}` : base;
}

// ---- rule components ----------------------------------------------------------------------

export interface ComponentLike {
  version: number;
  hash: string;
}

/**
 * Per version (ascending), whether the component differs from the previous version of the same
 * rule set: "first" for the first version, then "changed" or "same" by content hash.
 */
export function componentChanges<C extends ComponentLike>(items: C[]): (C & { change: "first" | "changed" | "same" })[] {
  const sorted = [...items].sort((a, b) => a.version - b.version);
  return sorted.map((c, i) => ({ ...c, change: i === 0 ? "first" : c.hash === sorted[i - 1].hash ? "same" : "changed" }));
}

// ---- source spec revisions -----------------------------------------------------------------

export function revisionApprovable(r: { status: string }): boolean {
  return r.status === "proposed";
}
