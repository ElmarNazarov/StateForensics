"use client";

import { Suspense, useState } from "react";
import { ApiError, call, proj, useGet } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { ProjectPage } from "@/components/ProjectPage";
import { ConfirmAction, Empty, ErrorNote, Id, Load, Section } from "@/components/ui";
import { mappingRows } from "@/lib/mapping";
import { candidateGroups, componentChanges, externalIdText } from "@/lib/review";
import type { Key } from "@/lib/dict";

interface RuleComponent {
  id: string;
  component: string;
  ruleset: string;
  version: number;
  status: string;
  hash: string;
  created_by: string;
}

const COMPONENTS = ["mappings", "authorities", "invariants"] as const;

/**
 * Mappings, authorities and invariants of every version of one rule set, with content hashes
 * and whether each changed since the previous version: the reviewer sees what a new version
 * touches. Approval stays the rule-set approval.
 */
function ComponentHistory({ p, name }: { p: string; name: string }) {
  const { t } = useI18n();
  const qs = COMPONENTS.map((c) => [c, useGet<{ items: RuleComponent[] }>(`${proj(p, c)}?ruleset=${encodeURIComponent(name)}`)] as const);
  const err = qs.find(([, q]) => q.error)?.[1];
  if (err?.error) return <ErrorNote error={err.error} onRetry={err.reload} />;
  if (qs.some(([, q]) => !q.data)) return <p className="loading" role="status">{t("loading")}</p>;
  const by = Object.fromEntries(qs.map(([c, q]) => [c, componentChanges(q.data!.items)])) as Record<(typeof COMPONENTS)[number], ReturnType<typeof componentChanges<RuleComponent>>>;
  const versions = by.mappings.map((m) => m.version);
  return (
    <div className="table-wrap section">
      <table className="table">
        <caption>
          {t("ruleComponents")}: {name}
        </caption>
        <thead>
          <tr>
            <th scope="col">{t("version")}</th>
            <th scope="col">{t("state")}</th>
            {COMPONENTS.map((c) => (
              <th key={c} scope="col">
                {t(`comp_${c}` as Key)}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {versions.map((v) => {
            const row = by.mappings.find((x) => x.version === v)!;
            return (
              <tr key={v}>
                <th scope="row" className="num">
                  v{v}
                </th>
                <td>
                  <code className="mono">{row.status}</code>
                </td>
                {COMPONENTS.map((c) => {
                  const x = by[c].find((y) => y.version === v);
                  return (
                    <td key={c}>
                      {x ? (
                        <>
                          <Id v={x.hash} />{" "}
                          <span className={x.change === "changed" ? "status tone-warn" : "dim"}>
                            {x.change === "changed" ? (
                              <span className="glyph" aria-hidden="true">
                                ◆{" "}
                              </span>
                            ) : null}
                            {t(`change_${x.change}` as Key)}
                          </span>
                        </>
                      ) : (
                        "—"
                      )}
                    </td>
                  );
                })}
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

interface Candidate {
  id: string;
  reconciliation_id: string;
  entity_type: string;
  record_ref: string;
  source: string;
  external_id: string;
  logical_id: string;
  score: number;
  components: Record<string, number> | null;
  reason: string;
  decision: string;
  reviewed_by?: string;
}

/**
 * The ambiguity queue: records no key or crosswalk entry matched, with the fuzzy candidates
 * the engine found. A score never decides; a reviewer accepts (approved crosswalk entry) or
 * rejects each candidate.
 */
function IdentityQueue({ p }: { p: string }) {
  const { t } = useI18n();
  const q = useGet<{ items: Candidate[] }>(proj(p, "match-candidates"));
  const decide = async (c: Candidate, decision: "accept" | "reject") => {
    await call("POST", proj(p, "match-candidates", c.id, "review"), { decision });
    q.reload();
  };
  return (
    <Section title={t("identityReview")} id="identity">
      <p className="help">{t("identityReviewHelp")}</p>
      <Load q={q}>
        {(d) => {
          const groups = candidateGroups(d.items);
          const decided = d.items.filter((c) => c.decision !== "pending");
          return (
            <>
              {groups.length === 0 ? <Empty>{t("noCandidates")}</Empty> : null}
              {groups.map((g) => (
                <div key={g.recordRef} className="table-wrap section">
                  <table className="table">
                    <caption>
                      {t("record")}: {g.source} <code className="mono">{externalIdText(g.externalId)}</code> ({g.entityType})
                    </caption>
                    <thead>
                      <tr>
                        <th scope="col">{t("candidateEntity")}</th>
                        <th scope="col">{t("score")}</th>
                        <th scope="col">{t("reason")}</th>
                        <th scope="col">{t("actions")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {g.candidates.map((c) => (
                        <tr key={c.id}>
                          <td>
                            <code className="mono">{c.logical_id}</code>
                          </td>
                          <td className="num">
                            {c.score.toFixed(3)}
                            {c.components ? (
                              <div className="dim">
                                {Object.entries(c.components)
                                  .map(([f, s]) => `${f} ${s.toFixed(2)}`)
                                  .join(", ")}
                              </div>
                            ) : null}
                          </td>
                          <td>{c.reason}</td>
                          <td>
                            <div className="row">
                              <ConfirmAction
                                label={t("acceptCandidate")}
                                explain={
                                  <>
                                    <p>{t("acceptCandidateHelp")}</p>
                                    <p>
                                      <code className="mono">{externalIdText(g.externalId)}</code> → <code className="mono">{c.logical_id}</code>
                                    </p>
                                  </>
                                }
                                run={() => decide(c, "accept")}
                              />
                              <ConfirmAction danger label={t("rejectCandidate")} explain={<p>{t("rejectCandidateHelp")}</p>} run={() => decide(c, "reject")} />
                            </div>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ))}
              {decided.length ? (
                <div className="table-wrap section">
                  <table className="table">
                    <caption>{t("decidedCandidates")}</caption>
                    <thead>
                      <tr>
                        <th scope="col">{t("record")}</th>
                        <th scope="col">{t("candidateEntity")}</th>
                        <th scope="col">{t("state")}</th>
                        <th scope="col">{t("reviewedBy")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {decided.map((c) => (
                        <tr key={c.id}>
                          <td>
                            {c.source} <code className="mono">{externalIdText(c.external_id)}</code>
                          </td>
                          <td>
                            <code className="mono">{c.logical_id}</code>
                          </td>
                          <td>
                            <code className="mono">{c.decision}</code>
                          </td>
                          <td>
                            <code className="mono">{c.reviewed_by}</code>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ) : null}
            </>
          );
        }}
      </Load>
    </Section>
  );
}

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
      <Section title={t("ruleComponents")} id="components">
        <p className="help">{t("ruleComponentsHelp")}</p>
        <Load q={q}>
          {(d) => (
            <>
              {[...new Set(d.items.map((r) => r.name))].map((n) => (
                <ComponentHistory key={n} p={p} name={n} />
              ))}
            </>
          )}
        </Load>
      </Section>
      <IdentityQueue p={p} />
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
