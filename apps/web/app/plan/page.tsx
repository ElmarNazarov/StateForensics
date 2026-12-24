"use client";

import Link from "next/link";
import { Suspense, useState } from "react";
import { ApiError, call, download, proj, useGet, useInvalidate } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage, qs } from "@/components/ProjectPage";
import { ConfirmAction, DecisionAction, Empty, ErrorNote, Id, JobButton, KV, Load, Section, Status } from "@/components/ui";
import { planActions } from "@/lib/review";

interface Action {
  kind: string;
  adapter: string;
  logical_id: string;
  idempotency_key: string;
  params: Record<string, string>;
  depends_on: number[];
}
interface Candidate {
  id: string;
  actions: Action[];
  blocked: boolean;
  reasons: string[];
  lab_profiles: string[];
}
interface Plan {
  id: string;
  finding_ids: string[];
  case_digest: string;
  precondition_hash: string;
  candidates: Candidate[];
  rejected: Candidate[];
  selected: string;
  verdict: string;
  state: string;
  approved_by?: string;
  created_by: string;
  created_at: string;
  expires_at: string;
  live_state_warning: string;
  cancelled_by?: string;
  cancelled_at?: string;
  cancel_reason?: string;
}
interface Check {
  name: string;
  passed: boolean;
  detail: string;
  required_for: string;
}
interface Trial {
  id: string;
  candidate_id: string;
  profile: string;
  mode: string;
  verdict: string;
  checks: Check[];
  note: string;
  started_at: string;
}
interface EffectRow {
  trial_id: string;
  mode: string;
  profile: string;
  verdict: string;
  effects: { effects?: string[]; ledger?: Record<string, number>; outbound?: { channel: string; target: string; mocked: boolean }[] } | null;
}

function Actions({ c }: { c: Candidate }) {
  const { t } = useI18n();
  return (
    <ol className="steps">
      {c.actions.map((a, i) => (
        <li key={a.idempotency_key + i}>
          <code className="mono">{a.kind}</code> <span className="dim">via</span> <code className="mono">{a.adapter}</code> <span className="dim">on</span>{" "}
          <code className="mono">{a.logical_id}</code>
          <div className="dim">
            {Object.entries(a.params)
              .map(([k, v]) => `${k}=${v}`)
              .join("  ")}
          </div>
          <div className="dim">
            {t("idempotencyKey")}: <Id v={a.idempotency_key} keep={20} />
          </div>
        </li>
      ))}
    </ol>
  );
}

