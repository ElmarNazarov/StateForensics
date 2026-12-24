"use client";

import Link from "next/link";
import { useI18n } from "@/lib/i18n";
import { CATEGORY_ORDER, meta } from "@/lib/status";
import { qs } from "./ProjectPage";
import { Status } from "./ui";

export interface Rec {
  id: string;
  state: string;
  cutoff: string;
  ruleset_id: string;
  rule_version: number;
  rule_hash: string;
  sources: string[];
  completeness: Record<string, { status: string; watermark?: string; note?: string }>;
  summary?: { by_category?: Record<string, number>; entities?: number; incomplete_sources?: string[] };
  event_count: number;
  entity_count: number;
  digest?: string;
  created_at: string;
  finished_at?: string;
  error?: string;
  created_by?: string;
  resumed_from?: string;
  review?: string;
  reviewed_by?: string;
  reviewed_at?: string;
  review_comment?: string;
}

/** Proportional bar of categories; the hatched segment marks gaps, so it reads without colour too. */
export function CategoryBar({ counts }: { counts: Record<string, number> }) {
  const total = Object.values(counts).reduce((a, b) => a + b, 0);
  if (!total) return null;
  return (
    <div className="bar" aria-hidden="true">
      {CATEGORY_ORDER.filter((c) => counts[c]).map((c) => (
        <span key={c} className={`bg-${meta("category", c).tone}`} style={{ width: `${(100 * counts[c]) / total}%` }} title={`${c}: ${counts[c]}`} />
      ))}
    </div>
  );
}

export function Summary({ p, rec }: { p: string; rec: Rec }) {
  const { t } = useI18n();
  const counts = rec.summary?.by_category ?? {};
  return (
    <>
      <CategoryBar counts={counts} />
      <div className="filters">
        {CATEGORY_ORDER.filter((c) => counts[c]).map((c) => (
          <Link key={c} className="chip" href={`/findings?${qs(p, { category: c, rec: rec.id })}`}>
            <Status kind="category" value={c} quiet /> <span className="count">{counts[c]}</span>
          </Link>
        ))}
      </div>
      {(rec.summary?.incomplete_sources ?? []).length > 0 ? (
        <p className="note note-warn">
          {t("incompleteSources")}: {rec.summary?.incomplete_sources?.join(", ")}
        </p>
      ) : null}
    </>
  );
}
