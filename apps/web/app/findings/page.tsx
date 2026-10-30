"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { Suspense, useEffect, useState } from "react";
import { proj, useGet } from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import { CATEGORY_ORDER, typedValue } from "@/lib/status";
import { ProjectPage, qs } from "@/components/ProjectPage";
import { Empty, Load, Status } from "@/components/ui";
import type { FindingRec } from "@/lib/types";

function Workbench({ p, sp }: { p: string; sp: URLSearchParams }) {
  const { t } = useI18n();
  const router = useRouter();
  const category = sp.get("category") ?? "";
  const rec = sp.get("rec") ?? "";
  const [cursor, setCursor] = useState("");
  const [prev, setPrev] = useState<string[]>([]);
  useEffect(() => {
    setCursor("");
    setPrev([]);
  }, [category, rec]);
  const params = new URLSearchParams({ limit: "50" });
  if (category) params.set("category", category);
  if (rec) params.set("reconciliation_id", rec);
  if (cursor) params.set("cursor", cursor);
  const q = useGet<{ items: FindingRec[]; next?: string }>(proj(p, "findings") + "?" + params.toString());
  const recs = useGet<{ items: { id: string; summary?: { by_category?: Record<string, number> } }[] }>(rec ? null : proj(p, "reconciliations"));
  const go = (c: string) => router.push(`/findings?${qs(p, { category: c, rec })}`);
  return (
    <>
      <div className="page-head">
        <h1>{t("findings")}</h1>
        <p>{t("notVerdictHelp")}</p>
      </div>
      <div className="filters" role="group" aria-label={t("category")}>
        <button type="button" className="chip" aria-current={category === "" ? "true" : undefined} onClick={() => go("")}>
          {t("allCategories")}
        </button>
        {CATEGORY_ORDER.filter((c) => c !== "MATCHED").map((c) => (
          <button key={c} type="button" className="chip" aria-current={category === c ? "true" : undefined} onClick={() => go(c)}>
            <Status kind="category" value={c} quiet />
          </button>
        ))}
      </div>
      {rec ? (
        <p className="dim">
          {t("reconciliations")}: <code className="mono">{rec}</code> <Link href={`/findings?${qs(p, { category })}`}>×</Link>
        </p>
      ) : recs.data && recs.data.items.length === 0 ? (
        <Empty>{t("noReconciliation")}</Empty>
      ) : null}
      <Load q={q}>
        {(d) =>
          d.items.length === 0 ? (
            <Empty>{t("noFindings")}</Empty>
          ) : (
            <>
              <div className="table-wrap">
                <table className="table">
                  <caption className="sr-only">{t("findings")}</caption>
                  <thead>
                    <tr>
                      <th scope="col">{t("category")}</th>
                      <th scope="col">{t("entity")}</th>
                      <th scope="col">{t("rule")}</th>
                      <th scope="col">{t("expected")}</th>
                      <th scope="col">{t("actual")}</th>
                      <th scope="col">{t("severity")}</th>
                      <th scope="col" className="num">
                        {t("revision")}
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {d.items.map((f) => (
                      <tr key={f.id}>
                        <td>
                          <Status kind="category" value={f.category} />
                        </td>
                        <td>
                          <Link href={`/finding?${qs(p, { id: f.id })}`}>
                            <code className="mono">{f.logical_id}</code>
                          </Link>
                        </td>
                        <td>
                          <code className="mono">
                            {f.rule_id}@{f.rule_version}
                          </code>
                        </td>
                        <td className="mono">{typedValue(f.finding?.expected)}</td>
                        <td className="mono">{typedValue(f.finding?.actual)}</td>
                        <td>{f.severity}</td>
                        <td className="num">{f.revision}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <div className="row section">
                {prev.length > 0 ? (
                  <button
                    type="button"
                    className="btn btn-quiet"
                    onClick={() => {
                      const pv = [...prev];
                      setCursor(pv.pop() ?? "");
                      setPrev(pv);
                    }}
                  >
                    ←
                  </button>
                ) : null}
                {d.next ? (
                  <button
                    type="button"
                    className="btn btn-quiet"
                    onClick={() => {
                      setPrev([...prev, cursor]);
                      setCursor(d.next ?? "");
                    }}
                  >
                    {t("next")}
                  </button>
                ) : null}
              </div>
            </>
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
      <ProjectPage title={t("findings")}>{(p, sp) => <Workbench p={p} sp={sp} />}</ProjectPage>
    </Suspense>
  );
}
