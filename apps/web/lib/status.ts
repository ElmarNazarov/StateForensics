// Display metadata for engine categories, evidence classes and verdicts.
// Every status is shown as glyph + text (never colour alone). Only two categories are
// verdicts about the business state; everything else is explicitly "not a verdict".

export type Tone = "bad" | "warn" | "wait" | "gap" | "ok" | "neutral" | "info";

export interface StatusMeta {
  tone: Tone;
  glyph: string;
  /** true only when the engine asserts a definite state comparison result */
  verdict: boolean;
}

export const CATEGORIES: Record<string, StatusMeta> = {
  CONFIRMED_MISMATCH: { tone: "bad", glyph: "■", verdict: true },
  POSSIBLE_MISMATCH: { tone: "warn", glyph: "◆", verdict: false },
  PENDING_WINDOW: { tone: "wait", glyph: "◷", verdict: false },
  SOURCE_GAP: { tone: "gap", glyph: "▨", verdict: false },
  AMBIGUOUS_IDENTITY: { tone: "warn", glyph: "⧉", verdict: false },
  UNKNOWN_RULE: { tone: "neutral", glyph: "?", verdict: false },
  EXPECTED_DIFFERENCE: { tone: "info", glyph: "≈", verdict: false },
  INFRA_ERROR: { tone: "gap", glyph: "!", verdict: false },
  MATCHED: { tone: "ok", glyph: "●", verdict: true },
};

/** Finding categories that describe a case and can be exported as a bundle. */
export const EXPORTABLE_CATEGORIES = [
  "CONFIRMED_MISMATCH",
  "POSSIBLE_MISMATCH",
  "AMBIGUOUS_IDENTITY",
  "SOURCE_GAP",
  "PENDING_WINDOW",
  "EXPECTED_DIFFERENCE",
  "UNKNOWN_RULE",
];

/**
 * Whether a finding can be exported on its own. Export needs a reviewer's export approval:
 * on the finding itself, or (CONFIRMED_MISMATCH) on one of its recovery plans. MATCHED is
 * not a case and INFRA_ERROR carries no evidence of the data; the API refuses both as
 * UNSUPPORTED, and any category this UI does not know.
 */
export function findingExportable(category: string): boolean {
  return EXPORTABLE_CATEGORIES.includes(category);
}

/** Workbench filter order: what needs attention first. */
export const CATEGORY_ORDER = [
  "CONFIRMED_MISMATCH",
  "POSSIBLE_MISMATCH",
  "SOURCE_GAP",
  "AMBIGUOUS_IDENTITY",
  "PENDING_WINDOW",
  "UNKNOWN_RULE",
  "EXPECTED_DIFFERENCE",
  "INFRA_ERROR",
  "MATCHED",
];

export const EVIDENCE_CLASSES: Record<string, StatusMeta> = {
  OBSERVED_FACT: { tone: "ok", glyph: "●", verdict: true },
  EXPERIMENT_SUPPORTED: { tone: "ok", glyph: "◉", verdict: false },
  MECHANISM_SUPPORTED: { tone: "info", glyph: "◎", verdict: false },
  CORRELATED: { tone: "warn", glyph: "◌", verdict: false },
  UNKNOWN: { tone: "neutral", glyph: "?", verdict: false },
};

export const VERDICTS: Record<string, StatusMeta> = {
  LAB_VERIFIED: { tone: "ok", glyph: "✓", verdict: true },
  MODEL_ONLY: { tone: "info", glyph: "◎", verdict: false },
  FAILED: { tone: "bad", glyph: "✕", verdict: true },
  UNKNOWN: { tone: "neutral", glyph: "?", verdict: false },
  POLICY_DENIED: { tone: "bad", glyph: "⊘", verdict: true },
  NEEDS_REVIEW: { tone: "warn", glyph: "◆", verdict: false },
  RESOLVED: { tone: "ok", glyph: "✓", verdict: true },
  STILL_MISMATCHED: { tone: "bad", glyph: "■", verdict: true },
  INCONCLUSIVE: { tone: "neutral", glyph: "?", verdict: false },
};

const FALLBACK: StatusMeta = { tone: "neutral", glyph: "·", verdict: false };

export function meta(kind: "category" | "evidence" | "verdict", value: string | undefined): StatusMeta {
  const table = kind === "category" ? CATEGORIES : kind === "evidence" ? EVIDENCE_CLASSES : VERDICTS;
  return (value && table[value]) || FALLBACK;
}

/** Render a typed engine value ({t:"dec",v:"9",u:"EUR"}) as text. */
export function typedValue(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v !== "object") return String(v);
  const o = v as { t?: string; v?: unknown; u?: string };
  if (o.t === "absent") return "absent";
  if (o.t === "null") return "null";
  if (o.t === "redacted") return "‹redacted›";
  if ("v" in o) return `${String(o.v)}${o.u ? " " + o.u : ""}`;
  return JSON.stringify(v);
}

/** Short form of digests and ids for dense tables; the full value stays in the title. */
export function short(id: string | undefined, keep = 12): string {
  if (!id) return "";
  const s = id.startsWith("sha256:") ? id.slice(7) : id;
  return s.length > keep + 1 ? s.slice(0, keep) + "…" : s;
}
