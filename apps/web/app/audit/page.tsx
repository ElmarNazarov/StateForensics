"use client";

import { Suspense } from "react";
import { proj, useGet } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage } from "@/components/ProjectPage";
import { Empty, Id, Load } from "@/components/ui";

interface Entry {
  seq: number;
  actor: string;
  action: string;
  object: string;
  time: string;
  hash: string;
  prev_hash: string;
  request_id: string;
}

function Audit({ p }: { p: string }) {
  const { t, lang } = useI18n();
  const q = useGet<{ items: Entry[] }>(proj(p, "audit"));
  return (
    <>
      <div className="page-head">
        <h1>{t("audit")}</h1>
      </div>
      <Load q={q}>
        {(d) => {
          if (!d.items.length) return <Empty>{t("empty")}</Empty>;
          // Each entry carries the previous hash: a break in the chain is shown, not hidden.
          const broken = new Set(d.items.filter((e, i) => i > 0 && e.prev_hash !== d.items[i - 1].hash).map((e) => e.seq));
          return (
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col" className="num">
                      #
                    </th>
                    <th scope="col">{t("time")}</th>
                    <th scope="col">{t("actor")}</th>
                    <th scope="col">{t("action")}</th>
                    <th scope="col">{t("object")}</th>
                    <th scope="col">{t("chainHash")}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.items.map((e) => (
                    <tr key={e.seq}>
                      <td className="num">{e.seq}</td>
                      <td>{fmtTime(e.time, lang)}</td>
                      <td>
                        <code className="mono">{e.actor}</code>
                      </td>
                      <td>
                        <code className="mono">{e.action}</code>
                      </td>
                      <td>
                        <Id v={e.object} keep={18} />
                      </td>
                      <td>
                        <Id v={e.hash} />
                        {broken.has(e.seq) ? <strong className="tone-bad"> ✕ chain</strong> : null}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          );
        }}
      </Load>
    </>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("audit")}>{(p) => <Audit p={p} />}</ProjectPage>
    </Suspense>
  );
}
