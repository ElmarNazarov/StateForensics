"use client";

import Link from "next/link";
import { Suspense, useState } from "react";
import { ApiError, call, signIn, useGet } from "@/lib/api";
import { fmtTime, useI18n } from "@/lib/i18n";
import { Shell, useToken } from "@/components/Shell";
import { Empty, ErrorNote, Load } from "@/components/ui";

interface Project {
  id: string;
  name: string;
  created_at: string;
  ai_enabled: boolean;
}

function SignIn() {
  const { t } = useI18n();
  const [v, setV] = useState("");
  const [err, setErr] = useState<ApiError | null>(null);
  return (
    <div className="signin">
      <h1>{t("appName")}</h1>
      <p className="lede">{t("tagline")}</p>
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          try {
            // The token is exchanged once for an HttpOnly session cookie and not kept.
            await signIn(v.trim());
            setV("");
            setErr(null);
          } catch (x) {
            const a = x instanceof ApiError ? x : new ApiError(0, "NETWORK", String(x));
            setErr(
              a.status === 401
                ? new ApiError(401, "UNAUTHENTICATED", t("tokenInvalid"))
                : a.status === 403
                  ? new ApiError(403, a.code, t("adminRefused"), a.requestId)
                  : a,
            );
          }
        }}
      >
        <div className="field">
          <label htmlFor="tok">{t("tokenLabel")}</label>
          <input id="tok" className="mono" type="password" autoComplete="off" spellCheck={false} value={v} onChange={(e) => setV(e.target.value)} required />
          <p className="help">{t("tokenHelp")}</p>
        </div>
        {err ? <ErrorNote error={err} /> : null}
        <button className="btn" type="submit">
          {t("signIn")}
        </button>
      </form>
    </div>
  );
}

function Projects() {
  const { t, lang } = useI18n();
  const q = useGet<{ items: Project[] }>("/v1/projects");
  const [name, setName] = useState("");
  const [err, setErr] = useState<ApiError | null>(null);
  return (
    <>
      <div className="page-head">
        <h1>{t("projects")}</h1>
      </div>
      <Load q={q}>
        {(d) =>
          d.items.length === 0 ? (
            <Empty>{t("noProjects")}</Empty>
          ) : (
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col">{t("projectName")}</th>
                    <th scope="col">{t("aiAssistance")}</th>
                    <th scope="col">{t("started")}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.items.map((p) => (
                    <tr key={p.id}>
                      <td>
                        <Link href={`/project?p=${encodeURIComponent(p.id)}`}>{p.name}</Link>
                      </td>
                      <td>{p.ai_enabled ? t("on") : t("off")}</td>
                      <td>{fmtTime(p.created_at, lang)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )
        }
      </Load>
      <section className="section">
        <form
          className="row"
          onSubmit={async (e) => {
            e.preventDefault();
            try {
              await call("POST", "/v1/projects", { name });
              setName("");
              setErr(null);
              q.reload();
            } catch (x) {
              setErr(x as ApiError);
            }
          }}
        >
          <label htmlFor="pname" className="dim">
            {t("projectName")}
          </label>
          <input id="pname" value={name} onChange={(e) => setName(e.target.value)} required maxLength={120} />
          <button className="btn" type="submit">
            {t("createProject")}
          </button>
        </form>
        {err ? <ErrorNote error={err} /> : null}
      </section>
    </>
  );
}

function Home() {
  const tok = useToken();
  return <Shell>{tok === null ? null : tok ? <Projects /> : <SignIn />}</Shell>;
}

export default function Page() {
  return (
    <Suspense>
      <Home />
    </Suspense>
  );
}
