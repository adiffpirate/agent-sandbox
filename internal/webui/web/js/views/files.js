/* files.js — the shared-folder browser at #/s/<id>/files (Plan C Task 6).

   Routing: the sandbox route (app.js SANDBOX_HASH) already carries the
   /files sub-hash to renderSandbox, which dispatches here with
   params = {id, sub} — this task replaced sandbox.js's honest placeholder.
   The folder being browsed is VIEW STATE, not the hash: a directory click
   re-fetches the same route with ?path= and redraws the breadcrumb.

   API facts (internal/api/files_routes.go, pinned by its tests — consumed
   only, nothing here changes the Go side):
   - GET    {base}?path=<rel> → {entries:[{name,size,modTime RFC3339,dir}],
     truncated}; an EMPTY path (no query) is the folder root; dirs first,
     then name order; dot-names, symlinked entries and escapes never
     appear (server policy); truncated:true means the listing stopped at
     the server's cap. A missing sub-folder is 404 "Folder not found"; a
     gone sandbox is 404 "Sandbox not found".
   - GET    {base}/content?path=<rel> → raw bytes. Download is a plain
     <a href>: the GET rides the same-origin session cookie, and GETs need
     no CSRF header (apiFetch only sends it on mutating methods).
   - POST   {base}?path=<rel> with the raw file body → upload. The 2 GiB
     cap answers 400 with the verbatim sentence "file too large (limit
     2 GB)" — surfaced verbatim.
   - DELETE {base}?path=<rel> → files only (a directory is a 400 with its
     own honest sentence; dirs therefore get no Delete affordance).

   Path encoding (decision, verified against the server's decode order):
   Go's r.URL.Query() PRE-DECODES the query — %XX becomes bytes AND a bare
   "+" becomes a space — and only then does filesSafePath split on "/".
   So the WHOLE joined rel path goes out as ONE form-urlencoded value via
   URLSearchParams: "/" rides as %2F (decoded back into the separator, so
   sub-folders address), a literal "+" rides as %2B (a bare
   encodeURIComponent would leave "+" bare and Go would silently turn it
   into a space — that single gap is why this is not just
   encodeURIComponent(path)), "%" rides as %25, spaces ride as "+" and
   decode back to spaces. The round trip (upload + list + download
   byte-equal + delete of a name holding "+", "%", "#", spaces and
   "<img src=x>.png") is pinned by this task's scratch-daemon smoke.

   XSS house rule (Task 10 pins the render): entry names are
   guest-authored — the assistant writes into this folder and a file may
   literally be named "<img src=x onerror=…>". Every name enters the DOM
   through textContent ONLY (el()'s text argument, never innerHTML), and
   elsewhere only through attribute setters (title). Same for the server's
   error sentences.

   Cleanup contract (app.js): sync view, async work inside, returned hook
   that drops the route-epoch guard, clears the pending upload chain's DOM
   rights, and removes the file-input change listener. An in-flight upload
   keeps running server-side (uploadFile exposes no abort), but its
   callbacks die with the guard.
*/

import { apiFetch, uploadFile, ApiError } from "/js/api.js";
import { el, clear, openModal, svgIcon } from "/js/ui.js";

/* Honest byte humanising, 1024 steps (the digest's thin type is quiet:
   "1.2 KB"); the row's title attr carries the exact byte count.
   Promotion is decided by the ROUNDED value, so 1048064..1048575 bytes
   shows "1 MB" — never the "1024 KB" the plain kb<1024 test displayed. */
function humanSize(bytes) {
  if (bytes < 1024) return bytes + " B";
  let n = bytes / 1024;
  let unit = "KB";
  if (Math.round(n) >= 1024) { n = n / 1024; unit = "MB"; }
  if (Math.round(n) >= 1024) { n = n / 1024; unit = "GB"; }
  return oneDp(n) + " " + unit;
}
function oneDp(n) {
  return n >= 10 ? String(Math.round(n)) : String(Math.round(n * 10) / 10);
}

/* Human modTime; the row's title attr keeps the raw RFC3339 string the
   server sent, so support parity survives the prettifying. */
