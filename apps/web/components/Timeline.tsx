"use client";

import { useMemo, useState } from "react";
import { layout, type GraphEdge, type GraphNode, type Strength, type TimelineNode } from "@/lib/timeline";
import { fmtTime, useI18n } from "@/lib/i18n";

const STYLE: Record<Strength, { dash?: string; width: number; cls: string }> = {
  causal: { width: 2.25, cls: "e-causal" },
  sequence: { width: 1.25, cls: "e-sequence" },
  hypothesis: { dash: "2 4", width: 1.5, cls: "e-hypothesis" },
  temporal: { dash: "6 5", width: 1, cls: "e-temporal" },
};

/**
 * The case timeline: one lane per source, columns are causal layers. Line style encodes what
 * an edge proves (solid = causation, dashed = only "before"), so nothing depends on colour.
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
  const hi = new Set(highlight);
  const div = new Set(divergence);
  const related = (id: string) => focus !== null && L.edges.some((e) => (e.src === focus && e.dst === id) || (e.dst === focus && e.src === id));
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
      <div className="timeline-scroll" tabIndex={0} aria-label={t("timeline")}>
        <svg width={L.width} height={L.height} role="img" aria-labelledby="tl-title" className="timeline-svg">
          <title id="tl-title">{t("timeline")}</title>
          <defs>
            {(["causal", "sequence", "hypothesis", "temporal"] as Strength[]).map((s) => (
              <marker key={s} id={`arr-${s}`} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
                <path d="M0,0 L10,5 L0,10 z" className={`m-${s}`} />
              </marker>
            ))}
          </defs>
          {L.lanes.map((l, i) => (
            <g key={l.source}>
              <rect x={0} y={l.y - 46} width={L.width} height={92} className={i % 2 ? "lane lane-alt" : "lane"} />
              <text x={16} y={l.y + 5} className="lane-label">
                {l.source}
              </text>
            </g>
          ))}
          {L.edges.map((e) => {
            const s = STYLE[e.strength];
            const dim = focus !== null && e.src !== focus && e.dst !== focus;
            const sameLane = e.y1 === e.y2;
            const mx = (e.x1 + e.x2) / 2;
            const d = sameLane
              ? `M${e.x1 + 14},${e.y1 - 10} Q${mx},${e.y1 - 40} ${e.x2 - 14},${e.y2 - 10}`
              : `M${e.x1 + 12},${e.y1} C${mx},${e.y1} ${mx},${e.y2} ${e.x2 - 14},${e.y2}`;
            return (
              <path
                key={`${e.src}-${e.dst}`}
                d={d}
                className={`edge ${s.cls}${dim ? " is-dim" : ""}${e.conflict ? " e-conflict" : ""}`}
                strokeWidth={s.width}
                strokeDasharray={s.dash}
                markerEnd={`url(#arr-${e.strength})`}
              >
                <title>{`${e.kind}${e.method ? ": " + e.method : ""}`}</title>
              </path>
            );
          })}
          {L.nodes.map((n) => {
            const isHi = hi.has(n.node);
            const isDiv = div.has(n.node);
            const notes = [
              n.missing ? t("legendMissing") : null,
              isDiv ? t("legendDivergence") : null,
              n.unordered ? t("unorderedNode") : null,
              ...n.flags,
            ].filter((x): x is string => !!x);
            const dim = focus !== null && focus !== n.node && !related(n.node);
            return (
              <g
                key={n.node}
                transform={`translate(${n.x},${n.y})`}
                className={`tnode${n.missing ? " is-missing" : ""}${isHi ? " is-hi" : ""}${isDiv ? " is-divergence" : ""}${n.unordered ? " is-unordered" : ""}${n.flags.length ? " is-flagged" : ""}${dim ? " is-dim" : ""}`}
                tabIndex={0}
                role="button"
                aria-pressed={focus === n.node}
                aria-label={[n.label ?? n.node, ...notes].join(", ")}
                onClick={() => setFocus(focus === n.node ? null : n.node)}
                onKeyDown={(ev) => {
                  if (ev.key === "Enter" || ev.key === " ") {
                    ev.preventDefault();
                    setFocus(focus === n.node ? null : n.node);
                  }
                  if (ev.key === "Escape") setFocus(null);
                }}
              >
                {isDiv ? <rect x={-17} y={-17} width={34} height={34} rx={n.missing ? 4 : 17} className="tnode-divergence" /> : null}
                <rect x={-12} y={-12} width={24} height={24} rx={n.missing ? 2 : 12} className="tnode-mark" />
                <text y={30} textAnchor="middle" className="tnode-label">
                  {(n.label ?? n.node).replace(`${n.source} `, "")}
                </text>
                <title>{[n.node, fmtTime(n.time, lang), ...notes].join("\n")}</title>
              </g>
            );
          })}
        </svg>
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
                <line x1="2" y1="6" x2="42" y2="6" className={`edge ${STYLE[k].cls}`} strokeWidth={STYLE[k].width} strokeDasharray={STYLE[k].dash} />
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
                  {div.has(n.node) ? <span className="nv"> {t("legendDivergence")}</span> : null}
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
