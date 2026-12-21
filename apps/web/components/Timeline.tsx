"use client";

import { useMemo, useState } from "react";
import { Controls, Handle, Position, ReactFlow, type Edge, type Node, type NodeProps, type NodeTypes } from "@xyflow/react";
import "@xyflow/react/dist/base.css";
import { layout, type GraphEdge, type GraphNode, type Strength, type TimelineNode } from "@/lib/timeline";
import { EDGE_STYLE, toFlow, type EventData, type LaneData } from "@/lib/flow";
import { fmtTime, useI18n } from "@/lib/i18n";

type EventFlowNode = Node<EventData & { onToggle: () => void; onClear: () => void; ariaLabel: string; title: string }, "event">;
type LaneFlowNode = Node<LaneData, "lane">;

function EventMark({ data }: NodeProps<EventFlowNode>) {
  return (
    <>
      <Handle type="target" position={Position.Left} isConnectable={false} className="tnode-handle" />
      <button
        type="button"
        className={`tnode${data.missing ? " is-missing" : ""}${data.evidence ? " is-hi" : ""}${data.divergence ? " is-divergence" : ""}${data.unordered ? " is-unordered" : ""}${data.flags.length ? " is-flagged" : ""}${data.dim ? " is-dim" : ""}`}
        aria-pressed={data.pressed}
        aria-label={data.ariaLabel}
        title={data.title}
        onClick={data.onToggle}
        onKeyDown={(ev) => {
          if (ev.key === "Escape") data.onClear();
        }}
      >
        {data.divergence ? <span className="tnode-divergence" aria-hidden="true" /> : null}
        <span className="tnode-mark" aria-hidden="true" />
        <span className="tnode-label" aria-hidden="true">
          {data.short}
        </span>
      </button>
      <Handle type="source" position={Position.Right} isConnectable={false} className="tnode-handle" />
    </>
  );
}

function Lane({ data }: NodeProps<LaneFlowNode>) {
  return (
    <div className={data.alt ? "lane lane-alt" : "lane"}>
      <span className="lane-label">{data.label}</span>
    </div>
  );
}

const NODE_TYPES: NodeTypes = { event: EventMark, lane: Lane };

/**
 * The case evidence graph: one lane per source, columns are causal layers, drawn with
 * @xyflow/react as a read-only view. Line style encodes what an edge proves (solid =
 * causation, dashed = only "before") and node shape/text encodes evidence and missing
 * events, so nothing depends on colour. Every node is a real button (Tab, Enter/Space to
 * focus its neighbourhood, Escape to clear); the table below carries the same data.
 */
