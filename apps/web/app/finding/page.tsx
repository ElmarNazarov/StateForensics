"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { Suspense, useState } from "react";
import { ApiError, call, proj, useGet, useInvalidate } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { findingExportable, meta, typedValue } from "@/lib/status";
import type { GraphEdge, GraphNode, TimelineNode } from "@/lib/timeline";
import { divergenceNodes, linkedRows, type Divergence, type LinkedImpact } from "@/lib/evidence";
import type { Key } from "@/lib/dict";
import { ProjectPage, qs } from "@/components/ProjectPage";
import { Timeline } from "@/components/Timeline";
import { Empty, ErrorNote, Id, KV, Load, Section, Status } from "@/components/ui";
import type { FindingRec } from "@/lib/types";

interface Hyp {
  id: string;
  kind: string;
  statement: string;
  evidence_class: string;
  origin: string;
  supporting_refs: string[];
  conflicting_refs?: string[];
  missing_evidence: string[];
  next_observations?: string[];
  intervention_candidates?: string[];
}
interface HypDoc {
  hypotheses: Hyp[];
  impact?: {
    affected_count: number;
    uncertain_count: number;
    complete: boolean;
    statement: string;
    incomplete_sources: string[];
    linked?: LinkedImpact;
  };
  rejected_ai?: { reason?: string; statement?: string }[];
  divergence?: Divergence | null;
}

function DivergencePoint({ d }: { d: Divergence }) {
  const { t, lang } = useI18n();
  return (
    <div className="section divergence-point">
      <h3>{t("divergencePoint")}</h3>
      <p className="row">
        <code className="mono">{d.kind}</code>
        {d.node ? <code className="mono">{d.node}</code> : null}
        {d.time ? <span className="dim">{fmtTime(d.time, lang)}</span> : null}
      </p>
      {d.statement ? <p className="statement">{d.statement}</p> : null}
      {d.order === "incomparable" && d.incomparable_with?.length ? (
        <p className="nv">
          {t("divergenceIncomparable")}: {d.incomparable_with.join(", ")}
        </p>
      ) : null}
      {d.comparable_cutoff ? (
        <p className="dim">
          {t("comparableCutoff")}: {fmtTime(d.comparable_cutoff, lang)}
        </p>
      ) : null}
      {d.outside_window?.length ? (
        <p className="dim">
          {t("outsideWindow")}: {d.outside_window.join(", ")}
        </p>
      ) : null}
      {d.next_observations?.length ? (
        <>
          <h4 className="dim">{t("nextObservations")}</h4>
          <ul className="reflist">
            {d.next_observations.map((r) => (
              <li key={r}>{r}</li>
            ))}
          </ul>
        </>
      ) : null}
    </div>
  );
}

function Linked({ l }: { l: LinkedImpact }) {
  const { t } = useI18n();
  return (
    <div className="linked-impact">
      <h4 className="dim">{t("linkedImpact")}</h4>
      <ul className="row">
        {linkedRows(l).map((r) => (
          <li key={r.status}>
            {r.atLeast ? `${t("atLeast")} ` : ""}
            <strong>{r.count}</strong> {t(`linked_${r.status}` as Key)}
          </li>
        ))}
      </ul>
      <p>{l.statement}</p>
    </div>
  );
}

