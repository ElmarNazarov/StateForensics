"use client";

import Link from "next/link";
import { Suspense, useState, type ReactNode } from "react";
import { ApiError, call, proj, useGet, useInvalidate, useSubject } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import type { Key } from "@/lib/dict";
import { runActions, scheduleActions, scheduleBody, scheduleState, selfReview, type ScheduleState } from "@/lib/review";
import type { Tone } from "@/lib/status";
import { ProjectPage, qs } from "@/components/ProjectPage";
import { ConfirmAction, DecisionAction, Empty, ErrorNote, Id, JobButton, KV, Load, Section, StateBadge } from "@/components/ui";
import { Summary, type Rec } from "@/components/Summary";

/**
 * Review of a completed run (accept or reject with a comment; four eyes; final) and resume of a
 * failed or cancelled one (a new run with the same rule set, cutoff and knowledge time).
 */
function RunActions({ p, r, onChange }: { p: string; r: Rec; onChange: () => void }) {
  const { t, lang } = useI18n();
  const me = useSubject();
  const can = runActions(r);
  const decide = (decision: "accept" | "reject") => async (comment: string) => {
    await call("POST", proj(p, "reconciliations", r.id, "review"), { decision, comment: comment.trim() || undefined });
    onChange();
  };
  const hint = selfReview(me, r.created_by) ? t("selfReviewHint") : undefined;
  return (
    <Section title={t("reviewRun")} id="run-review">
      <p className="help">{t("reviewRunHelp")}</p>
      <p role="status">
        {r.review ? (
          <>
            <StateBadge
              tone={r.review === "accepted" ? "ok" : "bad"}
              glyph={r.review === "accepted" ? "✓" : "✕"}
              text={r.review === "accepted" ? t("run_accepted") : t("run_rejected")}
            />{" "}
            <span className="dim">
              {t("reviewedBy")} <code className="mono">{r.reviewed_by}</code> · {fmtTime(r.reviewed_at, lang)}
            </span>
            {r.review_comment ? <span className="dim"> · {r.review_comment}</span> : null}
          </>
        ) : (
          <span className="dim">{t("runNotReviewed")}</span>
        )}
      </p>
      <div className="row">
        {can.review ? (
          <>
            <DecisionAction label={t("acceptRun")} explain={<p>{t("reviewRunHelp")}</p>} hint={hint} run={decide("accept")} />
            <DecisionAction danger label={t("rejectRun")} explain={<p>{t("reviewRunHelp")}</p>} hint={hint} run={decide("reject")} />
          </>
        ) : null}
        {can.resume ? <JobButton label={t("resumeRun")} path={proj(p, "reconciliations", r.id, "resume")} onDone={onChange} /> : null}
      </div>
      {can.resume ? <p className="help">{t("resumeRunHelp")}</p> : null}
    </Section>
  );
}