const MONTHS = [
  "Jan", "Feb", "Mar", "Apr", "May", "Jun",
  "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
];
function humanDate(rfc) {
  const d = new Date(rfc);
  if (Number.isNaN(d.getTime())) return "";
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  return MONTHS[d.getMonth()] + " " + d.getDate() + ", " + d.getFullYear() +
    " " + hh + ":" + mm;
}

export function renderFiles(ctx, params) {
  const view = document.getElementById("view");
  clear(view);

  const id = params.id;
  const encId = encodeURIComponent(id);
  const base = "/api/sandboxes/" + encId + "/files";
  const sandboxHash = "#/s/" + encId;

  let alive = true; // route-epoch guard: late arrivals die with the view
  let segments = []; // the folder being browsed, as a list of names
  let listing = null; // last {entries, truncated} payload (dirs-first order kept)
  let listLine = ""; // honest sentence when a list GET refused (404/500/…)
  let upload = null; // {name, pct} while exactly one file uploads
  let uploadNote = null; // last finished/failed upload line (honest, one at a time)
  let listSeq = 0; // discards superseded list GETs (fast folder clicks)
  let uploadLine = null; // live text node of the progress line (onProgress writes it)
  let uploadTail = Promise.resolve(); // serialises uploads: one progress line

  const fileInput = document.createElement("input");
  fileInput.type = "file";
  fileInput.multiple = true;
  fileInput.hidden = true; // .click() still opens the picker (modern browsers)
  fileInput.addEventListener("change", onPick);

  function cleanup() {
    alive = false;
    fileInput.removeEventListener("change", onPick);
    uploadLine = null;
  }

  // One form-urlencoded value for the WHOLE joined rel path — see the
  // encoding decision at the top of this file (verified against Go's
  // pre-decoding query parse; the "+" → %2B detail is the point).
  const pathQuery = (rel) => "?" + new URLSearchParams({ path: rel }).toString();
  const joinRel = (segs, name) => (segs.length ? segs.join("/") + "/" : "") + name;

  // The sandbox page's name, from the shell's live state DTO (thin rows).
  function sandboxName() {
    const rows = (ctx.state && ctx.state.sandboxes) || [];
    return (rows.find((sb) => sb.id === id) || {}).name || "Sandbox";
  }

  /* ------------------------------- listing ------------------------------ */
  async function load() {
    const seq = ++listSeq;
    try {
      const data = await apiFetch(base + (segments.length ? pathQuery(segments.join("/")) : ""));
      if (!alive || seq !== listSeq) return;
      listing = {
        entries: (data && data.entries) || [],
        truncated: !!(data && data.truncated),
      };
      listLine = "";
      render();
    } catch (err) {
      if (!alive || seq !== listSeq) return;
      listLine = err instanceof ApiError ? err.message : "Could not reach the server.";
      render();
    }
  }

  /* -------------------------------- upload ------------------------------- */
  function onPick() {
    // Snapshot the picked Files AND the destination folder now: later
    // breadcrumb clicks must not retarget an already-queued upload.
    const picked = Array.from(fileInput.files || []);
    const dest = segments.slice();
    fileInput.value = ""; // re-picking the same file still fires change
    for (const file of picked) {
      const rel = joinRel(dest, file.name);
      uploadTail = uploadTail.then(() => uploadOne(rel, file));
    }
  }

  async function uploadOne(rel, file) {
    if (!alive) return;
    upload = { name: file.name, pct: 0 };
    uploadNote = null;
    render();
    try {
      await uploadFile(base + pathQuery(rel), file, (loaded, total) => {
        if (!alive || !upload) return;
        upload.pct = total ? Math.round((loaded / total) * 100) : 0;
        if (uploadLine) paintProgressLine(); // in place: no re-render churn
      });
      if (!alive) return;
      uploadNote = { ok: true, text: "Uploaded " + file.name + "." };
    } catch (err) {
      if (!alive) return;
      // The server's refusal verbatim — the over-cap case reads exactly
      // "<name>: file too large (limit 2 GB)".
      uploadNote = {
        ok: false,
        text: file.name + ": " + (err instanceof ApiError ? err.message : "The upload failed."),
      };
    }
    upload = null;
    load(); // state converges: the listing re-reads after every upload
  }

  function paintProgressLine() {
    if (uploadLine && upload) {
      uploadLine.textContent = "Uploading " + upload.name + " \u2014 " + upload.pct + "%";
    }
  }

  /* -------------------------------- delete ------------------------------- */
  function confirmDelete(entry) {
    const rel = joinRel(segments, entry.name);
    const line = el("p", "card-desc");
    line.textContent = "Removes " + entry.name + " from the folder. This cannot be undone.";
    const modal = openModal({
      title: "Delete file",
      variant: "card-red",
      body: line,
      actions: [
        (() => {
          // Final-gate D1: inside the red card only the commit verb wears red.
          const cancel = el("button", "btn btn-outline btn-cancel-neutral", "Cancel");
          cancel.type = "button";
          cancel.addEventListener("click", () => modal.close());
          return cancel;
        })(),
        (() => {
          const go = el("button", "btn btn-danger-outline", "Delete");
          go.type = "button";
          go.addEventListener("click", async () => {
            go.disabled = true;
            try {
              await apiFetch(base + pathQuery(rel), { method: "DELETE" });
              modal.close();
              load(); // the listing re-reads: state converges
            } catch (err) {
              // e.g. the entry raced away ("File not found") — the server's
              // honest sentence, verbatim, then the re-read converges.
              line.textContent = err instanceof ApiError ? err.message : "Could not reach the server.";
              go.disabled = false;
              load();
            }
          });
          return go;
        })(),
      ],
    });
  }

  /* ------------------------------- render ------------------------------- */
  function render() {
    if (!alive) return;
    clear(view);
    uploadLine = null;

    // Header: ← back to the sandbox page · "Files" · quiet sibling link.
    const head = el("div", "sb-head");
    const back = el("a", "back-link", "\u2190");
    back.href = sandboxHash;
    back.setAttribute("aria-label", "Back to the sandbox page");
    head.appendChild(back);
    head.appendChild(el("h1", "sb-name", "Files"));
    const logsLink = el("a", "btn btn-outline sb-side", "Activity & logs");
    logsLink.href = sandboxHash + "/logs";
    head.appendChild(logsLink);
    view.appendChild(head);

    // Breadcrumb: sandbox name (the way back to the sandbox page) then the
    // folder trail — "Folder" is the root, each segment clicks to it.
    const crumb = el("div", "crumb");
    const nameLink = el("a", null, sandboxName());
    nameLink.href = sandboxHash;
    crumb.appendChild(nameLink);
    const trail = [{ label: "Project folder", depth: 0 }];
    segments.forEach((seg, i) => trail.push({ label: seg, depth: i + 1 }));
    trail.forEach((item, i) => {
      crumb.appendChild(el("span", "crumb-sep", "\u203a"));
      if (i === trail.length - 1) {
        crumb.appendChild(el("span", "crumb-current", item.label));
      } else {
        const button = el("button", "crumb-btn", item.label);
        button.type = "button";
        button.addEventListener("click", () => goToDate(item.depth));
        crumb.appendChild(button);
      }
    });
    view.appendChild(crumb);

    // Toolbar: Upload is THE filled accent on this screen (digest's
    // orange-once); Refresh and the (hidden) picker stay outline/quiet.
    const tools = el("div", "files-toolbar");
    const uploadBtn = el("button", "btn btn-primary", "Upload");
    uploadBtn.type = "button";
    uploadBtn.addEventListener("click", () => fileInput.click());
    tools.appendChild(uploadBtn);
    const refresh = el("button", "btn btn-outline", "Refresh");
    refresh.type = "button";
    refresh.addEventListener("click", load);
    tools.appendChild(refresh);
    tools.appendChild(fileInput);
    view.appendChild(tools);

    // Per-file upload progress / result line (mono, honest percent).
    if (upload) {
      uploadLine = el("p", "file-progress");
      paintProgressLine();
      view.appendChild(uploadLine);
    } else if (uploadNote) {
      view.appendChild(el("p", "result-line " + (uploadNote.ok ? "is-ok" : "is-bad"), uploadNote.text));
    }

    if (listLine) {
      // Honest refusal line + the ways out that can help (the server's
      // sentence says which folder went missing).
      view.appendChild(el("p", "error-line", listLine));
      const row = el("div", "actions");
      if (segments.length) {
        const rootBtn = el("button", "btn btn-outline", "Open the folder root");
        rootBtn.type = "button";
        rootBtn.addEventListener("click", () => goToDate(0));
        row.appendChild(rootBtn);
      }
      const home = el("a", "btn btn-outline", "Back to dashboard");
      home.href = "#/";
      row.appendChild(home);
      view.appendChild(row);
      return;
    }

    if (!listing) {
      view.appendChild(el("p", "panel-note", "Reading the folder\u2026"));
      return;
    }

    if (!listing.entries.length) {
      // Empty screens invite action (spec copy rule): one honest line, no pitch.
      view.appendChild(el("p", "panel-note",
        "Nothing here yet. Upload a file to share it with the assistant."));
    } else {
      for (const entry of listing.entries) view.appendChild(fileRow(entry));
    }
    if (listing.truncated) {
      view.appendChild(el("p", "panel-note",
        "Showing the first " + listing.entries.length +
        " entries. Use the assistant to work with the rest."));
    }
  }

  function goToDate(depth) {
    segments = segments.slice(0, depth);
    listing = null;
    render();
    load();
  }

  function fileRow(entry) {
    const row = el("div", "file-row");
    if (entry.dir) {
      // Dirs click into ?path= (view state, not the hash). No Delete: the
      // route refuses directories with its own honest sentence, so the UI
      // never offers a guaranteed refusal. Final-review m11: the folder row
      // carries the folder glyph — the row reads as a place you go INTO,
      // not a file with a dead "—" in its size column. The glyph rides
      // INSIDE the name button (one tap target, the button's text stays the
      // folder name for the harness and assistive tech).
      const nameBtn = el("button", "name-btn");
      const glyph = el("span", "file-folder-icon");
      glyph.setAttribute("aria-hidden", "true");
      glyph.appendChild(svgIcon("folder"));
      nameBtn.appendChild(glyph);
      nameBtn.appendChild(document.createTextNode(entry.name));
      nameBtn.type = "button";
      nameBtn.setAttribute("aria-label", "Open folder " + entry.name);
      nameBtn.addEventListener("click", () => {
        segments.push(entry.name);
        listing = null;
        render();
        load();
      });
      row.appendChild(nameBtn);
    } else {
      // Guest-authored name: textContent only (Task 10 renders-pin this).
      row.appendChild(el("span", "file-name", entry.name));
    }

    // Folders get no size (a directory's byte count means nothing) — the
    // empty cell keeps the size/time columns aligned; files carry the
    // humanised size and the exact byte count in the title. The quiet meta
    // pair rides ONE node so the phone grid (MIN-5/CAR-1) can place it
    // under the name while the verbs stay on the name row.
    const meta = el("div", "file-meta");
    const size = el("span", "file-size", entry.dir ? "" : humanSize(entry.size));
    if (!entry.dir) size.title = entry.size + " bytes";
    meta.appendChild(size);

    const when = el("span", "file-time", humanDate(entry.modTime));
    when.title = entry.modTime; // raw RFC3339 stays readable to support
    meta.appendChild(when);
    row.appendChild(meta);

    if (!entry.dir) {
      const acts = el("div", "file-actions");
      const download = el("a", "btn btn-outline btn-sm", "Download");
      download.href = base + "/content" + pathQuery(joinRel(segments, entry.name));
      download.setAttribute("download", ""); // plain anchor: the GET carries the cookie
      acts.appendChild(download);
      // m9: the destructive verb wears the danger outline — Download's
      // plain outline and Delete's red outline must never read identical.
      const del = el("button", "btn btn-danger-outline btn-sm", "Delete");
      del.type = "button";
      del.addEventListener("click", () => confirmDelete(entry));
      acts.appendChild(del);
      row.appendChild(acts);
    }
    return row;
  }

  // First paint from the shell's picture, then the server truth.
  render();
  load();
  return cleanup;
}
