// Turns the lane layout of a case timeline into nodes and edges for the graph view
// (@xyflow/react). Kept free of React so it can be unit-tested with node --test.
//
// What an edge proves is carried by its line style and width (solid = causation, thin =
// partition order, dotted = hypothesis, dashed = only "before"); evidence and missing events
// are carried by the node's shape and text, so no meaning depends on colour.

import type { Layout, Strength } from "./timeline.ts";

export const EDGE_STYLE: Record<Strength, { dash?: string; width: number; cls: string; ink: string }> = {
  causal: { width: 2.25, cls: "e-causal", ink: "var(--accent)" },
  sequence: { width: 1.25, cls: "e-sequence", ink: "var(--ink)" },
  hypothesis: { dash: "2 4", width: 1.5, cls: "e-hypothesis", ink: "var(--warn)" },
  temporal: { dash: "6 5", width: 1, cls: "e-temporal", ink: "var(--ink-2)" },
};

/** Size of an event marker; node positions are its top-left corner. */
export const MARK = 24;
export const LANE_H = 92;

/**
 * The handles of an event marker, declared instead of measured: @xyflow/react draws an edge
 * only when both end nodes have handle bounds, and bounds it measured from the DOM are dropped
 * when the node objects are replaced shortly after mounting (the hypotheses or a refetch
 * arriving, a focus change), which left the graph without edges. The boxes match the rendered
 * 1 px handles (`.tnode-handle`) centred on the marker's left and right edges.
 */
export const EVENT_HANDLES: readonly FlowHandle[] = Object.freeze([
  { type: "target", position: "left", x: -0.5, y: MARK / 2 - 0.5, width: 1, height: 1 },
  { type: "source", position: "right", x: MARK - 0.5, y: MARK / 2 - 0.5, width: 1, height: 1 },
]);

export interface EventData extends Record<string, unknown> {
  label: string;
  short: string;
  source: string;
  time?: string | null;
  missing: boolean;
  evidence: boolean;
  /** Part of the divergence point (the point, or a candidate it cannot be ordered against). */
  divergence: boolean;
  /** Not strongly ordered against the rest of the timeline. */
  unordered: boolean;
  /** Conflict flags of the entry's ordering/identity edges (clock_conflict, cycle, ...). */
  flags: string[];
  pressed: boolean;
  dim: boolean;
}
export interface LaneData extends Record<string, unknown> {
  label: string;
  alt: boolean;
}

/** A handle box relative to the node's top-left corner (the `handles` of @xyflow/react). */
export interface FlowHandle {
  type: "source" | "target";
  position: "left" | "right";
  x: number;
  y: number;
  width: number;
  height: number;
}

export interface FlowNode<T extends string, D> {
  id: string;
  type: T;
  position: { x: number; y: number };
  data: D;
  draggable: false;
  selectable: false;
  focusable: false;
  connectable: false;
  zIndex: number;
  width?: number;
  height?: number;
  handles?: FlowHandle[];
  style?: Record<string, string | number>;
}

export type EventNode = FlowNode<"event", EventData>;
export type LaneNode = FlowNode<"lane", LaneData>;

export interface FlowEdge {
  id: string;
  source: string;
  target: string;
  type: "default";
  className: string;
  style: { strokeWidth: number; strokeDasharray?: string };
  markerEnd: { type: "arrowclosed"; width: number; height: number; color: string };
  focusable: false;
  selectable: false;
  data: { strength: Strength; kind: string; method?: string; conflict: boolean };
}

export function toFlow(L: Layout, opts: { highlight: string[]; focus: string | null; divergence?: string[] }): { nodes: (LaneNode | EventNode)[]; edges: FlowEdge[] } {
  const hi = new Set(opts.highlight);
  const div = new Set(opts.divergence ?? []);
  const f = opts.focus;
  const neighbours = new Set<string>();
  if (f !== null) {
    for (const e of L.edges) {
      if (e.src === f) neighbours.add(e.dst);
      if (e.dst === f) neighbours.add(e.src);
    }
  }
  const fixed = { draggable: false, selectable: false, focusable: false, connectable: false } as const;
  const lanes: LaneNode[] = L.lanes.map((l, i) => ({
    id: `lane:${l.source}`,
    type: "lane",
    position: { x: 0, y: l.y - LANE_H / 2 },
    data: { label: l.source, alt: i % 2 === 1 },
    ...fixed,
    zIndex: -1,
    width: L.width,
    height: LANE_H,
    style: { width: L.width, height: LANE_H },
  }));
  const events: EventNode[] = L.nodes.map((n) => {
    const label = n.label ?? n.node;
    return {
      id: n.node,
      type: "event",
      position: { x: n.x - MARK / 2, y: n.y - MARK / 2 },
      data: {
        label,
        short: label.replace(`${n.source} `, ""),
        source: n.source ?? "unknown",
        time: n.time ?? null,
        missing: n.missing,
        evidence: hi.has(n.node),
        divergence: div.has(n.node),
        unordered: n.unordered,
        flags: [...n.flags],
        pressed: f === n.node,
        dim: f !== null && f !== n.node && !neighbours.has(n.node),
      },
      ...fixed,
      zIndex: 1,
      width: MARK,
      height: MARK,
      handles: EVENT_HANDLES.map((h) => ({ ...h })),
    };
  });
  const edges: FlowEdge[] = L.edges.map((e) => {
    const s = EDGE_STYLE[e.strength];
    const dim = f !== null && e.src !== f && e.dst !== f;
    return {
      id: `${e.src}->${e.dst}`,
      source: e.src,
      target: e.dst,
      type: "default",
      className: `edge ${s.cls}${dim ? " is-dim" : ""}${e.conflict ? " e-conflict" : ""}`,
      style: s.dash ? { strokeWidth: s.width, strokeDasharray: s.dash } : { strokeWidth: s.width },
      markerEnd: { type: "arrowclosed", width: 14, height: 14, color: e.conflict ? "var(--bad)" : s.ink },
      focusable: false,
      selectable: false,
      data: { strength: e.strength, kind: e.kind, method: e.method, conflict: e.conflict },
    };
  });
  return { nodes: [...lanes, ...events], edges };
}
