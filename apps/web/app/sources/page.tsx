"use client";

import { Suspense, useId, useState } from "react";
import { ApiError, call, proj, useGet, useSubject } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import type { Key } from "@/lib/dict";
import { attestBody, gapActions, gapReview, revisionApprovable, selfReview, type GapReview } from "@/lib/review";
import type { Tone } from "@/lib/status";
import { ProjectPage } from "@/components/ProjectPage";
import { ConfirmAction, DecisionAction, Empty, Id, JobButton, Load, Section, StateBadge } from "@/components/ui";

interface Source {
  id: string;
  spec: { sourceId: string; adapter: string; scope?: Record<string, unknown> };
  state: string;
  approved: boolean;
  approved_by?: string;
  completeness: string;
  watermark?: string;
  last_error?: string;
  revoked: boolean;
}
interface Gap {
  id: string;
  source: string;
  partition: string;
  from: string;
  to: string;
  reason: string;
  resolved: boolean;
  kind?: string;
  detected_at?: string;
  closed_at?: string;
  attestation?: { requested_by: string; requested_at: string; evidence: string; note?: string; loss_from: string; loss_to?: string; approved_by?: string; approved_at?: string } | null;
}
interface Revision {
  id: string;
  revision: number;
  spec: { schemaVersion?: string };
  changes: string[] | null;
  status: string;
  reason?: string;
  created_by: string;
  created_at: string;
  approved_by?: string;
}

const GAP_STATE: Record<GapReview, { tone: Tone; glyph: string }> = {
  open: { tone: "gap", glyph: "▨" },
  attestation_requested: { tone: "wait", glyph: "◷" },
  accepted_loss: { tone: "warn", glyph: "◆" },
  closed: { tone: "ok", glyph: "●" },
};
interface Q {
  id: string;
  index: number;
  reason: string;
  field?: string;
  raw_digest: string;
}

