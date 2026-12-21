"use client";

import { Suspense, useState } from "react";
import { ApiError, call, proj, useGet } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage } from "@/components/ProjectPage";
import { ConfirmAction, Empty, ErrorNote, Id, Load, Section } from "@/components/ui";
import { mappingRows } from "@/lib/mapping";

interface RuleSet {
  id: string;
  name: string;
  version: number;
  hash: string;
  status: string;
  created_by: string;
  created_at: string;
  approved_by?: string;
  spec: { invariants?: { id: string; severity?: string; lagSeconds?: number; requires?: string[] }[]; entityTypes?: unknown };
}

/** The rule set's field mapping, shown next to its approval so the reviewer sees what they approve. */
function Mapping({ r }: { r: RuleSet }) {
  const { t } = useI18n();
  const rows = mappingRows(r.spec);
  if (!rows.length) return null;
  const cap = `${t("mapping")}: ${r.name} v${r.version}`;
  return (
    <div className="table-wrap section">
      <table className="table">
        <caption>{cap}</caption>
        <thead>
          <tr>
            <th scope="col">{t("entityType")}</th>
            <th scope="col">{t("sources")}</th>
            <th scope="col">{t("sourceEntity")}</th>
            <th scope="col">{t("canonicalField")}</th>
            <th scope="col">{t("sourceField")}</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((m) => (
            <tr key={`${m.entityType}|${m.source}|${m.canonical}`}>
              <td>
                <code className="mono">{m.entityType}</code>
              </td>
              <td>{m.source}</td>
              <td>
                <code className="mono">{m.sourceEntityType}</code>
              </td>
              <td>
                <code className="mono">{m.canonical}</code>
                {m.key ? <span className="dim"> ({t("keyField")})</span> : null}
              </td>
              <td>
                <span aria-hidden="true">← </span>
                <code className="mono">{m.sourceField}</code>
                {m.sameName ? <span className="dim"> ({t("sameName")})</span> : null}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function Rules({ p }: { p: string }) {
  const { t, lang } = useI18n();
  const q = useGet<{ items: RuleSet[] }>(proj(p, "rulesets"));
  const [doc, setDoc] = useState("");
  const [err, setErr] = useState<ApiError | null>(null);
  return (
    <>
      <div className="page-head">
        <h1>{t("ruleSets")}</h1>
        <p>{t("approveRulesHelp")}</p>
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
                    <th scope="col">{t("rule")}</th>
                    <th scope="col">{t("version")}</th>
                    <th scope="col">{t("state")}</th>
                    <th scope="col">{t("author")}</th>
                    <th scope="col">Invariants</th>
                    <th scope="col">{t("actions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.items.map((r) => (
                    <tr key={r.id}>
                      <td>
                        <strong>{r.name}</strong>
                        <div>
                          <Id v={r.hash} />
                        </div>
                      </td>
                      <td className="num">{r.version}</td>
                      <td>
                        <code className="mono">{r.status}</code>
                        {r.approved_by ? <div className="dim">{r.approved_by}</div> : null}
                      </td>
                      <td>
                        <code className="mono">{r.created_by}</code>
                        <div className="dim">{fmtTime(r.created_at, lang)}</div>
                      </td>
                      <td>
                        {(r.spec.invariants ?? []).map((i) => (
                          <div key={i.id}>
                            <code className="mono">{i.id}</code>{" "}
                            <span className="dim">
                              {i.severity} {i.lagSeconds ? `· ${i.lagSeconds}s` : ""}
                            </span>
                          </div>
                        ))}
                      </td>
                      <td>
                        {r.status !== "approved" ? (
                          <ConfirmAction
                            label={t("approveRules")}
                            explain={<p>{t("approveRulesHelp")}</p>}
                            run={async () => {
                              await call("POST", proj(p, "rulesets", r.id, "approve"));
                              q.reload();
                            }}
                          />
                        ) : null}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )
        }
      </Load>
      <Section title={t("mapping")} id="mapping">
        <p className="help">{t("mappingHelp")}</p>
        <Load q={q}>{(d) => (d.items.length === 0 ? <Empty>{t("empty")}</Empty> : <>{d.items.map((r) => <Mapping key={r.id} r={r} />)}</>)}</Load>
      </Section>
      <Section title="RuleSpec v1 (JSON)" id="new">
        <form
          onSubmit={async (e) => {
            e.preventDefault();
            setErr(null);
            try {
              await call("POST", proj(p, "rulesets"), JSON.parse(doc));
              setDoc("");
              q.reload();
            } catch (x) {
              setErr(x instanceof ApiError ? x : new ApiError(0, "INVALID_INPUT", String(x)));
            }
          }}
        >
          <div className="field">
            <label htmlFor="rdoc">RuleSpec</label>
            <textarea id="rdoc" className="mono" rows={10} style={{ width: "100%" }} value={doc} onChange={(e) => setDoc(e.target.value)} required spellCheck={false} />
          </div>
          {err ? <ErrorNote error={err} /> : null}
          <button className="btn" type="submit">
            {t("confirm")}
          </button>
        </form>
      </Section>
    </>
  );
}

export default function Page() {
  const { t } = useI18n();
  return (
    <Suspense>
      <ProjectPage title={t("rules")}>{(p) => <Rules p={p} />}</ProjectPage>
    </Suspense>
  );
}
