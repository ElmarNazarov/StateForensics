"use client";

import Link from "next/link";
import { useSearchParams } from "next/navigation";
import type { ReactNode } from "react";
import { Shell, useToken } from "./Shell";
import { useI18n } from "@/lib/i18n";

/** Shell + guard for project-scoped pages; children get the project id and query params. */
export function ProjectPage({ title, children }: { title: string; children: (p: string, sp: URLSearchParams) => ReactNode }) {
  const tok = useToken();
  const sp = useSearchParams();
  const { t } = useI18n();
  const p = sp.get("p") ?? "";
  return (
    <Shell title={title}>
      {tok === null ? null : !tok ? (
        <p>
          <Link href="/">{t("signIn")}</Link>
        </p>
      ) : !p ? (
        <p>
          <Link href="/">{t("projects")}</Link>
        </p>
      ) : (
        children(p, new URLSearchParams(sp.toString()))
      )}
    </Shell>
  );
}

export function qs(p: string, extra: Record<string, string | undefined> = {}): string {
  const u = new URLSearchParams({ p });
  for (const [k, v] of Object.entries(extra)) if (v) u.set(k, v);
  return u.toString();
}
