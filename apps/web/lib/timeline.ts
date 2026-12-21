// Lane layout for the case timeline. The engine returns a partial order (layers), not a
// total order by wall clock, so x is the layer and y is the source lane. Edges are classified
// by what they prove: causal links vs. sequence within a partition vs. mere temporal adjacency.

export interface TimelineNode {
  node: string;
  source?: string;
  label?: string;
  kind?: string;
  layer: number;
  time?: string | null;
  uncertainty_ms?: number;
  strong_predecessors?: string[];
  /** Conflict flags of the entry's ordering/identity edges (clock_conflict, cycle, ...). */
  conflict_flags?: string[];
  /** False for members of a strong cycle: the layer is not a position in a partial order. */
  ordered?: boolean;
  evidence_refs?: string[];
  positions?: string[];
}

export interface GraphNode {
  id: string;
  kind: string;
  source?: string;
  label?: string;
  time?: string | null;
}

export interface GraphEdge {
  src: string;
  dst: string;
  edge_kind: string;
  confidence: string;
  method?: string;
  conflict_flags?: string[];
}

export type Strength = "causal" | "sequence" | "hypothesis" | "temporal";

const RANK: Record<Strength, number> = { causal: 0, sequence: 1, hypothesis: 2, temporal: 3 };

export function edgeStrength(kind: string): Strength | null {
  switch (kind) {
    case "explicit_causation":
    case "trace_parent":
    case "producer_consumer":
    case "outbox":
    case "transaction":
      return "causal";
    case "offset_contiguous":
      return "sequence";
    case "dependency_hypothesis":
      return "hypothesis";
    case "observed_precedes":
      return "temporal";
    default:
      return null;
  }
}

export interface PlacedNode extends TimelineNode {
  x: number;
  y: number;
  missing: boolean;
  /** Member of a strong cycle: its layer is not a position in the partial order. */
  unordered: boolean;
  /** Conflict flags of the entry's ordering/identity edges (empty when none). */
  flags: string[];
}

export interface PlacedEdge {
  src: string;
  dst: string;
  strength: Strength;
  kind: string;
  method?: string;
  conflict: boolean;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
}

export interface Layout {
  lanes: { source: string; y: number }[];
  nodes: PlacedNode[];
  edges: PlacedEdge[];
  width: number;
  height: number;
}

export interface LayoutOptions {
  colW: number;
  laneH: number;
  padL: number;
  padT: number;
  padR: number;
}

const DEFAULTS: LayoutOptions = { colW: 150, laneH: 92, padL: 176, padT: 6, padR: 96 };

/**
 * Place timeline nodes (plus missing_event nodes from the graph) on source lanes and keep the
 * single strongest edge between each ordered pair, so a causal link is never drawn as "before".
 */
export function layout(timeline: TimelineNode[], graph: { nodes?: GraphNode[]; edges?: GraphEdge[] } = {}, opts: Partial<LayoutOptions> = {}): Layout {
  const o = { ...DEFAULTS, ...opts };
  const all: TimelineNode[] = [...timeline];
  const seen = new Set(all.map((n) => n.node));
  const maxLayer = all.reduce((m, n) => Math.max(m, n.layer), -1);
  // Missing events are first-class evidence: place them after the last observed layer.
  for (const g of graph.nodes ?? []) {
    if (g.kind === "missing_event" && !seen.has(g.id)) {
      all.push({ node: g.id, source: g.source, label: g.label, kind: g.kind, layer: maxLayer + 1, time: g.time ?? null });
      seen.add(g.id);
    }
  }
  const sources: string[] = [];
  for (const n of all) {
    const s = n.source ?? "unknown";
    if (!sources.includes(s)) sources.push(s);
  }
  const laneY = (s: string) => o.padT + sources.indexOf(s) * o.laneH + o.laneH / 2;
  const slot = new Map<string, number>();
  const placed: PlacedNode[] = all
    .slice()
    .sort((a, b) => a.layer - b.layer || a.node.localeCompare(b.node))
    .map((n) => {
      const s = n.source ?? "unknown";
      const key = `${s}|${n.layer}`;
      const k = slot.get(key) ?? 0;
      slot.set(key, k + 1);
      return {
        ...n,
        source: s,
        x: o.padL + n.layer * o.colW + k * 18,
        y: laneY(s) + k * 22,
        missing: n.kind === "missing_event",
        unordered: n.ordered === false,
        flags: [...(n.conflict_flags ?? [])],
      };
    });
  const pos = new Map(placed.map((n) => [n.node, n]));
  const best = new Map<string, PlacedEdge>();
  for (const e of graph.edges ?? []) {
    const st = edgeStrength(e.edge_kind);
    const a = pos.get(e.src);
    const b = pos.get(e.dst);
    if (!st || !a || !b || a === b) continue;
    const key = `${e.src}→${e.dst}`;
    const cur = best.get(key);
    if (cur && RANK[cur.strength] <= RANK[st]) continue;
    best.set(key, {
      src: e.src,
      dst: e.dst,
      strength: st,
      kind: e.edge_kind,
      method: e.method,
      conflict: (e.conflict_flags ?? []).length > 0,
      x1: a.x,
      y1: a.y,
      x2: b.x,
      y2: b.y,
    });
  }
  // A causal or sequence edge already explains the order; drop the redundant reverse-free "before".
  const edges = [...best.values()].sort((a, b) => RANK[b.strength] - RANK[a.strength]);
  const lastLayer = placed.reduce((m, n) => Math.max(m, n.layer), 0);
  const width = o.padL + lastLayer * o.colW + o.padR;
  const height = o.padT * 2 + Math.max(1, sources.length) * o.laneH;
  return { lanes: sources.map((s) => ({ source: s, y: laneY(s) })), nodes: placed, edges, width, height };
}
