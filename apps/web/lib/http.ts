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
 * Downloads a binary body through fetch (the bearer token never appears in a URL).
 * Throws ApiError on a non-2xx status, so an error page is never saved as a file.
 */
export async function fetchBlob(path: string, token: string, f: typeof fetch = fetch, base: string = BASE): Promise<Blob> {
  const h: Record<string, string> = {};
  if (token) h.Authorization = `Bearer ${token}`;
  const res = await f(base + path, { method: "GET", headers: h, credentials: "omit" });
  if (!res.ok) throw await problem(res);
  return res.blob();
}
