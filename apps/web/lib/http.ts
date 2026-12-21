// Framework-free HTTP helpers shared by the React hooks in api.ts (kept free of React so
// they can be unit-tested with node --test).

// Same-origin by default: the Go API serves this bundle. NEXT_PUBLIC_SF_API is for `next dev`.
export const BASE = (process.env.NEXT_PUBLIC_SF_API ?? "").replace(/\/+$/, "");

export class ApiError extends Error {
  status: number;
  code: string;
  detail: string;
  requestId: string;
  fields: Record<string, string>;
  constructor(status: number, code: string, detail: string, requestId = "", fields: Record<string, string> = {}) {
    super(`${code}: ${detail}`);
    this.status = status;
    this.code = code;
    this.detail = detail;
    this.requestId = requestId;
    this.fields = fields;
  }
}

/**
 * TanStack Query key for a GET path: one element per path segment (kept URL-encoded), then
 * the query string as an order-insensitive record. A sub-resource's key therefore starts with
 * its parent's key, so invalidating `/v1/projects/p/findings/f1` also refreshes that
 * finding's graph, timeline and hypotheses.
 */
export function queryKeyOf(path: string): (string | Record<string, string>)[] {
  const [p, q] = path.split("?", 2);
  const key: (string | Record<string, string>)[] = p.split("/").filter(Boolean);
  if (q) {
    const params = new URLSearchParams(q);
    const rec: Record<string, string> = {};
    for (const k of [...new Set(params.keys())].sort()) rec[k] = params.getAll(k).join(",");
    key.push(rec);
  }
  return key;
}

type RandomSource = Pick<Crypto, "getRandomValues"> & { randomUUID?: () => string };

/**
 * Idempotency-Key for job-creating requests. crypto.randomUUID exists only in secure
 * contexts (HTTPS or localhost); an install reached over plain HTTP by host name has only
 * getRandomValues, so fall back to 128 random bits rendered as a UUID.
 */
export function idempotencyKey(rand: RandomSource = globalThis.crypto): string {
  if (typeof rand.randomUUID === "function") return "web-" + rand.randomUUID();
  const b = rand.getRandomValues(new Uint8Array(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const h = [...b].map((x) => x.toString(16).padStart(2, "0")).join("");
  return `web-${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

/** Turns a non-2xx response (problem+json or anything else) into an ApiError. */
export async function problem(res: Response): Promise<ApiError> {
  let p: { code?: string; detail?: string; request_id?: string; fields?: Record<string, string> } = {};
  try {
    p = await res.json();
  } catch {
    /* not JSON */
  }
  return new ApiError(res.status, p.code ?? "INTERNAL_ERROR", p.detail ?? res.statusText, p.request_id ?? "", p.fields ?? {});
}

/**
 * Downloads a binary body through fetch (no credential ever appears in a URL). With a token
 * it is sent as a bearer header; without one the browser session cookie is used.
 * Throws ApiError on a non-2xx status, so an error page is never saved as a file.
 */
export async function fetchBlob(path: string, token: string, f: typeof fetch = fetch, base: string = BASE): Promise<Blob> {
  const h: Record<string, string> = {};
  if (token) h.Authorization = `Bearer ${token}`;
  const res = await f(base + path, { method: "GET", headers: h, credentials: token ? "omit" : "same-origin" });
  if (!res.ok) throw await problem(res);
  return res.blob();
}

// ---- browser sessions --------------------------------------------------------------------
// The console never keeps an API token. Signing in exchanges a personal token (or, later, an
// identity-provider sign-in) once for a short-lived session held in an HttpOnly,
// SameSite=Strict cookie the page cannot read. State-changing requests carry the session's
// CSRF token in this header; the CSRF token alone is useless without the cookie.

export const CSRF_HEADER = "X-SF-CSRF";

export interface Session {
  id: string;
  subject: string;
  projects?: string[];
  expires_at: string;
  csrf_token: string;
}

const SAFE = new Set(["GET", "HEAD", "OPTIONS"]);

/** RequestInit for a cookie-authenticated API call: same-origin credentials, CSRF on writes. */
export function sessionInit(method: string, csrf: string, body?: unknown, signal?: AbortSignal, headers: Record<string, string> = {}): RequestInit {
  const h: Record<string, string> = { Accept: "application/json", ...headers };
  if (body !== undefined) h["Content-Type"] = "application/json";
  if (!SAFE.has(method.toUpperCase()) && csrf) h[CSRF_HEADER] = csrf;
  return { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body), signal, credentials: "same-origin" };
}

/** Exchanges a personal API token for a browser session; the token is used for this one request. */
export async function openSession(token: string, f: typeof fetch = fetch, base: string = BASE): Promise<Session> {
  const res = await f(base + "/v1/sessions", {
    method: "POST",
    headers: { Accept: "application/json", "Content-Type": "application/json", Authorization: `Bearer ${token}` },
    body: "{}",
    credentials: "same-origin",
  });
  if (!res.ok) throw await problem(res);
  return (await res.json()) as Session;
}

/** The current session (from the cookie), or null when there is none. */
export async function currentSession(f: typeof fetch = fetch, base: string = BASE): Promise<Session | null> {
  const res = await f(base + "/v1/sessions/current", { method: "GET", headers: { Accept: "application/json" }, credentials: "same-origin" });
  if (res.status === 401 || res.status === 404) return null;
  if (!res.ok) throw await problem(res);
  return (await res.json()) as Session;
}

/** Ends the session server-side (revokes it and clears the cookie). */
export async function closeSession(csrf: string, f: typeof fetch = fetch, base: string = BASE): Promise<void> {
  const res = await f(base + "/v1/sessions/current", sessionInit("DELETE", csrf));
  if (!res.ok && res.status !== 401) throw await problem(res);
}
