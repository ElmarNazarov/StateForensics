"use client";

import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { ApiError, call, idempotencyKey, waitJob, type Job, type Loaded, TERMINAL, enc } from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import { meta, short, type Tone } from "@/lib/status";
import { refusal } from "@/lib/review";

export function Status({ kind, value, quiet }: { kind: "category" | "evidence" | "verdict"; value?: string; quiet?: boolean }) {
  const { t } = useI18n();
  const m = meta(kind, value);
  return (
    <span className={`status tone-${m.tone}`}>
      <span className="glyph" aria-hidden="true">
        {m.glyph}
      </span>
      <span className="status-text">{value ?? "—"}</span>
      {kind === "category" && !m.verdict && !quiet ? (
        <span className="nv" title={t("notVerdictHelp")}>
          {t("notVerdict")}
        </span>
      ) : null}
    </span>
  );
}

export function Id({ v, keep }: { v?: string; keep?: number }) {
  if (!v) return <span className="mono dim">—</span>;
  return (
    <code className="mono" title={v}>
      {short(v, keep)}
    </code>
  );
}

export function ErrorNote({ error, onRetry }: { error: ApiError; onRetry?: () => void }) {
  const { t } = useI18n();
  const why = refusal(error);
  return (
    <div className="note note-error" role="alert">
      <p>
        <strong>
          {t("errorPrefix")}: {error.code}
        </strong>{" "}
        {error.detail}
      </p>
      {why ? (
        <p className="refusal">
          <strong>{t(why === "four_eyes" ? "fourEyesRefusal" : why === "conflict" ? "conflictRefusal" : "unsupportedRefusal")}</strong>
        </p>
      ) : null}
      {Object.keys(error.fields).length > 0 ? (
        <ul>
          {Object.entries(error.fields).map(([f, m]) => (
            <li key={f}>
              <code className="mono">{f}</code>: {m}
            </li>
          ))}
        </ul>
      ) : null}
      {error.requestId ? (
        <p className="dim">
          {t("requestId")}: <code className="mono">{error.requestId}</code>
        </p>
      ) : null}
      {onRetry ? (
        <button type="button" className="btn btn-quiet" onClick={onRetry}>
          {t("retry")}
        </button>
      ) : null}
    </div>
  );
}

/** Renders loading (with cancel), error (with retry) or the data. */
export function Load<T>({ q, children }: { q: Loaded<T>; children: (d: T) => ReactNode }) {
  const { t } = useI18n();
  if (q.error && !q.data) return <ErrorNote error={q.error} onRetry={q.reload} />;
  if (q.data === undefined)
    return (
      <p className="loading" role="status" aria-live="polite">
        <span className="pulse" aria-hidden="true" /> {t("loading")}{" "}
        <button type="button" className="btn btn-link" onClick={q.cancel}>
          {t("cancel")}
        </button>
      </p>
    );
  return <>{children(q.data)}</>;
}

export function Empty({ children }: { children: ReactNode }) {
  return <p className="empty">{children}</p>;
}

/** A button that asks for explicit confirmation in a modal <dialog> before running. */
export function ConfirmAction({
  label,
  explain,
  run,
  danger,
  children,
  disabled,
}: {
  label: string;
  explain: ReactNode;
  run: () => Promise<unknown>;
  danger?: boolean;
  children?: ReactNode;
  disabled?: boolean;
}) {
  const { t } = useI18n();
  const ref = useRef<HTMLDialogElement>(null);
  // A generated id: labels contain spaces, and aria-labelledby splits on whitespace.
  const titleId = useId();
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<ApiError | null>(null);
  return (
    <>
      <button
        type="button"
        className={danger ? "btn btn-danger" : "btn"}
        disabled={disabled}
        onClick={() => {
          setErr(null);
          ref.current?.showModal();
        }}
      >
        {label}
      </button>
      <dialog ref={ref} className="dialog" aria-labelledby={titleId}>
        <form
          method="dialog"
          onSubmit={async (e) => {
            e.preventDefault();
            setBusy(true);
            setErr(null);
            try {
              await run();
              ref.current?.close();
            } catch (x) {
              setErr(x instanceof ApiError ? x : new ApiError(0, "NETWORK", String(x)));
            } finally {
              setBusy(false);
            }
          }}
        >
          <h2 id={titleId}>{label}</h2>
          <div className="dialog-body">{explain}</div>
          {children}
          {err ? <ErrorNote error={err} /> : null}
          <div className="row">
            <button type="submit" className={danger ? "btn btn-danger" : "btn"} disabled={busy}>
              {busy ? t("loading") : t("confirm")}
            </button>
            <button type="button" className="btn btn-quiet" onClick={() => ref.current?.close()}>
              {t("cancel")}
            </button>
          </div>
        </form>
      </dialog>
    </>
  );
}

