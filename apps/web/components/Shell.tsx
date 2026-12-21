"use client";

import Link from "next/link";
import { usePathname, useSearchParams } from "next/navigation";
import { useEffect, useState, type ReactNode } from "react";
import { getToken, resumeSession, signOut, useGet, proj } from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import type { Key } from "@/lib/dict";

const SECTIONS: [string, Key][] = [
  ["/project", "overview"],
  ["/sources", "sources"],
  ["/rules", "rules"],
  ["/reconciliations", "reconciliations"],
  ["/findings", "findings"],
  ["/plan", "recovery"],
  ["/audit", "audit"],
];

/**
 * The browser session's CSRF token ("" when signed out); null until known (avoids flashing
 * the sign-in form). A tab without one asks the server whether its session cookie is live.
 */
export function useToken(): string | null {
  const [tok, setTok] = useState<string | null>(null);
  useEffect(() => {
    const read = () => setTok(getToken());
    window.addEventListener("sf-token", read);
    if (getToken()) read();
    else void resumeSession().then(setTok);
    return () => window.removeEventListener("sf-token", read);
  }, []);
  return tok;
}

function LangSwitch() {
  const { lang, setLang, t } = useI18n();
  return (
    <div className="lang" role="group" aria-label={t("language")}>
      {(["en", "ru"] as const).map((l) => (
        <button key={l} type="button" className="lang-btn" aria-pressed={lang === l} onClick={() => setLang(l)}>
          {l === "en" ? "EN" : "RU"}
        </button>
      ))}
    </div>
  );
}

function Who() {
  const { t } = useI18n();
  const q = useGet<{ subject: string }>("/v1/whoami");
  return q.data ? (
    <span className="who">
      <span className="dim">{t("whoami")}</span> <code className="mono">{q.data.subject}</code>
    </span>
  ) : null;
}

export function Shell({ children, title }: { children: ReactNode; title?: string }) {
  const { t } = useI18n();
  const tok = useToken();
  const sp = useSearchParams();
  const path = usePathname();
  const p = sp.get("p") ?? "";
  // Project navigation only for a signed-in user; after sign-out nothing of the project stays.
  const nav = !!tok && !!p;
  const project = useGet<{ id: string; name: string }>(tok && p ? proj(p) : null);
  useEffect(() => {
    document.title = [title, project.data?.name, t("appName")].filter(Boolean).join(" – ");
  }, [title, project.data?.name, t]);
  return (
    <>
      <a className="skip" href="#main">
        {t("skipToContent")}
      </a>
      <header className="topbar">
        <Link href="/" className="wordmark">
          State<span>Forensics</span>
        </Link>
        {project.data ? (
          <span className="crumb">
            <span className="dim">{t("project")}</span> {project.data.name}
          </span>
        ) : null}
        <div className="topbar-end">
          {tok ? <Who /> : null}
          <LangSwitch />
          {tok ? (
            <button type="button" className="btn btn-quiet" onClick={() => void signOut()}>
              {t("signOut")}
            </button>
          ) : null}
        </div>
      </header>
      <div className={nav ? "frame" : "frame frame-single"}>
        {nav ? (
          <nav className="sidenav" aria-label={t("project")}>
            <ol>
              {SECTIONS.map(([href, key]) => (
                <li key={href}>
                  <Link href={`${href}?p=${encodeURIComponent(p)}`} aria-current={path === href ? "page" : undefined}>
                    {t(key)}
                  </Link>
                </li>
              ))}
            </ol>
            <Link className="sidenav-ops" href={`/ops?p=${encodeURIComponent(p)}`} aria-current={path === "/ops" ? "page" : undefined}>
              {t("ops")}
            </Link>
          </nav>
        ) : null}
        <main id="main" tabIndex={-1}>
          {children}
        </main>
      </div>
    </>
  );
}
