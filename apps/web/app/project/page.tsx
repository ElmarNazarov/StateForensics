"use client";

import Link from "next/link";
import { Suspense, useState } from "react";
import { ApiError, call, proj, useGet } from "@/lib/api";
import { aiToggleBody } from "@/lib/ai";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage, qs } from "@/components/ProjectPage";
import { Summary, type Rec } from "@/components/Summary";
import { Empty, ErrorNote, Id, KV, Load, Section } from "@/components/ui";

function Overview({ p }: { p: string }) {
  const { t, lang } = useI18n();
  const project = useGet<{ id: string; name: string; ai_enabled: boolean; ai_provider?: string; created_by: string }>(proj(p));
  const [aiErr, setAiErr] = useState<ApiError | null>(null);
  const recs = useGet<{ items: Rec[] }>(proj(p, "reconciliations"));
  const members = useGet<{ items: { subject: string; role: string }[] }>(proj(p, "members"));
  return (
    <>
      <div className="page-head">
        <Load q={project}>{(d) => <h1>{d.name}</h1>}</Load>
      </div>
      <Section title={t("latestReconciliation")} id="latest">
        <Load q={recs}>
          {(d) => {
            const r = [...d.items].sort((a, b) => b.created_at.localeCompare(a.created_at))[0];
            if (!r) return <Empty>{t("noReconciliation")}</Empty>;
            return (
              <>
                <KV
                  rows={[
                    [t("state"), <code className="mono">{r.state}</code>],
                    [t("cutoff"), fmtTime(r.cutoff, lang)],
                    [t("entities"), r.entity_count],
                    [t("events"), r.event_count],
                    [t("rule"), <Id v={r.rule_hash} />],
                  ]}
                />
                <div className="section">
                  <Summary p={p} rec={r} />
                  <Link href={`/findings?${qs(p, { rec: r.id })}`}>{t("openFindings")}</Link>
                </div>
              </>
            );
          }}
        </Load>
      </Section>
      <Section title={t("members")} id="members">
        <Load q={members}>
          {(d) => (
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col">{t("actor")}</th>
                    <th scope="col">{t("role")}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.items.map((m) => (
                    <tr key={m.subject}>
                      <td>
                        <code className="mono">{m.subject}</code>
                      </td>
                      <td>{m.role}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Load>
      </Section>
      <Section title={t("aiAssistance")} id="ai">
        <Load q={project}>
          {(d) => (
            <div className="row">
              <strong>{d.ai_enabled ? t("on") : t("off")}</strong>
              <button
                type="button"
                className="btn btn-quiet"
                onClick={async () => {
                  setAiErr(null);
                  try {
                    await call("PUT", proj(p, "ai"), aiToggleBody(d));
                  } catch (e) {
                    setAiErr(e instanceof ApiError ? e : new ApiError(0, "NETWORK", String(e)));
                    return;
                  }
                  project.reload();
                }}
              >
                {d.ai_enabled ? t("turnOff") : t("turnOn")}
              </button>
              <span className="help">{t("aiNote")}</span>
              {aiErr ? <ErrorNote error={aiErr} /> : null}
            </div>
          )}
        </Load>
      </Section>
    </>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("overview")}>{(p) => <Overview p={p} />}</ProjectPage>
    </Suspense>
  );
}
