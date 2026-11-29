/* api.js — the single API client for the whole panel.

   House rules (pinned by Task 10's browser tests and review):
   - Every request the panel makes to the API goes through this file. A view
     calling fetch()/XMLHttpRequest directly is a defect: it would skip the
     session cookie, the CSRF header, or the error envelope. (Uploads use XHR
     THROUGH this file — uploadFile() — because fetch cannot report upload
     progress; that is the one allowed XHR, and it obeys the same contract.)
   - No dynamic value ever reaches innerHTML anywhere in the panel. Server
     strings (sandbox names, model names, image names, error messages, file
     names) enter the DOM only via textContent or attribute setters. This
     file throws ApiError with the server's honest message; rendering it is
     the view's job, and views must use textContent for it.

   Transport contract (internal/api):
   - credentials: "same-origin" — session cookie "as_session" rides along.
   - Mutating methods carry "X-Requested-With: fetch"; the server rejects
     mutations without it (403 bad_request_origin, CSRF guard).
   - Errors are always {"error":{"code":"…","message":"…"}}; the message is
     operator-facing and honest, so we surface it verbatim.
   - 401 dispatches a global "asb:unauthorized" event so live views re-render
     the sign-in panel instead of piling up stale data.

   GET /api/state DTO (internal/api/state.go — keep in sync):
   {
     sandboxes: [{id, name, status: "on"|"off", agent, memory, agentWebPort}],
     golden: {present, stamp?: {hermes, opencode, built, builder}},
     server: {hostname, memAvailableMB, panelPort},
     firstRun: bool,                       // no passphrase set yet
     jobs: [{id, kind, sandboxId, status}] // running jobs only, always an array
   }

   Job DTO (jobs.Snapshot, GET /api/jobs/{id}, SSE frames, and the POST
   {"job": …} envelope — every job POST answers 200 with {"job": …}):
   {id, kind, sandboxId, status: "running"|"done"|"error",
    steps: [string], step, percent, logs: [string], error?}
*/

export class ApiError extends Error {
  constructor(status, code, message) {
    super(message || `Request failed (${status}).`);
    this.name = "ApiError";
    this.status = status;
    this.code = code || "unknown_error";
  }
}

const MUTATING = new Set(["POST", "PUT", "PATCH", "DELETE"]);

// isRawBody reports bodies the transport must hand to fetch untouched (see
// apiFetch). A Blob/File, ArrayBuffer, or typed-array view already IS the
// bytes; JSON-stringifying one would silently replace the payload with "{}".
function isRawBody(value) {
  if (typeof value === "string") return true;
  if (typeof FormData !== "undefined" && value instanceof FormData) return true;
  if (typeof Blob !== "undefined" && value instanceof Blob) return true;
  if (value instanceof ArrayBuffer) return true;
  if (ArrayBuffer.isView(value)) return true; // Uint8Array et al.
  return false;
}

export async function apiFetch(path, opts = {}) {
  const method = opts.method || "GET";
  const headers = { ...(opts.headers || {}) };
  if (MUTATING.has(method)) headers["X-Requested-With"] = "fetch";

  let body = opts.body;
  // Bodies that are already data ride to the server untouched: string,
  // FormData, Blob/File, ArrayBuffer, and typed-array views must NOT be
  // JSON-stringified (that would send "{}" in place of the file). Only
  // plain objects get JSON encoding — and then only a Content-Type the
  // caller did NOT set is defaulted to JSON. Binary callers set their own
  // Content-Type (or none, e.g. FormData where the browser adds the
  // multipart boundary).
  if (body !== undefined && !isRawBody(body)) {
    if (headers["Content-Type"] === undefined) headers["Content-Type"] = "application/json";
    body = JSON.stringify(body);
  }

  let res;
  try {
    res = await fetch(path, { method, headers, body, credentials: "same-origin" });
  } catch {
    throw new ApiError(0, "network_error", "The server is unreachable. Is it running?");
  }

  const contentType = res.headers.get("content-type") || "";
  let data = null;
  if (contentType.includes("application/json")) {
    data = await res.json().catch(() => null);
  }

  if (!res.ok) {
    if (res.status === 401) {
      window.dispatchEvent(new CustomEvent("asb:unauthorized"));
    }
    const envelope = data && data.error ? data.error : {};
    throw new ApiError(res.status, envelope.code, envelope.message);
  }
  return data;
}

export const getState = () => apiFetch("/api/state");

// startJob POSTs and unwraps the job envelope {"job": …} that every job
// route returns (buildGolden precedent, Plan B). The returned DTO is the
// full jobs.Snapshot shape documented above.
export async function startJob(path, body = {}) {
  const data = await apiFetch(path, { method: "POST", body });
  if (!data || !data.job) {
    throw new ApiError(500, "malformed_response",
      "The server started a job but did not report it. Reload and check.");
  }
  return data.job;
}

// jobEventSource opens the SSE stream for one job. Frames carry JSON-encoded
// jobs.Snapshot objects; EventSource reconnects on its own, and callers must
// close() it when the view unmounts.
export function jobEventSource(id) {
  return new EventSource("/api/jobs/" + encodeURIComponent(id) + "/events");
}

// uploadFile sends a raw body (Blob/File/ArrayBuffer/typed-array view) with
// upload progress — the plan's "fetch PUT→POST raw body with XHR progress"
// (decision 5; the real route is POST /api/sandboxes/{id}/files?path=…, so
// POST is the default and opts.method can override it). It is the ONLY
// sanctioned XMLHttpRequest in the panel and it obeys apiFetch's contract:
// same-origin cookie (XHR's default credential behavior for same-origin),
// the CSRF header on this mutating call, and the error envelope becomes an
// ApiError carrying the server's honest message. onProgress, if given, is
// called as onProgress(loaded, total) as bytes leave. The caller sets
// Content-Type through opts.headers when the route wants one; upload
// progress only exists on XHR, which is why this is not a fetch.
export function uploadFile(path, body, onProgress, opts = {}) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open(opts.method || "POST", path, true);
    xhr.setRequestHeader("X-Requested-With", "fetch");
    for (const [name, value] of Object.entries(opts.headers || {})) {
      xhr.setRequestHeader(name, value);
    }
    if (typeof onProgress === "function") {
      xhr.upload.addEventListener("progress", (event) => {
        if (event.lengthComputable) onProgress(event.loaded, event.total);
      });
    }
    xhr.addEventListener("load", () => {
      let data = null;
      try { data = JSON.parse(xhr.responseText); } catch { data = null; }
      if (xhr.status >= 400 || xhr.status === 0) {
        if (xhr.status === 401) {
          window.dispatchEvent(new CustomEvent("asb:unauthorized"));
        }
        const envelope = data && data.error ? data.error : {};
        reject(new ApiError(xhr.status, envelope.code, envelope.message));
        return;
      }
      resolve(data);
    });
    xhr.addEventListener("error", () => {
      reject(new ApiError(0, "network_error", "The server is unreachable. Is it running?"));
    });
    xhr.addEventListener("abort", () => {
      reject(new ApiError(0, "aborted", "The upload was cancelled."));
    });
    xhr.send(body);
  });
}
