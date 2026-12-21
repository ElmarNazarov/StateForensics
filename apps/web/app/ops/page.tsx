"use client";

import { Suspense } from "react";
import { enc, useGet } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage } from "@/components/ProjectPage";
import { Empty, KV, Load, Section } from "@/components/ui";

interface Health {
  project: string;
  source: string;
  adapter: string;
  state: string;
  completeness: string;
  last_error: string;
  updated_at: string;
}

function Ops({ p }: { p: string }) {
  const { t, lang } = useI18n();
  // Project operators see their project's operations; the deployment-wide view is CLI/API only.
  const health = useGet<{ items: Health[] }>(`/v1/ops/connector-health?project=${enc(p)}`);
  const pools = useGet<Record<string, unknown>>(`/v1/ops/worker-pools?project=${enc(p)}`);
  const caps = useGet<{ version: string; engine_version: string; lab_profiles: string[]; ai_providers: string[]; live_execution: boolean }>("/v1/capabilities");
  const denied = health.error?.status === 403;
  return (
    <>
      <div className="page-head">
        <h1>{t("ops")}</h1>
      </div>
      <Load q={caps}>
        {(c) => (
          <KV
            rows={[
              [t("version"), <code className="mono">{c.version}</code>],
              ["Engine", <code className="mono">{c.engine_version}</code>],
              ["Lab", c.lab_profiles.join(", ")],
              ["AI", c.ai_providers.join(", ")],
              ["Live execution", <strong>{c.live_execution ? "on" : "off"}</strong>],
            ]}
          />
        )}
      </Load>
      {denied ? (
        <p className="note">{t("adminOnly")}</p>
      ) : (
        <>
          <Section title={t("connectorHealth")} id="health">
            <Load q={health}>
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
                          <th scope="col">{t("lastError")}</th>
                          <th scope="col">{t("time")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {d.items.map((h) => (
                          <tr key={h.project + h.source}>
                            <td>{h.source}</td>
                            <td>
                              <code className="mono">{h.adapter}</code>
                            </td>
                            <td>
                              <code className="mono">{h.state}</code>
                            </td>
                            <td>
                              <code className="mono">{h.completeness}</code>
                            </td>
                            <td className={h.last_error ? "tone-bad" : "dim"}>{h.last_error || "—"}</td>
                            <td>{fmtTime(h.updated_at, lang)}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )
              }
            </Load>
          </Section>
          <Section title={t("queue")} id="queue">
            <Load q={pools}>{(d) => <KV rows={Object.entries(d).map(([k, v]) => [k, <code className="mono">{typeof v === "object" ? JSON.stringify(v) : String(v)}</code>])} />}</Load>
          </Section>
        </>
      )}
    </>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("ops")}>{(p) => <Ops p={p} />}</ProjectPage>
    </Suspense>
  );
}