function Quarantine({ p, id }: { p: string; id: string }) {
  const { t } = useI18n();
  const q = useGet<{ items: Q[] }>(proj(p, "sources", id, "quarantine"));
  return (
    <Load q={q}>
      {(d) =>
        d.items.length === 0 ? (
          <p className="dim">{t("empty")}</p>
        ) : (
          <table className="table">
            <thead>
              <tr>
                <th scope="col">#</th>
                <th scope="col">{t("reason")}</th>
                <th scope="col">{t("evidence")}</th>
              </tr>
            </thead>
            <tbody>
              {d.items.map((r) => (
                <tr key={r.id}>
                  <td className="num">{r.index}</td>
                  <td>
                    {r.reason}
                    {r.field ? (
                      <>
                        {" "}
                        <code className="mono">{r.field}</code>
                      </>
                    ) : null}
                  </td>
                  <td>
                    <Id v={r.raw_digest} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )
      }
    </Load>
  );
}

/** Proposed and past spec revisions of one source; a proposed one is approved by a second member. */
function Revisions({ p, id, me, onApplied }: { p: string; id: string; me?: string; onApplied: () => void }) {
  const { t, lang } = useI18n();
  const q = useGet<{ items: Revision[] }>(proj(p, "sources", id, "revisions"));
  return (
    <Load q={q}>
      {(d) =>
        d.items.length === 0 ? (
          <p className="dim">{t("noRevisions")}</p>
        ) : (
          <table className="table">
            <caption className="sr-only">{t("specRevisions")}</caption>
            <thead>
              <tr>
                <th scope="col">{t("revision")}</th>
                <th scope="col">{t("state")}</th>
                <th scope="col">{t("changes")}</th>
                <th scope="col">{t("author")}</th>
                <th scope="col">{t("actions")}</th>
              </tr>
            </thead>
            <tbody>
              {d.items.map((r) => (
                <tr key={r.id}>
                  <td className="num">{r.revision}</td>
                  <td>
                    <code className="mono">{r.status}</code>
                    {r.approved_by ? <div className="dim">{r.approved_by}</div> : null}
                  </td>
                  <td>
                    {r.spec.schemaVersion ? (
                      <div>
                        {t("schemaVersion")}: <code className="mono">{r.spec.schemaVersion}</code>
                      </div>
                    ) : null}
                    <ul className="reflist">
                      {(r.changes ?? []).map((c) => (
                        <li key={c}>
                          <code className="mono">{c}</code>
                        </li>
                      ))}
                    </ul>
                    {r.reason ? <div className="dim">{r.reason}</div> : null}
                  </td>
                  <td>
                    <code className="mono">{r.created_by}</code>
                    <div className="dim">{fmtTime(r.created_at, lang)}</div>
                  </td>
                  <td>
                    {revisionApprovable(r) ? (
                      <ConfirmAction
                        label={t("approveRevision")}
                        explain={
                          <>
                            <p>{t("approveRevisionHelp")}</p>
                            {selfReview(me, r.created_by) ? <p className="note note-warn">{t("selfReviewHint")}</p> : null}
                          </>
                        }
                        run={async () => {
                          await call("POST", proj(p, "sources", id, "revisions", r.id, "approve"));
                          q.reload();
                          onApplied();
                        }}
                      />
                    ) : null}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )
      }
    </Load>
  );
}

function RevisionsToggle({ p, id, me, open, onToggle, onApplied }: { p: string; id: string; me?: string; open: boolean; onToggle: () => void; onApplied: () => void }) {
  const { t } = useI18n();
  const q = useGet<{ items: Revision[] }>(proj(p, "sources", id, "revisions"));
  const pending = (q.data?.items ?? []).filter(revisionApprovable).length;
  return (
    <>
      <button type="button" className="btn btn-link" aria-expanded={open} onClick={onToggle}>
        {t("specRevisions")}
        {pending ? ` (${pending})` : ""}
      </button>
      {open ? <Revisions p={p} id={id} me={me} onApplied={onApplied} /> : null}
    </>
  );
}

/** Asks for a four-eyes accepted-loss decision on a gap that cannot be re-read. */
function RequestAttestation({ p, g, onDone }: { p: string; g: Gap; onDone: () => void }) {
  const { t } = useI18n();
  const id = useId();
  const [evidence, setEvidence] = useState("");
  const [lossFrom, setLossFrom] = useState("");
  const [lossTo, setLossTo] = useState("");
  const [note, setNote] = useState("");
  return (
    <ConfirmAction
      label={t("requestAttestation")}
      explain={<p>{t("requestAttestationHelp")}</p>}
      run={async () => {
        const { body, errors } = attestBody({ evidence, note, lossFrom, lossTo });
        if (!body) throw new ApiError(0, "INVALID_INPUT", t("invalidFields"), "", Object.fromEntries(errors.map((f) => [f, t("invalidFields")])));
        await call("POST", proj(p, "gaps", g.id, "attest"), body);
        setEvidence("");
        setNote("");
        onDone();
      }}
    >
      <div className="field field-wide">
        <label htmlFor={`${id}-ev`}>{t("attestEvidence")}</label>
        <textarea id={`${id}-ev`} rows={3} required value={evidence} onChange={(e) => setEvidence(e.target.value)} />
      </div>
      <div className="field field-wide">
        <label htmlFor={`${id}-from`}>{t("lossFrom")}</label>
        <input id={`${id}-from`} className="mono" required placeholder="2026-12-19T00:00:00Z" value={lossFrom} onChange={(e) => setLossFrom(e.target.value)} />
      </div>
      <div className="field field-wide">
        <label htmlFor={`${id}-to`}>{t("lossTo")}</label>
        <input id={`${id}-to`} className="mono" placeholder="2026-12-19T12:00:00Z" value={lossTo} onChange={(e) => setLossTo(e.target.value)} />
      </div>
      <div className="field field-wide">
        <label htmlFor={`${id}-note`}>{t("note")}</label>
        <textarea id={`${id}-note`} rows={2} value={note} onChange={(e) => setNote(e.target.value)} />
      </div>
    </ConfirmAction>
  );
}

function GapRow({ p, g, me, onChange }: { p: string; g: Gap; me?: string; onChange: () => void }) {
  const { t, lang } = useI18n();
  const st = gapReview(g);
  const can = gapActions(g);
  const a = g.attestation;
  return (
    <tr>
      <td>
        <span className="status tone-gap">
          <span className="glyph" aria-hidden="true">
            ▨
          </span>
          {g.source}
        </span>
      </td>
      <td>
        <code className="mono">{g.partition}</code>
      </td>
      <td>
        <code className="mono">
          {g.from} … {g.to}
        </code>
      </td>
      <td>{g.reason}</td>
      <td>
        <StateBadge {...GAP_STATE[st]} text={t(`gap_${st}` as Key)} />
        {a ? (
          <div className="dim">
            {t("requestedBy")} <code className="mono">{a.requested_by}</code> · {fmtTime(a.loss_from, lang)} … {a.loss_to ? fmtTime(a.loss_to, lang) : "∞"}
            <div>{a.evidence}</div>
          </div>
        ) : null}
      </td>
      <td>
        <div className="row">
          {can.approve && a ? (
            <DecisionAction
              label={t("approveAttestation")}
              commentLabel={t("note")}
              explain={
                <>
                  <p>{t("approveAttestationHelp")}</p>
                  <p>
                    {t("evidence")}: {a.evidence}
                  </p>
                </>
              }
              hint={selfReview(me, a.requested_by) ? t("selfReviewHint") : undefined}
              run={async (note) => {
                await call("POST", proj(p, "gaps", g.id, "attest", "approve"), { note });
                onChange();
              }}
            />
          ) : null}
          {can.request && !a ? <RequestAttestation p={p} g={g} onDone={onChange} /> : null}
          {can.close ? (
            <ConfirmAction
              label={t("closeGap")}
              explain={<p>{t("closeGapHelp")}</p>}
              run={async () => {
                await call("POST", proj(p, "gaps", g.id, "resolve"), { note: "" });
                onChange();
              }}
            />
          ) : null}
        </div>
      </td>
    </tr>
  );
}

function Sources({ p }: { p: string }) {
  const { t, lang } = useI18n();
  const q = useGet<{ items: Source[] }>(proj(p, "sources"));
  const gaps = useGet<{ items: Gap[] }>(proj(p, "gaps"));
  const [open, setOpen] = useState<string | null>(null);
  const [revOpen, setRevOpen] = useState<string | null>(null);
  const me = useSubject();
  return (
    <>
      <div className="page-head">
        <h1>{t("sources")}</h1>
      </div>
      <Load q={q}>
        {(d) =>
          d.items.length === 0 ? (
            <Empty>{t("empty")}</Empty>
          ) : (
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col">{t("sources")}</th>
                    <th scope="col">{t("adapter")}</th>
                    <th scope="col">{t("state")}</th>
                    <th scope="col">{t("completeness")}</th>
                    <th scope="col">{t("watermark")}</th>
                    <th scope="col">{t("actions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.items.map((s) => (
                    <tr key={s.id}>
                      <td>
                        <strong>{s.spec.sourceId}</strong>
                        <div>
                          <Id v={s.id} />
                        </div>
                        {s.last_error ? (
                          <div className="tone-bad">
                            {t("lastError")}: {s.last_error}
                          </div>
                        ) : null}
                      </td>
                      <td>
                        <code className="mono">{s.spec.adapter}</code>
                      </td>
                      <td>
                        <code className="mono">{s.revoked ? "REVOKED" : s.state}</code>
                        <div className="dim">{s.approved ? `${t("approved")} (${s.approved_by})` : t("notApproved")}</div>
                      </td>
                      <td>
                        <code className="mono">{s.completeness}</code>
                      </td>
                      <td>{fmtTime(s.watermark, lang)}</td>
                      <td>
                        <div className="row">
                          {!s.approved ? (
                            <ConfirmAction
                              label={t("approveSource")}
                              explain={
                                <>
                                  <p>{t("approveSourceHelp")}</p>
                                  <pre className="mono">{JSON.stringify(s.spec.scope ?? {}, null, 2)}</pre>
                                </>
                              }
                              run={async () => {
                                await call("POST", proj(p, "sources", s.id, "approve"));
                                q.reload();
                              }}
                            />
                          ) : (
                            <JobButton label={t("pullSnapshot")} path={proj(p, "sources", s.id, "snapshot")} onDone={() => q.reload()} />
                          )}
                          <button type="button" className="btn btn-link" aria-expanded={open === s.id} onClick={() => setOpen(open === s.id ? null : s.id)}>
                            {t("quarantine")}
                          </button>
                        </div>
                        {open === s.id ? <Quarantine p={p} id={s.id} /> : null}
                        <RevisionsToggle
                          p={p}
                          id={s.id}
                          me={me}
                          open={revOpen === s.id}
                          onToggle={() => setRevOpen(revOpen === s.id ? null : s.id)}
                          onApplied={() => q.reload()}
                        />
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )
        }
      </Load>
      <Section title={t("gaps")} id="gaps">
        <Load q={gaps}>
          {(d) => {
            const live = d.items.filter((g) => !g.resolved);
            const accepted = d.items.filter((g) => gapReview(g) === "accepted_loss");
            return (
              <>
                {live.length === 0 ? (
                  <p className="dim">{t("noGaps")}</p>
                ) : (
                  <div className="table-wrap">
                    <table className="table">
                      <thead>
                        <tr>
                          <th scope="col">{t("sources")}</th>
                          <th scope="col">{t("partition")}</th>
                          <th scope="col">{t("fromTo")}</th>
                          <th scope="col">{t("reason")}</th>
                          <th scope="col">{t("acceptedLoss")}</th>
                          <th scope="col">{t("actions")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {live.map((g) => (
                          <GapRow key={g.id} p={p} g={g} me={me} onChange={() => gaps.reload()} />
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
                {accepted.length ? (
                  <div className="table-wrap section">
                    <table className="table">
                      <caption>{t("acceptedLosses")}</caption>
                      <thead>
                        <tr>
                          <th scope="col">{t("sources")}</th>
                          <th scope="col">{t("acceptedLoss")}</th>
                          <th scope="col">{t("evidence")}</th>
                          <th scope="col">{t("approved")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {accepted.map((g) => (
                          <tr key={g.id}>
                            <td>
                              {g.source} <code className="mono">{g.partition}</code>
                            </td>
                            <td>
                              <StateBadge {...GAP_STATE.accepted_loss} text={t("gap_accepted_loss")} />
                              <div className="dim">
                                {fmtTime(g.attestation?.loss_from, lang)} … {g.attestation?.loss_to ? fmtTime(g.attestation.loss_to, lang) : "∞"}
                              </div>
                            </td>
                            <td>{g.attestation?.evidence}</td>
                            <td>
                              <code className="mono">{g.attestation?.approved_by}</code>
                              <div className="dim">
                                {t("requestedBy")} <code className="mono">{g.attestation?.requested_by}</code>
                              </div>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                    <p className="help">{t("acceptedLossesHelp")}</p>
                  </div>
                ) : null}
              </>
            );
          }}
        </Load>
      </Section>
    </>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("sources")}>{(p) => <Sources p={p} />}</ProjectPage>
    </Suspense>
  );
}