/**
 * A review decision in a confirmation dialog with a free-text comment (or reason) sent with it.
 * Used for approvals and rejections whose API takes a comment, and for other recorded
 * decisions of the same shape (a run review, a plan cancellation with a reason). `hint` is
 * shown above the comment, e.g. that the signed-in person is the author (four eyes).
 */
export function DecisionAction({
  label,
  explain,
  run,
  danger,
  disabled,
  hint,
  commentLabel,
  commentRequired,
}: {
  label: string;
  explain: ReactNode;
  run: (comment: string) => Promise<unknown>;
  danger?: boolean;
  disabled?: boolean;
  hint?: ReactNode;
  commentLabel?: string;
  commentRequired?: boolean;
}) {
  const { t } = useI18n();
  const id = useId();
  const [comment, setComment] = useState("");
  return (
    <ConfirmAction
      label={label}
      danger={danger}
      disabled={disabled}
      explain={
        <>
          {explain}
          {hint ? <p className="note note-warn">{hint}</p> : null}
        </>
      }
      run={async () => {
        await run(comment);
        setComment("");
      }}
    >
      <div className="field field-wide">
        <label htmlFor={id}>{commentLabel ?? t("comment")}</label>
        <textarea id={id} rows={3} value={comment} required={commentRequired} onChange={(e) => setComment(e.target.value)} />
      </div>
    </ConfirmAction>
  );
}

/** A review state as glyph + text (never colour alone). */
export function StateBadge({ tone, glyph, text }: { tone: Tone; glyph: string; text: string }) {
  return (
    <span className={`status tone-${tone}`}>
      <span className="glyph" aria-hidden="true">
        {glyph}
      </span>
      <span className="status-text">{text}</span>
    </span>
  );
}

/** Starts a job-creating request with an Idempotency-Key and follows it to a terminal state. */
export function JobButton({ label, path, body, onDone }: { label: string; path: string; body?: unknown; onDone?: (j: Job) => void }) {
  const { t } = useI18n();
  const [job, setJob] = useState<Job | null>(null);
  const [err, setErr] = useState<ApiError | null>(null);
  const ctl = useRef<AbortController | null>(null);
  useEffect(() => () => ctl.current?.abort(), []);
  const running = job && !TERMINAL.includes(job.state);
  return (
    <div className="jobbox">
      <button
        type="button"
        className="btn"
        disabled={!!running}
        onClick={async () => {
          setErr(null);
          const c = new AbortController();
          ctl.current = c;
          try {
            const j = await call<Job>("POST", path, body ?? {}, c.signal, { "Idempotency-Key": idempotencyKey() });
            setJob(j);
            const fin = await waitJob(j.id, setJob, c.signal);
            onDone?.(fin);
          } catch (x) {
            if (!c.signal.aborted) setErr(x instanceof ApiError ? x : new ApiError(0, "NETWORK", String(x)));
          }
        }}
      >
        {label}
      </button>
      {job ? (
        <span className="jobstate" role="status" aria-live="polite">
          {running ? t("jobRunning") : job.state === "SUCCEEDED" ? t("done") : t("jobFailed")}: <code className="mono">{job.state}</code>
          {job.error ? <span className="dim"> {job.error_code} {job.error}</span> : null}
          {running ? (
            <button
              type="button"
              className="btn btn-link"
              onClick={async () => {
                await call("POST", `/v1/jobs/${enc(job.id)}/cancel`).catch(() => {});
              }}
            >
              {t("cancel")}
            </button>
          ) : null}
        </span>
      ) : null}
      {err ? <ErrorNote error={err} /> : null}
    </div>
  );
}

export function Section({ title, id, children, aside }: { title: string; id?: string; children: ReactNode; aside?: ReactNode }) {
  return (
    <section className="section" aria-labelledby={id}>
      <div className="section-head">
        <h2 id={id}>{title}</h2>
        {aside}
      </div>
      {children}
    </section>
  );
}

export function KV({ rows }: { rows: [string, ReactNode][] }) {
  return (
    <dl className="kv">
      {rows.map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}
