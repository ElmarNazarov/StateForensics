"use client";

import { useCallback, useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";

import { ApiError, BASE, fetchBlob, problem, queryKeyOf } from "./http";
import { queryClient } from "./query";

export { ApiError };
const KEY = "sf_token";

export function getToken(): string {
  if (typeof window === "undefined") return "";
  return window.sessionStorage.getItem(KEY) ?? "";
}

export function setToken(t: string) {
  if (t) window.sessionStorage.setItem(KEY, t);
  else window.sessionStorage.removeItem(KEY);
  // Cached responses belong to the previous principal: never show them to the next one.
  queryClient.clear();
  window.dispatchEvent(new Event("sf-token"));
}

export async function call<T>(method: string, path: string, body?: unknown, signal?: AbortSignal, headers: Record<string, string> = {}): Promise<T> {
  const h: Record<string, string> = { Accept: "application/json", ...headers };
  const tok = getToken();
  if (tok) h.Authorization = `Bearer ${tok}`;
  if (body !== undefined) h["Content-Type"] = "application/json";
  const res = await fetch(BASE + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body), signal, credentials: "omit" });
  if (!res.ok) throw await problem(res);
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

/** GET a binary body (e.g. a bundle zip) from the API base; throws ApiError on failure. */
export function download(path: string): Promise<Blob> {
  return fetchBlob(path, getToken());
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

/**
 * GET through TanStack Query: cached per path (see queryKeyOf), aborted on unmount or path
 * change, with an explicit cancel for slow requests and reload for retry.
 */
export function useGet<T>(path: string | null): Loaded<T> {
  const qc = useQueryClient();
  const [cancelled, setCancelled] = useState(false);
  const key = path ? queryKeyOf(path) : ["disabled"];
  const q = useQuery<T, Error>({
    queryKey: key,
    queryFn: ({ signal }) => call<T>("GET", path!, undefined, signal),
    enabled: !!path,
    // Paging or filtering the same resource keeps the previous rows on screen while loading.
    placeholderData: (prev, prevQuery) => (prevQuery && samePathBase(prevQuery.queryKey, key) ? prev : undefined),
  });
  useEffect(() => setCancelled(false), [path]);
  const { refetch } = q;
  const reload = useCallback(() => {
    setCancelled(false);
    void refetch();
  }, [refetch]);
  const cancel = useCallback(() => {
    if (!path) return;
    setCancelled(true);
    void qc.cancelQueries({ queryKey: queryKeyOf(path), exact: true });
  }, [qc, path]);
  let error: ApiError | undefined;
  if (q.error) error = q.error instanceof ApiError ? q.error : new ApiError(0, "NETWORK", String(q.error));
  else if (cancelled && q.data === undefined && !q.isFetching) error = new ApiError(0, "CANCELLED", "request cancelled");
  return { data: q.data, error, loading: !!path && q.isFetching, reload, cancel };
}

function samePathBase(a: readonly unknown[], b: readonly unknown[]): boolean {
  const strip = (k: readonly unknown[]) => k.filter((x) => typeof x === "string").join("/");
  return strip(a) === strip(b);
}

/** Marks a resource and everything below it stale (e.g. a finding and its graph). */
export function useInvalidate(): (path: string) => Promise<void> {
  const qc = useQueryClient();
  return useCallback((path: string) => qc.invalidateQueries({ queryKey: queryKeyOf(path) }), [qc]);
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

export { idempotencyKey } from "./http";