function Trials({ p, id }: { p: string; id: string }) {
  const { t, lang } = useI18n();
  const tr = useGet<{ items: Trial[] }>(proj(p, "recovery-plans", id, "trials"));
  const ef = useGet<{ items: EffectRow[] }>(proj(p, "recovery-plans", id, "effects"));
  return (
    <>
      <Section title={t("trials")} id="trials">
        <Load q={tr}>
          {(d) =>
            d.items.length === 0 ? (
              <Empty>{t("empty")}</Empty>
            ) : (
              <div className="cols">
                {d.items.map((x) => (
                  <div key={x.id} className="note">
                    <div className="row">
                      <Status kind="verdict" value={x.verdict} />
                      <code className="mono">{x.profile}</code>
                      <span className="dim">{x.mode}</span>
                    </div>
                    <p className="dim">
                      {x.note} · {fmtTime(x.started_at, lang)}
                    </p>
                    <ul className="reflist">
                      {(x.checks ?? []).map((c) => (
                        <li key={c.name} className={c.passed ? "check-pass" : "check-fail"}>
                          <span aria-hidden="true">{c.passed ? "✓" : "✕"}</span> <code className="mono">{c.name}</code>{" "}
                          <span className="sr-only">{c.passed ? t("passed") : t("failedCheck")}</span>
                          <span className="dim"> {c.detail}</span>
                        </li>
                      ))}
                    </ul>
                  </div>
                ))}
              </div>
            )
          }
        </Load>
      </Section>
      <Section title={t("effects")} id="effects">
        <Load q={ef}>
          {(d) => {
            const rows = d.items.filter((e) => e.effects);
            if (!rows.length) return <Empty>{t("empty")}</Empty>;
            return (
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th scope="col">{t("trials")}</th>
                      <th scope="col">{t("effects")}</th>
                      <th scope="col">{t("outbound")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((e) => (
                      <tr key={e.trial_id}>
                        <td>
                          <code className="mono">{e.profile}</code>
                        </td>
                        <td>
                          {(e.effects?.effects ?? []).map((x, i) => (
                            <div key={i} className="mono">
                              {x}
                            </div>
                          ))}
                        </td>
                        <td>
                          {(e.effects?.outbound ?? []).map((o, i) => (
                            <div key={i}>
                              <code className="mono">{o.channel}</code> → <code className="mono">{o.target}</code>{" "}
                              {o.mocked ? <span className="tone-ok">{t("mocked")}</span> : <strong className="tone-bad">{t("live")}</strong>}
                            </div>
                          ))}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            );
          }}
        </Load>
      </Section>
    </>
  );
}

function PlanView({ p, id }: { p: string; id: string }) {
  const { t, lang } = useI18n();
  const q = useGet<Plan>(proj(p, "recovery-plans", id));
  const invalidate = useInvalidate();
  const [comment, setComment] = useState("");
  const [verify, setVerify] = useState<{ status: string; reason?: string; note?: string } | null>(null);
  const [bundle, setBundle] = useState<{ id: string } | null>(null);
  const [err, setErr] = useState<ApiError | null>(null);
  // The plan, its trials and its effects share the plan's key prefix.
  const refresh = () => invalidate(proj(p, "recovery-plans", id));
  return (
    <Load q={q}>
      {(pl) => {
        const sel = pl.candidates.find((c) => c.id === pl.selected);
        const can = planActions(pl);
        return (
          <>
            <p>
              <Link href={`/finding?${qs(p, { id: pl.finding_ids[0] })}`}>{t("finding")}</Link>
            </p>
            <div className="page-head">
              <div className="row">
                <Status kind="verdict" value={pl.verdict} />
                <code className="mono">{pl.state}</code>
              </div>
              <h1 style={{ fontSize: "var(--t-xl)", marginTop: 10 }}>{t("plan")}</h1>
            </div>
            <p className="note note-lab">{t("labOnly")}</p>
            {!can.cancel ? (
              <p className="note note-warn" role="status">
                <strong>{t("planCancelled")}</strong>{" "}
                <span className="dim">
                  {t("cancelledBy")} <code className="mono">{pl.cancelled_by}</code> · {fmtTime(pl.cancelled_at, lang)}
                  {pl.cancel_reason ? ` · ${pl.cancel_reason}` : ""}
                </span>
              </p>
            ) : null}
            {pl.live_state_warning ? (
              <p className="note note-warn">
                <strong>{t("liveWarning")}:</strong> {pl.live_state_warning}
              </p>
            ) : null}
            <KV
              rows={[
                ["Case", <Id v={pl.case_digest} />],
                ["Precondition", <Id v={pl.precondition_hash} />],
                [t("author"), <code className="mono">{pl.created_by}</code>],
                [t("approved"), pl.approved_by ? <code className="mono">{pl.approved_by}</code> : t("notApproved")],
                ["Expires", fmtTime(pl.expires_at, lang)],
              ]}
            />
            <Section title={`${t("candidate")} · ${t("selected")}`} id="sel">
              {sel ? <Actions c={sel} /> : <Empty>{t("empty")}</Empty>}
            </Section>
            {pl.rejected.length ? (
              <Section title={t("rejectedCandidates")} id="rej">
                <ul className="hyp">
                  {pl.rejected.map((c) => (
                    <li key={c.id}>
                      <p>
                        <span className="status tone-bad">
                          <span className="glyph" aria-hidden="true">
                            ⊘
                          </span>
                          {t("blocked")}
                        </span>{" "}
                        {c.reasons.join("; ")}
                      </p>
                      <Actions c={c} />
                    </li>
                  ))}
                </ul>
              </Section>
            ) : null}
            <Section title={t("actions")} id="act">
              <div className="row">
                {can.approve ? (
                  <>
                    <ConfirmAction
                      label={t("approveForLab")}
                      explain={<p>{t("labOnly")}</p>}
                      run={async () => {
                        await call("POST", proj(p, "recovery-plans", id, "approvals"), { decision: "approve", scope: "lab_rehearsal", comment });
                        refresh();
                      }}
                    >
                      <div className="field">
                        <label htmlFor="cmt">{t("comment")}</label>
                        <textarea id="cmt" rows={3} style={{ width: "100%" }} value={comment} onChange={(e) => setComment(e.target.value)} />
                      </div>
                    </ConfirmAction>
                    <ConfirmAction
                      danger
                      label={t("rejectPlan")}
                      explain={<p>{t("rejectPlan")}?</p>}
                      run={async () => {
                        await call("POST", proj(p, "recovery-plans", id, "approvals"), { decision: "reject", comment });
                        refresh();
                      }}
                    />
                  </>
                ) : null}
                {can.rehearse ? <JobButton label={t("rehearse")} path={proj(p, "recovery-plans", id, "lab-rehearse")} onDone={refresh} /> : null}
                {can.cancel ? (
                  <DecisionAction
                    danger
                    label={t("cancelPlan")}
                    commentLabel={t("reason")}
                    explain={<p>{t("cancelPlanHelp")}</p>}
                    run={async (reason) => {
                      await call("POST", proj(p, "recovery-plans", id, "cancel"), { reason: reason.trim() || undefined });
                      refresh();
                    }}
                  />
                ) : null}
                <button
                  type="button"
                  className="btn btn-quiet"
                  title={t("verifyHelp")}
                  onClick={async () => {
                    setErr(null);
                    try {
                      setVerify(await call("POST", proj(p, "recovery-plans", id, "verify-current-state")));
                    } catch (x) {
                      setErr(x as ApiError);
                    }
                  }}
                >
                  {t("verifyCurrent")}
                </button>
                <button
                  type="button"
                  className="btn btn-quiet"
                  onClick={async () => {
                    setErr(null);
                    try {
                      setBundle(await call("POST", proj(p, "recovery-plans", id, "export")));
                    } catch (x) {
                      setErr(x as ApiError);
                    }
                  }}
                >
                  {t("exportBundle")}
                </button>
              </div>
              <p className="help">{t("verifyHelp")}</p>
              {verify ? (
                <p role="status">
                  <Status kind="verdict" value={verify.status} /> {verify.reason ? <code>{verify.reason}</code> : null}{" "}
                  <span className="dim">{verify.note}</span>
                </p>
              ) : null}
              {bundle ? (
                <p role="status">
                  {t("exported")}: <Id v={bundle.id} keep={20} />{" "}
                  <BundleDownload p={p} id={bundle.id} />
                </p>
              ) : null}
              {err ? <ErrorNote error={err} /> : null}
            </Section>
            <Trials p={p} id={id} />
          </>
        );
      }}
    </Load>
  );
}

/** Downloads through fetch so the bearer token never appears in a URL; HTTP errors are shown, never saved. */
function BundleDownload({ p, id }: { p: string; id: string }) {
  const { t } = useI18n();
  const [err, setErr] = useState<ApiError | null>(null);
  return (
    <>
      <button
        type="button"
        className="btn btn-link"
        onClick={async () => {
          setErr(null);
          let blob: Blob;
          try {
            blob = await download(proj(p, "bundles", id, "download"));
          } catch (e) {
            setErr(e instanceof ApiError ? e : new ApiError(0, "NETWORK", String(e)));
            return;
          }
          const a = document.createElement("a");
          a.href = URL.createObjectURL(blob);
          a.download = `${id}.zip`;
          a.click();
          URL.revokeObjectURL(a.href);
        }}
      >
        {t("download")}
      </button>
      {err ? <ErrorNote error={err} /> : null}
    </>
  );
}

function PlanList({ p }: { p: string }) {
  const { t, lang } = useI18n();
  const q = useGet<{ items: Plan[] }>(proj(p, "recovery-plans"));
  return (
    <>
      <div className="page-head">
        <h1>{t("plans")}</h1>
        <p>{t("labOnly")}</p>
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
                    <th scope="col">{t("plan")}</th>
                    <th scope="col">{t("verdict")}</th>
                    <th scope="col">{t("state")}</th>
                    <th scope="col">{t("finding")}</th>
                    <th scope="col">{t("started")}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.items.map((x) => (
                    <tr key={x.id}>
                      <td>
                        <Link href={`/plan?${qs(p, { id: x.id })}`}>
                          <Id v={x.id} keep={18} />
                        </Link>
                      </td>
                      <td>
                        <Status kind="verdict" value={x.verdict} />
                      </td>
                      <td>
                        <code className="mono">{x.state}</code>
                      </td>
                      <td>
                        <Id v={x.finding_ids[0]} keep={20} />
                      </td>
                      <td>{fmtTime(x.created_at, lang)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )
        }
      </Load>
    </>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("recovery")}>{(p, sp) => (sp.get("id") ? <PlanView p={p} id={sp.get("id")!} /> : <PlanList p={p} />)}</ProjectPage>
    </Suspense>
  );
}