function Detail({ p, id }: { p: string; id: string }) {
  const { t, lang } = useI18n();
  const q = useGet<Rec>(proj(p, "reconciliations", id));
  // The run list and every run share the key prefix: a resumed run appears in the list too.
  const invalidate = useInvalidate();
  return (
    <Load q={q}>
      {(r) => (
        <>
          <KV
            rows={[
              [t("state"), <code className="mono">{r.state}</code>],
              [t("cutoff"), fmtTime(r.cutoff, lang)],
              [t("finished"), fmtTime(r.finished_at, lang)],
              [t("rule"), <Id v={r.rule_hash} />],
              ["Digest", <Id v={r.digest} />],
              ...(r.resumed_from ? ([[t("resumedFrom"), <Id key="rf" v={r.resumed_from} keep={16} />]] as [string, ReactNode][]) : []),
            ]}
          />
          <RunActions p={p} r={r} onChange={() => void invalidate(proj(p, "reconciliations"))} />
          <div className="section">
            <Summary p={p} rec={r} />
          </div>
          <h3>{t("completeness")}</h3>
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">{t("sources")}</th>
                  <th scope="col">{t("completeness")}</th>
                  <th scope="col">{t("watermark")}</th>
                </tr>
              </thead>
              <tbody>
                {Object.entries(r.completeness ?? {}).map(([s, c]) => (
                  <tr key={s}>
                    <td>{s}</td>
                    <td>
                      <code className={c.status === "complete" || c.status === "watermark" ? "mono" : "mono tone-gap"}>{c.status}</code>
                      {c.note ? <span className="dim"> {c.note}</span> : null}
                    </td>
                    <td>{fmtTime(c.watermark, lang)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {r.error ? <p className="note note-error">{r.error}</p> : null}
        </>
      )}
    </Load>
  );
}

interface Schedule {
  id: string;
  ruleset_id: string;
  interval_seconds: number;
  budget_runs: number;
  runs_used: number;
  approved: boolean;
  approved_by?: string;
  revoked: boolean;
  revoked_by?: string;
  suspended?: boolean;
  suspended_reason?: string;
  next_run: string;
  created_by: string;
  created_at: string;
}
interface RuleSetRef {
  id: string;
  name: string;
  version: number;
  status: string;
}

const SCHEDULE_STATE: Record<ScheduleState, { tone: Tone; glyph: string }> = {
  pending: { tone: "wait", glyph: "◷" },
  approved: { tone: "ok", glyph: "●" },
  suspended: { tone: "warn", glyph: "◆" },
  exhausted: { tone: "neutral", glyph: "○" },
  revoked: { tone: "bad", glyph: "⊘" },
};

/** Recurring reconciliations: create (author), approve (a second person), revoke. */
function Schedules({ p, rulesets }: { p: string; rulesets: RuleSetRef[] }) {
  const { t, lang } = useI18n();
  const me = useSubject();
  const q = useGet<{ items: Schedule[] }>(proj(p, "schedules"));
  const approved = rulesets.filter((r) => r.status === "approved");
  const [ruleset, setRuleset] = useState("");
  const [minutes, setMinutes] = useState("60");
  const [budget, setBudget] = useState("24");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<ApiError | null>(null);
  const name = (id: string) => {
    const r = rulesets.find((x) => x.id === id);
    return r ? `${r.name} v${r.version}` : id;
  };
  return (
    <Section title={t("schedules")} id="schedules">
      <p className="help">{t("schedulesHelp")}</p>
      {approved.length ? (
        <form
          className="row"
          style={{ alignItems: "flex-end" }}
          onSubmit={async (e) => {
            e.preventDefault();
            setErr(null);
            const { body, errors } = scheduleBody(ruleset || approved[0].id, minutes, budget);
            if (!body) {
              setErr(new ApiError(0, "INVALID_INPUT", t("invalidFields"), "", Object.fromEntries(errors.map((f) => [f, t("invalidFields")]))));
              return;
            }
            setBusy(true);
            try {
              await call("POST", proj(p, "schedules"), body);
              q.reload();
            } catch (x) {
              setErr(x instanceof ApiError ? x : new ApiError(0, "NETWORK", String(x)));
            } finally {
              setBusy(false);
            }
          }}
        >
          <div className="field">
            <label htmlFor="sch-rs">{t("ruleSets")}</label>
            <select id="sch-rs" value={ruleset || approved[0].id} onChange={(e) => setRuleset(e.target.value)}>
              {approved.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.name} v{r.version}
                </option>
              ))}
            </select>
          </div>
          <div className="field">
            <label htmlFor="sch-int">{t("intervalMinutes")}</label>
            <input id="sch-int" className="mono" inputMode="numeric" required value={minutes} onChange={(e) => setMinutes(e.target.value)} />
          </div>
          <div className="field">
            <label htmlFor="sch-budget">{t("budget")}</label>
            <input id="sch-budget" className="mono" inputMode="numeric" required value={budget} onChange={(e) => setBudget(e.target.value)} />
          </div>
          <div className="field">
            <button type="submit" className="btn" disabled={busy}>
              {busy ? t("loading") : t("createSchedule")}
            </button>
          </div>
        </form>
      ) : null}
      {err ? <ErrorNote error={err} /> : null}
      <Load q={q}>
        {(d) =>
          d.items.length === 0 ? (
            <Empty>{t("noSchedules")}</Empty>
          ) : (
            <div className="table-wrap">
              <table className="table">
                <caption className="sr-only">{t("schedules")}</caption>
                <thead>
                  <tr>
                    <th scope="col">{t("ruleSets")}</th>
                    <th scope="col">{t("intervalMinutes")}</th>
                    <th scope="col">{t("runsUsed")}</th>
                    <th scope="col">{t("state")}</th>
                    <th scope="col">{t("nextRun")}</th>
                    <th scope="col">{t("author")}</th>
                    <th scope="col">{t("actions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.items.map((s) => {
                    const st = scheduleState(s);
                    const can = scheduleActions(s);
                    return (
                      <tr key={s.id}>
                        <td>
                          {name(s.ruleset_id)}
                          <div>
                            <Id v={s.id} keep={16} />
                          </div>
                        </td>
                        <td className="num">{Math.round(s.interval_seconds / 60)}</td>
                        <td className="num">
                          {s.runs_used} / {s.budget_runs}
                        </td>
                        <td>
                          <StateBadge {...SCHEDULE_STATE[st]} text={t(`sched_${st}` as Key)} />
                          {s.approved_by ? (
                            <div className="dim">
                              {t("approved")}: <code className="mono">{s.approved_by}</code>
                            </div>
                          ) : null}
                          {s.suspended_reason ? <div className="dim">{s.suspended_reason}</div> : null}
                          {s.revoked_by ? (
                            <div className="dim">
                              {t("sched_revoked")}: <code className="mono">{s.revoked_by}</code>
                            </div>
                          ) : null}
                        </td>
                        <td>{st === "approved" ? fmtTime(s.next_run, lang) : "—"}</td>
                        <td>
                          <code className="mono">{s.created_by}</code>
                          <div className="dim">{fmtTime(s.created_at, lang)}</div>
                        </td>
                        <td>
                          <div className="row">
                            {can.approve ? (
                              <ConfirmAction
                                label={t("approveSchedule")}
                                explain={
                                  <>
                                    <p>{t("approveScheduleHelp")}</p>
                                    <p>
                                      {name(s.ruleset_id)} · {Math.round(s.interval_seconds / 60)} min · {s.budget_runs}
                                    </p>
                                    {selfReview(me, s.created_by) ? <p className="note note-warn">{t("selfReviewHint")}</p> : null}
                                  </>
                                }
                                run={async () => {
                                  await call("POST", proj(p, "schedules", s.id, "approve"));
                                  q.reload();
                                }}
                              />
                            ) : null}
                            {can.revoke ? (
                              <ConfirmAction
                                danger
                                label={t("revokeSchedule")}
                                explain={<p>{t("revokeScheduleHelp")}</p>}
                                run={async () => {
                                  await call("POST", proj(p, "schedules", s.id, "revoke"));
                                  q.reload();
                                }}
                              />
                            ) : null}
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )
        }
      </Load>
    </Section>
  );
}

function Recs({ p, sel }: { p: string; sel?: string }) {
  const { t, lang } = useI18n();
  const q = useGet<{ items: Rec[] }>(proj(p, "reconciliations"));
  const rs = useGet<{ items: { id: string; name: string; version: number; status: string }[] }>(proj(p, "rulesets"));
  const [ruleset, setRuleset] = useState("");
  const [cutoff, setCutoff] = useState("");
  return (
    <>
      <div className="page-head">
        <h1>{t("reconciliations")}</h1>
      </div>
      <Section title={t("startReconciliation")} id="start">
        <Load q={rs}>
          {(d) => {
            const approved = d.items.filter((r) => r.status === "approved");
            if (!approved.length) return <Empty>{t("noReconciliation")}</Empty>;
            const chosen = ruleset || approved[0].id;
            return (
              <div className="row" style={{ alignItems: "flex-end" }}>
                <div className="field">
                  <label htmlFor="rs">{t("ruleSets")}</label>
                  <select id="rs" value={chosen} onChange={(e) => setRuleset(e.target.value)}>
                    {approved.map((r) => (
                      <option key={r.id} value={r.id}>
                        {r.name} v{r.version}
                      </option>
                    ))}
                  </select>
                </div>
                <div className="field">
                  <label htmlFor="cut">{t("cutoff")} (UTC, ISO 8601)</label>
                  <input id="cut" className="mono" placeholder="2026-12-19T12:00:00Z" value={cutoff} onChange={(e) => setCutoff(e.target.value)} aria-describedby="cut-help" />
                </div>
                <div className="field">
                  <JobButton label={t("startReconciliation")} path={proj(p, "reconciliations")} body={{ ruleset_id: chosen, cutoff }} onDone={() => q.reload()} />
                </div>
                <p id="cut-help" className="help" style={{ flexBasis: "100%" }}>
                  {t("cutoffHelp")}
                </p>
              </div>
            );
          }}
        </Load>
      </Section>
      <Section title={t("reconciliations")} id="list">
        <Load q={q}>
          {(d) =>
            d.items.length === 0 ? (
              <Empty>{t("noReconciliation")}</Empty>
            ) : (
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th scope="col">Id</th>
                      <th scope="col">{t("state")}</th>
                      <th scope="col">{t("cutoff")}</th>
                      <th scope="col">{t("sources")}</th>
                      <th scope="col" className="num">
                        {t("entities")}
                      </th>
                      <th scope="col">{t("started")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {[...d.items]
                      .sort((a, b) => b.created_at.localeCompare(a.created_at))
                      .map((r) => (
                        <tr key={r.id}>
                          <td>
                            <Link href={`/reconciliations?${qs(p, { id: r.id })}`}>
                              <Id v={r.id} keep={16} />
                            </Link>
                          </td>
                          <td>
                            <code className="mono">{r.state}</code>
                          </td>
                          <td>{fmtTime(r.cutoff, lang)}</td>
                          <td>{r.sources?.join(", ")}</td>
                          <td className="num">{r.entity_count}</td>
                          <td>{fmtTime(r.created_at, lang)}</td>
                        </tr>
                      ))}
                  </tbody>
                </table>
              </div>
            )
          }
        </Load>
      </Section>
      {rs.data ? <Schedules p={p} rulesets={rs.data.items} /> : null}
      {sel ? (
        <Section title={t("summary")} id="detail">
          <Detail p={p} id={sel} />
        </Section>
      ) : null}
    </>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("reconciliations")}>{(p, sp) => <Recs p={p} sel={sp.get("id") ?? undefined} />}</ProjectPage>
    </Suspense>
  );
}
