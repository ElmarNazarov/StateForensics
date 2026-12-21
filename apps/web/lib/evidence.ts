// Views of the engine `explain` results shown on the case page: the divergence point and the
// graph-linked impact (schemas/evidence/evidence-graph.v1.schema.json).

export type DivergenceOrder = "single" | "strong_order" | "incomparable";

export interface Divergence {
  finding_id?: string;
  kind: string;
  node?: string | null;
  source?: string | null;
  time?: string | null;
  layer?: number | null;
  order: DivergenceOrder | string;
  candidates?: string[];
  incomparable_with?: string[];
  outside_window?: string[];
  comparable_cutoff?: string;
  evidence_refs?: string[];
  hypotheses?: string[];
  next_observations?: string[];
  statement?: string;
}

export type LinkedStatus = "affected" | "unaffected" | "uncertain" | "no_finding";

export interface LinkedImpact {
  anchors: { node: string; kind: string; hypotheses?: string[]; reached?: number }[];
  linked_count: number;
  affected_count?: number;
  unaffected_count?: number;
  uncertain_count?: number;
  no_finding_count?: number;
  sample?: { logical_id: string; status: LinkedStatus; category?: string | null; via?: string[] }[];
  sources?: string[];
  truncated?: boolean;
  complete: boolean;
  statement: string;
}

/**
 * Timeline nodes to mark as the divergence point: the point itself and, when the engine could
 * not order the earliest candidates, every candidate it is incomparable with. An `unknown`
 * divergence has no node and marks nothing.
 */
export function divergenceNodes(d: Divergence | null | undefined): string[] {
  if (!d || !d.node) return [];
  const out = [d.node];
  if (d.order === "incomparable") for (const n of d.incomparable_with ?? []) if (!out.includes(n)) out.push(n);
  return out;
}

export interface LinkedRow {
  status: "linked" | LinkedStatus;
  count: number;
  /** The linkage is incomplete, so the count is a lower bound, never a total. */
  atLeast: boolean;
}

/** Count rows of the graph-linked impact; counts the engine did not report are left out. */
export function linkedRows(l: LinkedImpact | null | undefined): LinkedRow[] {
  if (!l) return [];
  const atLeast = !l.complete;
  const rows: LinkedRow[] = [{ status: "linked", count: l.linked_count, atLeast }];
  const parts: [LinkedStatus, number | undefined][] = [
    ["affected", l.affected_count],
    ["unaffected", l.unaffected_count],
    ["uncertain", l.uncertain_count],
    ["no_finding", l.no_finding_count],
  ];
  for (const [status, count] of parts) if (typeof count === "number") rows.push({ status, count, atLeast });
  return rows;
}