function Investigation({ p, id, highlight }: { p: string; id: string; highlight: string[] }) {
  const { t } = useI18n();
  const tl = useGet<TimelineNode[]>(proj(p, "findings", id, "timeline"));
  const graph = useGet<{ nodes: GraphNode[]; edges: GraphEdge[]; digest: string }>(proj(p, "findings", id, "graph"));
  const hyp = useGet<HypDoc>(proj(p, "findings", id, "hypotheses"));
  if (tl.error?.code === "NOT_FOUND") return <Empty>{t("notInvestigated")}</Empty>;
  const divergence = divergenceNodes(hyp.data?.divergence);
  return (
    <>
      <Section title={t("timeline")} id="timeline" aside={graph.data ? <Id v={graph.data.digest} /> : undefined}>
        <Load q={tl}>{(nodes) => <Load q={graph}>{(g) => <Timeline timeline={nodes} graph={g} highlight={highlight} divergence={divergence} />}</Load>}</Load>
      </Section>
      <Section title={t("hypotheses")} id="hyp">
        <Load q={hyp}>
          {(h) => (
            <>
              {h.divergence ? <DivergencePoint d={h.divergence} /> : null}
              {h.hypotheses.length === 0 ? (
                <Empty>{t("noHypotheses")}</Empty>
              ) : (
                <ol className="hyp">
                  {h.hypotheses.map((x, i) => (
                    <li key={x.id} className={`rank-${i}`}>
                      <div className="row">
                        <Status kind="evidence" value={x.evidence_class} />
                        <h3>{x.kind}</h3>
                        <span className="dim">{x.origin}</span>
                      </div>
                      <p className="statement">{x.statement}</p>
                      <div className="cols">
                        <div>
                          <h4 className="dim">{t("supportingRefs")}</h4>
                          <ul className="reflist">
                            {x.supporting_refs.map((r) => (
                              <li key={r}>
                                <code className="mono">{r}</code>
                              </li>
                            ))}
                          </ul>
                        </div>
                        {x.missing_evidence.length ? (
                          <div>
                            <h4 className="dim">{t("missingEvidence")}</h4>
                            <ul className="reflist">
                              {x.missing_evidence.map((r) => (
                                <li key={r}>{r}</li>
                              ))}
                            </ul>
                          </div>
                        ) : null}
                        {x.next_observations?.length ? (
                          <div>
                            <h4 className="dim">{t("nextObservations")}</h4>
                            <ul className="reflist">
                              {x.next_observations.map((r) => (
                                <li key={r}>{r}</li>
                              ))}
                            </ul>
                          </div>
                        ) : null}
                      </div>
                    </li>
                  ))}
                </ol>
              )}
              {h.impact ? (
                <div className="section">
                  <h3>{t("impact")}</h3>
                  <p>
                    {h.impact.statement}
                    {!h.impact.complete ? (
                      <span className="nv">
                        {t("incompleteSources")}: {h.impact.incomplete_sources.join(", ")}
                      </span>
                    ) : null}
                  </p>
                  {h.impact.linked ? <Linked l={h.impact.linked} /> : null}
                </div>
              ) : null}
              {h.rejected_ai?.length ? (
                <details>
                  <summary>
                    {t("rejectedAI")} ({h.rejected_ai.length})
                  </summary>
                  <ul>
                    {h.rejected_ai.map((r, i) => (
                      <li key={i}>
                        {r.statement} <span className="dim">{r.reason}</span>
                      </li>
                    ))}
                  </ul>
                </details>
              ) : null}
            </>
          )}
        </Load>
      </Section>
    </>
  );
}

