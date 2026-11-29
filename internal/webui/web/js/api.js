/* api.js — the single API client for the whole panel.

   House rules (pinned by Task 10's browser tests and review):
   - Every fetch the panel makes goes through this file. A view calling
     fetch() directly is a defect: it would skip the session cookie, the
     CSRF header, or the error envelope.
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

export async function apiFetch(path, opts = {}) {
  const method = opts.method || "GET";
  const headers = { ...(opts.headers || {}) };
  if (MUTATING.has(method)) headers["X-Requested-With"] = "fetch";

  let body = opts.body;
  if (body !== undefined && typeof body !== "string" && !(body instanceof FormData)) {
    headers["Content-Type"] = "application/json";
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
