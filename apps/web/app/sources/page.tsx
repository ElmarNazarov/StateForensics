"use client";

import { Suspense, useState } from "react";
import { call, proj, useGet } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage } from "@/components/ProjectPage";
import { ConfirmAction, Empty, Id, JobButton, Load, Section } from "@/components/ui";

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
}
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

function Sources({ p }: { p: string }) {
  const { t, lang } = useI18n();
  const q = useGet<{ items: Source[] }>(proj(p, "sources"));
  const gaps = useGet<{ items: Gap[] }>(proj(p, "gaps"));
  const [open, setOpen] = useState<string | null>(null);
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
          {(d) =>
            d.items.filter((g) => !g.resolved).length === 0 ? (
              <p className="dim">{t("noGaps")}</p>
            ) : (
              <div className="table-wrap">
                <table className="table">
                  <thead>
                    <tr>
                      <th scope="col">{t("sources")}</th>
                      <th scope="col">Partition</th>
                      <th scope="col">From → to</th>
                      <th scope="col">{t("reason")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.items
                      .filter((g) => !g.resolved)
                      .map((g) => (
                        <tr key={g.id}>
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
                        </tr>
                      ))}
                  </tbody>
                </table>
              </div>
            )
          }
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