function Case({ p, id }: { p: string; id: string }) {
  const { t, lang } = useI18n();
  const router = useRouter();
  const q = useGet<FindingRec>(proj(p, "findings", id));
  const project = useGet<{ ai_enabled: boolean }>(proj(p));
  const invalidate = useInvalidate();
  const [err, setErr] = useState<ApiError | null>(null);
  const [busy, setBusy] = useState(false);
  const act = async (fn: () => Promise<void>) => {
    setBusy(true);
    setErr(null);
    try {
      await fn();
    } catch (x) {
      setErr(x instanceof ApiError ? x : new ApiError(0, "NETWORK", String(x)));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Load q={q}>
      {(f) => {
        const m = meta("category", f.category);
        const highlight = (f.finding.evidence ?? []).map((e) => `ev:${e.source}:${e.event_id}`);
        return (
          <>
            <p>
              <Link href={`/findings?${qs(p)}`}>{t("backToFindings")}</Link>
            </p>
            <div className="page-head">
              <div className="row">
                <Status kind="category" value={f.category} />
                <span className="dim">
                  {f.severity} · r{f.revision}
                </span>
              </div>
              <h1 className="mono" style={{ fontSize: "var(--t-xl)", marginTop: 10 }}>
                {f.logical_id}
              </h1>
              <p>{f.finding.reason}</p>
            </div>
            {!m.verdict ? <p className="note note-warn">{t("notVerdictHelp")}</p> : null}
            <div className="divergence">
              <div>
                <div className="side">
                  {t("expected")} · {t("authority")}: <strong>{f.finding.authority ?? "—"}</strong>
                </div>
                <div className="val">{typedValue(f.finding.expected)}</div>
              </div>
              <div className={f.category === "CONFIRMED_MISMATCH" ? "is-off" : ""}>
                <div className="side">
                  {t("actual")} · <code className="mono">{f.rule_id}</code>
                </div>
                <div className="val">{typedValue(f.finding.actual)}</div>
              </div>
            </div>
            <KV
              rows={[
                [t("rule"), <code className="mono">{`${f.rule_id}@${f.rule_version}`}</code>],
                [t("cutoff"), fmtTime(f.finding.cutoff, lang)],
                [t("reconciliations"), <Id v={f.reconciliation_id} keep={16} />],
                [t("finding"), <Id v={f.id} keep={20} />],
              ]}
            />
            {(f.finding.unknowns ?? []).length ? (
              <Section title={t("unknowns")} id="unk">
                <ul>
                  {f.finding.unknowns!.map((u, i) => (
                    <li key={i}>
                      <code className="mono">{u.kind}</code> {u.source} {u.field} <span className="dim">{u.detail}</span>
                    </li>
                  ))}
                </ul>
              </Section>
            ) : null}
            <Section title={t("evidence")} id="ev">
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th scope="col">{t("sources")}</th>
                      <th scope="col">Event</th>
                      <th scope="col">Partition / offset</th>
                      <th scope="col">Digest</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(f.finding.evidence ?? []).map((e) => (
                      <tr key={e.digest}>
                        <td>{e.source}</td>
                        <td>
                          <code className="mono">{e.event_id}</code>
                        </td>
                        <td>
                          <code className="mono">
                            {e.partition} @ {e.offset}
                          </code>
                        </td>
                        <td>
                          <Id v={e.digest} />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </Section>
            <Section title={t("actions")} id="act">
              <div className="row">
                <button type="button" className="btn btn-quiet" disabled={busy} onClick={() => act(async () => {
                  await call("POST", proj(p, "findings", id, "investigate"), { use_ai: false });
                  await invalidate(proj(p, "findings", id));
                })}>
                  {t("investigate")}
                </button>
                {project.data?.ai_enabled ? (
                  <button type="button" className="btn btn-quiet" disabled={busy} title={t("aiNote")} onClick={() => act(async () => {
                    await call("POST", proj(p, "findings", id, "investigate"), { use_ai: true });
                    await invalidate(proj(p, "findings", id));
                  })}>
                    {t("investigateAI")}
                  </button>
                ) : null}
                {f.category === "CONFIRMED_MISMATCH" ? (
                  <button type="button" className="btn" disabled={busy} onClick={() => act(async () => {
                    const plan = await call<{ id: string }>("POST", proj(p, "findings", id, "recovery-plans"));
                    router.push(`/plan?${qs(p, { id: plan.id })}`);
                  })}>
                    {t("proposePlan")}
                  </button>
                ) : null}
                {findingExportable(f.category) ? (
                  <button type="button" className="btn btn-quiet" disabled={busy} title={t("approveExportHelp")} onClick={() => act(async () => {
                    await call("POST", proj(p, "findings", id, "approvals"), { decision: "approve", scope: "export" });
                  })}>
                    {t("approveExport")}
                  </button>
                ) : null}
                {findingExportable(f.category) ? (
                  <button type="button" className="btn btn-quiet" disabled={busy} onClick={() => act(async () => {
                    await call("POST", proj(p, "findings", id, "export"));
                  })}>
                    {t("exportBundle")}
                  </button>
                ) : null}
              </div>
              {findingExportable(f.category) ? null : <p className="dim">{t("exportUnavailable")}</p>}
              {err ? <ErrorNote error={err} /> : null}
            </Section>
            <Investigation p={p} id={id} highlight={highlight} />
          </>
        );
      }}
    </Load>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("finding")}>{(p, sp) => <Case p={p} id={sp.get("id") ?? ""} />}</ProjectPage>
    </Suspense>
  );
}
