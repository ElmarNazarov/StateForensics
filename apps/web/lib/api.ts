"use client";

import { useCallback, useEffect, useRef, useState } from "react";

import { ApiError, BASE, closeSession, currentSession, fetchBlob, openSession, problem, sessionInit } from "./http";

export { ApiError };
// Only the session's CSRF token is kept in the tab: the session secret itself is in an
// HttpOnly cookie, and no API token is ever stored by the console.
const KEY = "sf_csrf";

/** The CSRF token of the browser session ("" when signed out). */
export function getToken(): string {
  if (typeof window === "undefined") return "";
  return window.sessionStorage.getItem(KEY) ?? "";
}

function setCSRF(t: string) {
  if (t) window.sessionStorage.setItem(KEY, t);
  else window.sessionStorage.removeItem(KEY);
  window.dispatchEvent(new Event("sf-token"));
}

/** Signs in: exchanges a personal API token once for a short-lived browser session. */
export async function signIn(token: string): Promise<void> {
  const s = await openSession(token);
  setCSRF(s.csrf_token);
}

/** Restores the session of this browser (another tab or a reload); "" when there is none. */
export async function resumeSession(): Promise<string> {
  const s = await currentSession().catch(() => null);
  setCSRF(s?.csrf_token ?? "");
  return s?.csrf_token ?? "";
}

/** Signs out: revokes the session on the server and forgets it here. */
export async function signOut(): Promise<void> {
  try {
    await closeSession(getToken());
  } finally {
    setCSRF("");
  }
}

export async function call<T>(method: string, path: string, body?: unknown, signal?: AbortSignal, headers: Record<string, string> = {}): Promise<T> {
  const res = await fetch(BASE + path, sessionInit(method, getToken(), body, signal, headers));
  if (res.status === 401 && getToken()) setCSRF(""); // session expired or revoked: show sign-in
  if (!res.ok) throw await problem(res);
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

/** GET a binary body (e.g. a bundle zip) from the API base with the session cookie. */
export function download(path: string): Promise<Blob> {
  return fetchBlob(path, "");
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