export function Timeline({
  timeline,
  graph,
  highlight = [],
  divergence = [],
}: {
  timeline: TimelineNode[];
  graph: { nodes?: GraphNode[]; edges?: GraphEdge[] };
  highlight?: string[];
  /** Nodes of the divergence point (the point, plus candidates it cannot be ordered against). */
  divergence?: string[];
}) {
  const { t, lang } = useI18n();
  const [focus, setFocus] = useState<string | null>(null);
  const L = useMemo(() => layout(timeline, graph), [timeline, graph]);
  const flow = useMemo(() => {
    const f = toFlow(L, { highlight, focus, divergence });
    const nodes = f.nodes.map((n) =>
      n.type === "event"
        ? {
            ...n,
            data: {
              ...n.data,
              ariaLabel: [
                n.data.label,
                n.data.source,
                n.data.evidence ? t("legendEvidence") : "",
                n.data.missing ? t("legendMissing") : "",
                n.data.divergence ? t("legendDivergence") : "",
                n.data.unordered ? t("unorderedNode") : "",
                ...n.data.flags,
              ]
                .filter(Boolean)
                .join(", "),
              title: [n.id, fmtTime(n.data.time, lang), n.data.divergence ? t("legendDivergence") : "", n.data.unordered ? t("unorderedNode") : "", ...n.data.flags].filter(Boolean).join("\n"),
              onToggle: () => setFocus((cur) => (cur === n.id ? null : n.id)),
              onClear: () => setFocus(null),
            },
          }
        : n,
    );
    return { nodes: nodes as unknown as Node[], edges: f.edges as unknown as Edge[] };
    // highlight is a fresh array on every render of the parent; compare its contents.
  }, [L, focus, highlight.join("|"), divergence.join("|"), t, lang]);
  const legend: [Strength | "missing" | "evidence" | "divergence", string][] = [
    ["evidence", t("legendEvidence")],
    ["divergence", t("legendDivergence")],
    ["causal", t("legendCausal")],
    ["sequence", t("legendSequence")],
    ["hypothesis", t("legendHypothesis")],
    ["temporal", t("legendTemporal")],
    ["missing", t("legendMissing")],
  ];
  return (
    <figure className="timeline">
      <figcaption className="dim">{t("timelineHelp")}</figcaption>
      <div className="timeline-flow" role="group" aria-label={t("timeline")} style={{ height: L.height + 48 }}>
        <ReactFlow
          nodes={flow.nodes}
          edges={flow.edges}
          nodeTypes={NODE_TYPES}
          nodesDraggable={false}
          nodesConnectable={false}
          nodesFocusable={false}
          edgesFocusable={false}
          elementsSelectable={false}
          disableKeyboardA11y
          zoomOnScroll={false}
          zoomOnDoubleClick={false}
          preventScrolling={false}
          panOnDrag
          minZoom={0.4}
          maxZoom={1.5}
          defaultViewport={{ x: 0, y: 0, zoom: 1 }}
          ariaLabelConfig={{
            "controls.ariaLabel": t("graphControls"),
            "controls.zoomIn.ariaLabel": t("zoomIn"),
            "controls.zoomOut.ariaLabel": t("zoomOut"),
            "controls.fitView.ariaLabel": t("fitView"),
          }}
        >
          <Controls showInteractive={false} position="top-right" />
        </ReactFlow>
      </div>
      <ul className="legend">
        {legend.map(([k, label]) => (
          <li key={k}>
            <svg width="44" height="12" aria-hidden="true">
              {k === "evidence" ? (
                <circle cx="21" cy="6" r="5" className="legend-evidence" />
              ) : k === "divergence" ? (
                <circle cx="21" cy="6" r="5" className="legend-divergence" />
              ) : k === "missing" ? (
                <rect x="16" y="1" width="10" height="10" rx="1" className="legend-missing" />
              ) : (
                <line x1="2" y1="6" x2="42" y2="6" className={`edge ${EDGE_STYLE[k].cls}`} strokeWidth={EDGE_STYLE[k].width} strokeDasharray={EDGE_STYLE[k].dash} />
              )}
            </svg>
            {label}
          </li>
        ))}
      </ul>
      <details className="timeline-table">
        <summary>{t("showAsTable")}</summary>
        <table className="table">
          <thead>
            <tr>
              <th scope="col">#</th>
              <th scope="col">{t("sources")}</th>
              <th scope="col">{t("events")}</th>
              <th scope="col">{t("time")}</th>
              <th scope="col">{t("predecessors")}</th>
            </tr>
          </thead>
          <tbody>
            {L.nodes.map((n) => (
              <tr key={n.node}>
                <td className="num">{n.unordered ? "—" : n.layer}</td>
                <td>{n.source}</td>
                <td>
                  <code className="mono">{n.node}</code>
                  {n.missing ? <span className="nv"> {t("legendMissing")}</span> : null}
                  {divergence.includes(n.node) ? <span className="nv"> {t("legendDivergence")}</span> : null}
                  {n.unordered ? <span className="nv"> {t("unorderedNode")}</span> : null}
                  {n.flags.map((f) => (
                    <span key={f} className="nv">
                      {" "}
                      {f}
                    </span>
                  ))}
                </td>
                <td>
                  {fmtTime(n.time, lang)}
                  {n.uncertainty_ms ? <span className="dim"> ±{n.uncertainty_ms} ms</span> : null}
                </td>
                <td>
                  {L.edges
                    .filter((e) => e.dst === n.node)
                    .map((e) => (
                      <div key={e.src}>
                        <code className="mono">{e.src}</code> <span className="dim">({e.kind})</span>
                      </div>
                    ))}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </details>
    </figure>
  );
}
