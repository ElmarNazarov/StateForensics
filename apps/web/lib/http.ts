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
