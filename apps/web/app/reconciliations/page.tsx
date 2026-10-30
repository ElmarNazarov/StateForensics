"use client";

import Link from "next/link";
import { Suspense, useState } from "react";
import { proj, useGet } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage, qs } from "@/components/ProjectPage";
import { Empty, Id, JobButton, KV, Load, Section } from "@/components/ui";
import { Summary, type Rec } from "@/components/Summary";

function Detail({ p, id }: { p: string; id: string }) {
  const { t, lang } = useI18n();
  const q = useGet<Rec>(proj(p, "reconciliations", id));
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
            ]}
          />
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
