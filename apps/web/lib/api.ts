"use client";

import { useCallback, useEffect, useRef, useState } from "react";

// Same-origin by default: the Go API serves this bundle. NEXT_PUBLIC_SF_API is for `next dev`.
const BASE = (process.env.NEXT_PUBLIC_SF_API ?? "").replace(/\/+$/, "");
const KEY = "sf_token";

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    public detail: string,
    public requestId = "",
    public fields: Record<string, string> = {},
  ) {
    super(`${code}: ${detail}`);
  }
}

export function getToken(): string {
  if (typeof window === "undefined") return "";
  return window.sessionStorage.getItem(KEY) ?? "";
}

export function setToken(t: string) {
  if (t) window.sessionStorage.setItem(KEY, t);
  else window.sessionStorage.removeItem(KEY);
  window.dispatchEvent(new Event("sf-token"));
}

export async function call<T>(method: string, path: string, body?: unknown, signal?: AbortSignal, headers: Record<string, string> = {}): Promise<T> {
  const h: Record<string, string> = { Accept: "application/json", ...headers };
  const tok = getToken();
  if (tok) h.Authorization = `Bearer ${tok}`;
  if (body !== undefined) h["Content-Type"] = "application/json";
  const res = await fetch(BASE + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body), signal, credentials: "omit" });
  if (!res.ok) {
    let p: { code?: string; detail?: string; request_id?: string; fields?: Record<string, string> } = {};
    try {
      p = await res.json();
    } catch {
      /* not JSON */
    }
    throw new ApiError(res.status, p.code ?? "INTERNAL_ERROR", p.detail ?? res.statusText, p.request_id ?? "", p.fields ?? {});
  }
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

export const enc = encodeURIComponent;
export const proj = (p: string, ...parts: string[]) => `/v1/projects/${enc(p)}` + parts.map((x) => "/" + enc(x)).join("");

export interface Loaded<T> {
  data?: T;
  error?: ApiError;
  loading: boolean;
  reload: () => void;
  cancel: () => void;
}

/** GET with abort on unmount / change and an explicit cancel for slow requests. */
export function useGet<T>(path: string | null): Loaded<T> {
  const [state, setState] = useState<{ data?: T; error?: ApiError; loading: boolean }>({ loading: !!path });
  const [n, setN] = useState(0);
  const ctl = useRef<AbortController | null>(null);
  useEffect(() => {
    if (!path) return;
    const c = new AbortController();
    ctl.current = c;
    setState((s) => ({ data: s.data, loading: true }));
    call<T>("GET", path, undefined, c.signal)
      .then((data) => setState({ data, loading: false }))
      .catch((e: unknown) => {
        if (c.signal.aborted) {
          setState((s) => ({ data: s.data, loading: false, error: new ApiError(0, "CANCELLED", "request cancelled") }));
          return;
        }
        setState({ loading: false, error: e instanceof ApiError ? e : new ApiError(0, "NETWORK", String(e)) });
      });
    return () => c.abort();
  }, [path, n]);
  const reload = useCallback(() => setN((x) => x + 1), []);
  const cancel = useCallback(() => ctl.current?.abort(), []);
  return { ...state, reload, cancel };
}

export interface Job {
  id: string;
  kind: string;
  state: string;
  result?: Record<string, unknown>;
  error?: string;
  error_code?: string;
}

export const TERMINAL = ["SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED"];

export async function waitJob(id: string, onUpdate: (j: Job) => void, signal: AbortSignal): Promise<Job> {
  for (;;) {
    const j = await call<Job>("GET", `/v1/jobs/${enc(id)}`, undefined, signal);
    onUpdate(j);
    if (TERMINAL.includes(j.state)) return j;
    await new Promise((r) => setTimeout(r, 700));
  }
}

export function idempotencyKey(): string {
  return "web-" + crypto.randomUUID();
}
