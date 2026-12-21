/* sandboxpage.js — the sandbox settings page renderer shared by the full
   page at #/s/<id> (js/views/sandbox.js) and the floating sandbox settings
   panel over the assistant route (js/views/sandboxpanel.js, embedded mode).

   Card inventory, order and one-liners are BINDING copy from the mockup
   digest §Sandbox page (ground truth: wizard7-management3.html +
   management-v2-cards.html): Internet access · Assistant · Address ·
   Password · Add-ons · Files · Activity & logs · AMBER Stop · RED Reset ·
   RED Delete — each an icon card (36px tile + title/desc + outline
   actions), the danger trio using the card-amber/card-red variants.

   Data flow (same pattern as the dashboard, per plan decision 2):
   - GET /api/sandboxes/{id} (the detail route this task added) is the
     ONLY place the settings picture is readable; GET /api/state keeps the
     live job truth (state.jobs) and feeds ctx.setState for the header.
   - Every verb is a PATCH or a POST answering {"job": …}. The page follows
     each job over SSE (jobEventSource), disables every action while a job
     runs for this sandbox, re-reads both endpoints when it ends, and keeps
     a 5s poll while anything runs (belt for dropped SSE frames).
   - Server-true copy (verified against internal/api/sandbox_routes.go and
     pinned by its tests):
     · settings PATCH persists first; a LIVE instance answers
       {"restart":true,"job":…} — the strip narrates the bounce ("Restarting
       …") live; a stopped one answers {"restart":false} and the UI says the
       change applies at the sandbox's next start.
     · add-ons PATCH bounces a LIVE box exactly when it flips the web
       row's enabled bit (the 2026-12-02 kill-switch rule —
       internal/api/sandbox_routes.go webRowChanged): the strip narrates
       that bounce like any other. Everything else add-ons-related stays
       quiet — docker-only edits never bounce (their sync step runs
       inside Run) — and on a STOPPED box nothing bounces at all: the UI
       then says the change applies at the sandbox's next start.
     · rotate-password answers {"job":…} with NO password in the response
       (the job writes .env, then restarts); the new password is only ever
       shown by a fresh explicit Reveal (GET .../password).
     · the header Restart verb (running-only, task 11) POSTs /restart and
       answers with a job envelope of kind "restart" — the same Stop+Run
       job a live settings bounce rides — so the strip narrates the
       bounce; a 409 refusal surfaces verbatim in a toast.
     · delete answers {"ok":true,"purgeFolder":…,"job":…}; the job runs the
       delete — on done the panel toasts and goes back to #/.
     · restore-home (the Reset card's second verb) REQUIRES the sandbox
       stopped — a live one gets 409 "Stop the sandbox before restoring."
       — and runs as job kind "restore": a temporary agent-less boot, the
       backup extracted into the in-VM assistant's home (the shared project
       folder is never touched), then the VM is stopped again, leaving the
       sandbox stopped.
   - The revealed password is never state: it enters the DOM on an explicit
     click and dies on any re-render, rotation, or navigation.

   Embedded mode (the floating panel over #/s/<id>/assistant): identical
   page body and behavior, omitting ONLY the back-to-dashboard arrow and the
   "Open assistant" button (the panel has its own close control and the
   assistant is already the route behind it). Everything else — job strips,
   all cards, modals, Stop/Reset/Restore/Delete, password Reveal — is shared.

   XSS house rule: sandbox names, model names, domains and image names all
   enter the DOM through textContent; the hash-borne id is
   encodeURIComponent-bound wherever it builds a URL.
*/

import { apiFetch, getState, startJob, jobEventSource, ApiError } from "/js/api.js";
import { el, svgIcon, clear, toast, closeAllModals } from "/js/ui.js";
import { formatBytes, formatPercent } from "/js/format.js";
import { createSandboxModals } from "/js/views/sandboxmodals.js";

const AGENT_WORDS = { opencode: "OpenCode", hermes: "Hermes" };

// The thin card word for each internet mode (the picker labels with
// "(default)" live in sandboxmodals.js, shared with the wizard's words).
const MODE_CARD_WORDS = {
  "model-only": "Nothing but the model",
  sites: "Only these sites",
  all: "Everything",
};

// Job kind -> household words (same translation as the dashboard's chips).
const JOB_WORDS = {
  create: "Setting up",
  start: "Starting",
  stop: "Stopping",
  restart: "Restarting",
  reset: "Resetting",
  delete: "Deleting",
  "rotate-password": "Changing the password",
  restore: "Restoring",
};
const SERVER_WORDS = {
  pull: "pulling a Docker image",
  build: "rebuilding the system image",
  "update-check": "checking for updates",
  "update-install": "installing an update",
};

// The Address card's URL is built from the host the BROWSER already uses
// (same LAN box), never from a daemon-reported address — the dashboard's
// rule. The "Open assistant" anchor is a same-tab hash route (Task 3.2)
// and does not go through here; the assistant view builds its frame URL
// from the same rule.
function agentUrl(port) {
  return location.protocol + "//" + location.hostname + ":" + port;
}

async function copyText(text) {
  try {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // denials fall through to the legacy path below
  }
  // Final-confirm M3: the panel is served over plain HTTP on the LAN — not
  // a secure context, so navigator.clipboard is undefined for every real
  // household user. The legacy execCommand copy still works inside a click
  // gesture: a temporary off-screen textarea carries the value.
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.top = "-1000px";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    ta.setSelectionRange(0, ta.value.length);
    const ok = document.execCommand("copy");
    ta.remove();
    return !!ok;
  } catch {
    return false; // caller says so honestly if BOTH paths refuse
  }
}

export function renderSandboxPage(ctx, id, mount, { embedded = false } = {}) {
  const base = "/api/sandboxes/" + encodeURIComponent(id);

  let alive = true; // route-epoch guard: late arrivals die with the view
  const followers = new Map(); // jobId -> { es, nodes } live SSE handles (deduped)
  let pollTimer = null; // 5s belt while any job runs
  let state = ctx.state || { sandboxes: [], jobs: [] }; // live GET /api/state DTO
  let detail = null; // GET detail DTO; null until the first load lands
  let notFound = false;
  let verbError = ""; // persistent reason for the last failed verb on this page
  let pwLine = ""; // honest password-card result line (never a secret)
  let usageLatest = null; // latest per-sandbox sample from /api/monitor
  let usageTimer = null; // 10s usage refresh timer
  let usageLoading = false;
  let usageDescNode = null; // the rendered Usage card desc node

  function cleanup() {
    alive = false;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
    if (usageTimer) {
      clearTimeout(usageTimer);
      usageTimer = null;
    }
    // Security-phase-a (Task 10): modals mount on <body>, OUTSIDE this
    // view's mount — a route teardown (or a 401 swap) that only cleared the
    // mount would leave a dialog floating over the next screen. The view's
    // own cleanup owns the registry: close everything, without restoring
    // focus into openers that are being replaced.
    closeAllModals({ restoreFocus: false });
    for (const rec of followers.values()) rec.es.close();
    followers.clear();
  }

  const thinRow = () => (state.sandboxes || []).find((sb) => sb.id === id) || null;
  const isRunning = () => (detail ? detail.status === "on" : (thinRow() || {}).status === "on");

  function settings() {
    return (detail && detail.settings) || {};
  }

  function usageDesc() {
    if (!usageLatest) return "Reading usage\u2026";
    if (!usageLatest.running) return "Stopped — Disk " + formatBytes(usageLatest.diskBytes);
    return "CPU " + formatPercent(usageLatest.cpuPct) +
      " \u00b7 Memory " + formatBytes(usageLatest.memBytes) +
      " \u00b7 Disk " + formatBytes(usageLatest.diskBytes);
  }

  async function loadUsage() {
    if (!alive || usageLoading) return;
    usageLoading = true;
    usageTimer = null;
    try {
      const resp = await apiFetch("/api/monitor?window=1h");
      if (!alive) return;
      const row = (resp && Array.isArray(resp.sandboxes) ? resp.sandboxes : []).find((s) => s.id === id);
      usageLatest = row ? row.latest : null;
      if (usageDescNode && usageDescNode.isConnected) {
        usageDescNode.textContent = usageDesc();
      }
    } catch {
      // Keep the last known reading; the next poll or navigation retries.
    } finally {
      usageLoading = false;
      if (alive) {
        if (usageTimer) clearTimeout(usageTimer);
        usageTimer = setTimeout(loadUsage, 10000);
      }
    }
  }

  function ensureUsagePoll() {
    if (!usageTimer && !usageLoading) loadUsage();
  }

  // One re-read of both endpoints, then a full re-render — the single source
  // of truth after any job event, any 409 surfacing, or the 5s belt.
  async function refresh() {
    if (!alive) return;
    try {
      const [st, d] = await Promise.all([getState(), apiFetch(base)]);
      if (!alive) return;
      ctx.setState(st);
      state = st;
      detail = d;
      render();
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        // Deleted from another tab (or a bad deep link): say so and go home.
        notFound = true;
        toast("Sandbox not found.");
        location.hash = "#/";
      }
      // 401 already swapped the shell to sign-in; other errors: the next
      // belt round or navigation tries again.
    }
  }

  function activeJob() {
    return (state.jobs || []).find((j) => j.sandboxId === id) || null;
  }

  /* -------------------------- long-action strip -------------------------- */
  /* The digest's long-action pattern in page-sized form: kind word, step
     caption, progress bar, honest "you can leave this page" note, mono log
     tail. Not extracted to controls.js: the wizard's progress phase is
     create-specific (fixed step count, Try-again flow) and the dashboard's
     chip is a one-liner — this middle shape fits neither without contortion,
     so it stays local (noted in the task report). */
  function jobStrip(job) {
    const strip = el("div", "job-strip");
    strip.appendChild(el("p", null,
      (JOB_WORDS[job.kind] || "Working") + " " + (detail ? detail.name : "") + "\u2026"));
    const caption = el("p", "panel-note");
    strip.appendChild(caption);
    const bar = el("div", "progress");
    const fill = el("div", "progress-fill");
    fill.style.width = "0%";
    bar.appendChild(fill);
    strip.appendChild(bar);
    strip.appendChild(el("p", "panel-note", "You can leave this page; it keeps working."));
    const log = el("div", "log-block sb-job-log");
    strip.appendChild(log);
    follow(job, { caption, fill, log });
    return strip;
  }

  // A job reached its terminal status. Delete ends the page's reason to
  // exist: toast + home. Every other kind records an error sentence for the
  // page (persistent) and a toast, or clears it on success. Review I-1: the
  // error sentence fires for EVERY job kind, rotate-password included — a
  // failed rotate (the bounce's boot died but the secret was already
  // rewritten) must not be silent. The done line only rides rotate-password:
  // the POST never carried the password, so the card points at a fresh
  // Reveal; Reveal shows the true env either way, because it always re-GETs.
  function handleTerminal(job, snap) {
    if (!alive) return;
    if (job.kind === "delete") {
      if (snap.status === "done") {
        toast("Sandbox deleted.");
        location.hash = "#/"; // router runs our cleanup right after
      } else {
        verbError = snap.error || "The delete job failed. The sandbox is still listed.";
        toast(verbError);
        refresh();
      }
      return;
    }
    if (snap.status === "error") {
      verbError = snap.error || "The server reported an error while working on this sandbox.";
      toast(verbError);
    } else {
      verbError = "";
      if (job.kind === "rotate-password") {
        pwLine = "New password set. Reveal to see it.";
      }
    }
    refresh();
  }

  // Follow one job over SSE; on a terminal status close the stream (an open
  // EventSource auto-reconnects and would loop on terminal frames) and
  // re-read the truth. Followers are keyed by job id so re-renders update the
  // attached nodes (and repaint them from the latest snapshot) instead of
  // stacking duplicate streams, and a job that already finished before we
  // saw it (a fast memory-budget refusal) is handled from its snapshot
  // instead of being dropped.
  function follow(job, nodes) {
    if (!job || !job.id) return;
    const existing = followers.get(job.id);
    if (existing) {
      if (nodes) {
        existing.nodes = nodes;
        paintSnapshot(existing.snap, nodes);
      }
      return;
    }
    if (job.status && job.status !== "running") {
      handleTerminal(job, job);
      return;
    }
    const rec = { es: jobEventSource(job.id), nodes: nodes || null, snap: job };
    followers.set(job.id, rec);
    if (rec.nodes) paintSnapshot(rec.snap, rec.nodes);
    rec.es.onmessage = (event) => {
      if (!alive) return;
      let snap;
      try {
        snap = JSON.parse(event.data);
      } catch {
        return; // never act on a frame we cannot read
      }
      rec.snap = snap;
      if (rec.nodes) paintSnapshot(snap, rec.nodes);
      if (snap.status && snap.status !== "running") {
        rec.es.close();
        followers.delete(job.id);
        handleTerminal(job, snap);
      }
    };
    // es.onerror stays unwired: EventSource reconnects, Subscribe replays
    // the latest snapshot, and the 5s belt below is the backstop.
  }

  function paintSnapshot(snap, nodes) {
    const steps = snap.steps || [];
    const total = Math.max(1, steps.length);
    nodes.fill.style.width =
      (snap.percent > 0 ? snap.percent : Math.round(((snap.step || 0) / total) * 100)) + "%";
    nodes.caption.textContent = (snap.step || 0) > 0
      ? "Step " + snap.step + " of " + total + ": " + (steps[steps.length - 1] || "")
      : "\u2026";
    nodes.log.textContent = (snap.logs || []).join("\n");
    nodes.log.hidden = !snap.logs || snap.logs.length === 0;
    nodes.log.scrollTop = nodes.log.scrollHeight;
  }

  /* ----------------------------- PATCH verbs ---------------------------- */
  /* The PATCH tail shared by the Internet/Assistant/Add-ons modals: on a
     live instance the server bounces with restart:true + a job (state.jobs
     carries it — the refresh below renders the strip attached); otherwise
     the change simply waits for the next start, and the modal's Saved toast
     says so. Refusals (400/404/409) land in the modal's own error line,
     verbatim, and the page re-reads state to converge on who owns a job.
     Fix-round-2 review: the caller's Save button is passed in so the catch
     re-enables it — the modal mounts on document.body, so refresh()'s
     re-render CANNOT restore it, and without this a refused Save is dead
     until close/reopen (the 409 line exists precisely for retry-after-the-
     other-job-finishes). Success paths close the modal, so only the catch
     needs the re-enable. */
  async function patchSettings(body, modalHandle, line, saveButton) {
    verbError = "";
    try {
      const data = await apiFetch(base + "/settings", { method: "PATCH", body });
      if (!alive) return;
      if (data && data.restart && data.job) {
        follow(data.job, null); // a fast bounce failure must keep its reason
        modalHandle.close(); // the strip takes over the narration
      } else {
        modals.savedForNextStart();
        modalHandle.close();
      }
      refresh();
    } catch (err) {
      line.textContent = err instanceof ApiError ? err.message : "Could not reach the server.";
      line.hidden = false;
      if (saveButton) saveButton.disabled = false; // retry once the state converges
      refresh();
    }
  }

  // Shared POST-job tail for the Stop/Reset/Delete confirms: the refusal
  // sentence (the 409 "A job is already running…" text included) lands in
  // the modal, acceptance closes it and lets the strip narrate the job.
  async function runAction(button, path, body, modalHandle, line) {
    button.disabled = true;
    verbError = "";
    try {
      const job = await startJob(base + path, body);
      if (!alive) return;
      follow(job, null); // catch a terminal failure even if refresh misses it
      modalHandle.close();
      refresh(); // state.jobs carries the job: the strip renders attached
    } catch (err) {
      button.disabled = false;
      line.textContent = err instanceof ApiError ? err.message : "Could not reach the server.";
      line.hidden = false;
      refresh();
    }
  }

  // The home-backup names the Restore modal lists. The route answers
  // {"backups": […]} — BARE file names, newest first, no dates: the UI must
  // not invent any.
  function getBackups() {
    return apiFetch(base + "/home-backups").then((data) =>
      (data && Array.isArray(data.backups)) ? data.backups : []);
  }

  // The FIXED part of the instruction file this box's agent receives —
  // standing notice plus injected mapping section, server-rendered so the
  // text never lives in the browser.
  function getNotice() {
    return apiFetch(base + "/notice").then((data) =>
      (data && typeof data.notice === "string") ? data.notice : "");
  }

  const modals = createSandboxModals({
    sandboxId: id,
    sandboxName: () => (detail && detail.name) || id,
    settings,
    isRunning,
    patch: patchSettings,
    runAction,
    getBackups,
    getNotice,
  });

  /* ---------------------------- card anatomy ---------------------------- */
  function mgmtCard({ icon, title, desc, chips = null, extra = null, variant = "", actions = [] }) {
    const card = el("section", "card mgmt-card" + (variant ? " " + variant : ""));
    const tile = el("span", "icon-tile");
    tile.appendChild(svgIcon(icon));
    card.appendChild(tile);
    const body = el("div", "card-row-body");
    body.appendChild(el("span", "card-title", title));
    const descNode = el("span", "card-desc", desc);
    body.appendChild(descNode);
    if (chips) body.appendChild(chips);
    if (extra) body.appendChild(extra);
    card.appendChild(body);
    // Self-eval round 1 (Minor-1): the verbs ride in ONE group node so a
    // phone row wraps them whole (and the 640px rule right-aligns the
    // group) instead of stranding a lone verb under the icon column. An
    // empty group stays out of the flow via .card-actions:empty.
    const actionsNode = el("div", "card-actions");
    for (const action of actions) actionsNode.appendChild(action);
    card.appendChild(actionsNode);
    return { card, descNode, actionsNode };
  }

  function actionButton(label, onClick, busy) {
    const button = el("button", "btn btn-outline", label);
    button.type = "button";
    if (busy) button.disabled = true;
    button.addEventListener("click", onClick);
    return button;
  }

  /* Password card: Reveal is the only door to the secret. The fetched
     value lives in this card's closure for exactly one display (Hide, a
     set, or any re-render removes it), Copy fetches fresh for its own copy,
     Change opens the set-password modal (sandboxmodals.password), and the
     job's response carries no password — the post-job line says to Reveal
     again. */
  function passwordCard(busy) {
    const line = el("p", "result-line is-muted");
    line.hidden = !pwLine;
    if (pwLine) line.textContent = pwLine;
    const built = mgmtCard({
      icon: "key",
      title: "Password",
      desc: "••••••••••••",
      extra: line,
    });
    let shown = null; // the displayed secret (display-only, never in state)

    function hide() {
      shown = null;
      built.descNode.textContent = "••••••••••••";
      built.descNode.className = "card-desc";
      reveal.textContent = "Reveal";
    }
    function show(value) {
      shown = value;
      built.descNode.textContent = value;
      built.descNode.className = "mono-value";
      reveal.textContent = "Hide";
    }
    function report(text) {
      pwLine = text;
      line.textContent = text;
      line.hidden = false;
    }
    async function fetchPassword() {
      const data = await apiFetch(base + "/password");
      return (data && data.password) || "";
    }

    const reveal = actionButton("Reveal", async () => {
      if (shown !== null) {
        hide();
        return;
      }
      try {
        show(await fetchPassword());
      } catch (err) {
        report(err instanceof ApiError ? err.message : "Could not reach the server.");
      }
    }, false); // Reveal is a GET: a running job cannot refuse it
    const copy = actionButton("Copy", async () => {
      copy.disabled = true;
      try {
        const value = await fetchPassword();
        report(await copyText(value)
          ? "Password copied."
          : "This browser cannot copy from an insecure page. Reveal the password and copy it by hand.");
      } catch (err) {
        report(err instanceof ApiError ? err.message : "Could not reach the server.");
      } finally {
        copy.disabled = busy;
      }
    }, busy);
    // Change opens the set-password modal (two fields + Generate): the old
    // blind rotation is gone from the page — a set value is typed and
    // confirmed, and the modal's run callback owns the job narration.
    const change = actionButton("Change", () => modals.password(), busy);
    // The three verbs ride in the card's action GROUP (Minor-1): on a phone
    // the group wraps whole and right-aligns under the dots instead of
    // leaving Change as a lone left-aligned row.
    built.actionsNode.appendChild(reveal);
    built.actionsNode.appendChild(copy);
    built.actionsNode.appendChild(change);
    return built.card;
  }

  /* ------------------------------- render ------------------------------- */
  function render() {
    if (!alive || notFound) return;
    clear(mount);
    // Followers outlive a render on purpose (old strip/log nodes go stale,
    // the stream keeps listening); jobStrip() re-attaches the new nodes via
    // follow()'s job-id dedupe.
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
    // A full re-render re-hides any revealed password (the password card
    // rebuilds on its dots); the secret never survives into state.

    const running = isRunning();
    const busy = !!activeJob(); // a job for THIS sandbox gates every action
    const ready = !!detail; // every verb needs the detail DTO
    const name = (detail && detail.name) || (thinRow() || {}).name || "Sandbox";
    const port = detail ? detail.agentWebPort : (thinRow() || {}).agentWebPort;

    // Header: ← back · name · status dot · Restart (running only) · right:
    // THE one filled accent — Start while stopped (M2), Open assistant while
    // running (the management mockups' oversized accent).
    const head = el("div", "sb-head");
    if (!embedded) {
      // Full page only: the back arrow is the page's own navigation.
      const back = el("a", "back-link", "\u2190");
      back.href = "#/";
      back.setAttribute("aria-label", "Back to dashboard");
      head.appendChild(back);
    }
    head.appendChild(el("h1", "sb-name", name));
    const status = el("span", "sb-status" + (running ? " is-running" : ""));
    status.appendChild(el("span", "status-dot " + (running ? "is-live" : "is-stopped")));
    status.appendChild(el("span", null, running ? "Running" : "Stopped"));
    head.appendChild(status);
    // Restart (task 11): the spec's lifecycle verb list names start/stop/
    // restart, and until now an explicit bounce had no door of its own (it
    // only happened behind a settings PATCH). Shown ONLY while running —
    // a stopped sandbox has nothing to bounce; Start is its door. Outline
    // variant, so Open assistant stays the screen's one filled accent. The
    // route POSTs the same Stop+Run job kind "restart" that a live settings
    // bounce rides: the page's existing job strip narrates "Restarting
    // <name>…" and the busy gate disables every verb while it runs.
    if (running) {
      const restart = actionButton("Restart", async () => {
        restart.disabled = true;
        verbError = "";
        try {
          const job = await startJob(base + "/restart");
          if (!alive) return;
          follow(job, null); // catch a terminal failure even if refresh misses it
          refresh(); // state.jobs carries the job: the strip takes over
        } catch (err) {
          // 409 ("A job is already running for this sandbox. Wait for it
          // to finish.") and every other refusal surface honestly: the
          // server's own sentence in a toast, then a re-read converges on
          // who owns the job. refresh() re-creates this button, so the
          // busy gate — not a manual re-enable — owns its next state.
          verbError = err instanceof ApiError ? err.message : "Could not reach the server.";
          toast(verbError);
          refresh();
        }
      }, busy);
      restart.title = "Restarts the assistant. Nothing is lost.";
      head.appendChild(restart);
    }
    if (!running) {
      // M2 (Task 10): a stopped sandbox's own page answers "how do I get it
      // back?" — Start is the stopped header band's one filled accent (the
      // running header keeps Restart + Open assistant). Mirrors the Restart
      // handler: disabled while a job runs or the detail DTO has not landed,
      // disabled while the request is in flight, the server's own refusal
      // sentence in a toast, then a re-read that converges on the job.
      const start = el("button", "btn btn-primary sb-start", "Start");
      start.type = "button";
      start.disabled = busy || !ready;
      start.addEventListener("click", async () => {
        start.disabled = true;
        verbError = "";
        try {
          const job = await startJob(base + "/start");
          if (!alive) return;
          follow(job, null); // a fast failure must not vanish before refresh sees it
          refresh(); // state.jobs carries the job: the strip takes over
        } catch (err) {
          verbError = err instanceof ApiError ? err.message : "Could not reach the server.";
          toast(verbError);
          refresh();
        }
      });
      start.title = "Starts the sandbox.";
      head.appendChild(start);
    }
    if (!embedded && running && port) {
      // Same-tab navigation (Task 3.2): a hash anchor into the assistant
      // route, not an external URL — the hash router renders
      // js/views/assistant.js in place, no new tab and no reload. The
      // oversized filled accent (the screen's one) stays. Embedded mode
      // omits it: the assistant is already the route behind the panel.
      const open = el("a", "btn btn-primary sb-open", "Open assistant");
      open.href = "#/s/" + encodeURIComponent(id) + "/assistant";
      head.appendChild(open);
    }
    mount.appendChild(head);
    if (verbError) {
      const line = el("p", "error-line", verbError);
      line.setAttribute("role", "alert");
      mount.appendChild(line);
    }

    const jobs = state.jobs || [];

    // Server-wide jobs (empty sandboxId) block every sandbox action: say so
    // (the dashboard's honest strip, same words).
    for (const job of jobs) {
      if (job.sandboxId) continue;
      const strip = el("div", "job-strip");
      strip.appendChild(el("p", null,
        "The server is busy: " + (SERVER_WORDS[job.kind] || "working") + "\u2026"));
      strip.appendChild(el("p", "panel-note",
        "Sandboxes cannot start or stop until it finishes."));
      mount.appendChild(strip);
      follow(job, null);
    }

    // This sandbox's own job: the long-action strip, followed live.
    const job = activeJob();
    if (job) mount.appendChild(jobStrip(job));

    // Grouped by intent: the everyday cards a family member touches often
    // stay together; the destructive trio is pulled into its own, visually
    // separated group so it is never an accident (spec §Sandbox page).
    const cards = el("div", "mgmt");
    const danger = el("div", "mgmt mgmt-danger");
    const st = settings();

    // 1 · Internet access — human mode words, sites as chips.
    const siteChips = st.network_mode === "sites" && (st.domains || []).length
      ? (() => {
          const box = el("div", "chip-list");
          for (const site of st.domains) box.appendChild(el("span", "chip-item", site));
          return box;
        })()
      : null;
    cards.appendChild(mgmtCard({
      icon: "globe",
      title: "Internet access",
      desc: MODE_CARD_WORDS[st.network_mode] || "",
      chips: siteChips,
      actions: [actionButton("Change", () => modals.internet(), busy || !ready)],
    }).card);

    // 2 · Assistant.
    cards.appendChild(mgmtCard({
      icon: "robot",
      title: "Assistant",
      desc: (AGENT_WORDS[st.agent] || st.agent || "") + " \u00b7 model: " + (st.model || ""),
      actions: [actionButton("Change", () => modals.assistant(), busy || !ready)],
    }).card);

    // 3 · Address — the browser-host-built URL, shown selectable, Copy with
    // an honest word when the browser refuses (insecure origin). Review M-3:
    // the honest sentence gets its OWN line — "select the address and copy
    // it by hand" only works while the address itself stays rendered.
    const addrLine = el("p", "result-line is-muted");
    addrLine.hidden = true;
    const addrExtra = el("div");
    addrExtra.appendChild(addrLine);
    // Final confirmation m1: a stopped box's address/Copy is only useful
    // once the sandbox runs — say so on the card instead of leaving the URL
    // silent about its state.
    if (!running && port) {
      const addrHint = el("p", "panel-note", "Available while the sandbox is running.");
      addrExtra.appendChild(addrHint);
    }
    const addressCard = mgmtCard({
      icon: "plug",
      title: "Address",
      desc: port ? agentUrl(port) : "",
      extra: addrExtra,
    });
    // m8 (Task 10): the URL is the card's CONTENT, not a muted footnote —
    // ink, and it wraps token-safe so a long host/port never forces scroll.
    if (port) addressCard.descNode.classList.add("addr-url");
    const copyAddress = actionButton("Copy", async () => {
      copyAddress.disabled = true;
      const ok = await copyText(port ? agentUrl(port) : "");
      addrLine.textContent = ok
        ? "Address copied."
        : "This browser cannot copy from an insecure page. Select the address and copy it by hand.";
      addrLine.hidden = false;
      copyAddress.disabled = false;
    }, !port);
    addressCard.actionsNode.appendChild(copyAddress);
    cards.appendChild(addressCard.card);

    // 3b · Port forwarding — the declared guest ports with their SERVER-
    // RESOLVED host mappings (detail.forwardPorts); the family arithmetic
    // never lives in the browser, so a future family change cannot make
    // this card lie.
    const fwd = (detail && detail.forwardPorts) || [];
    const lanOn = (detail && detail.settings && detail.settings.forwards_lan === true) || false;
    const fwdDesc = fwd.length
      ? fwd.map((f) => f.guest + " \u2192 localhost:" + f.host).join(" \u00b7 ") +
        (lanOn ? " \u00b7 LAN" : "")
      : "None";
    cards.appendChild(mgmtCard({
      icon: "forward",
      title: "Port forwarding",
      desc: fwdDesc,
      actions: [actionButton("Manage", () => modals.ports(), busy || !ready)],
    }).card);

    // 3c · Global instructions — the fixed part (standing notice + injected
    // mapping) always installs; settings.instructions is only the operator's
    // editable appendage, so the card says whether any exists.
    const instrDesc = (st.instructions || "") === "" ? "Standard notice" : "Custom";
    cards.appendChild(mgmtCard({
      icon: "info",
      title: "Global instructions",
      desc: instrDesc,
      actions: [actionButton("Manage", () => modals.instructions(), busy || !ready)],
    }).card);

    // 4 · Password.
    cards.appendChild(passwordCard(busy));

    // 5 · Add-ons — one line naming BOTH add-ons (digest desc form). Web
    // browse is {enabled} only: no label to read, no catalog to wait for.
    const docker = (st.addons || {}).docker || {};
    const web = (st.addons || {}).web || {};
    let addonsDesc = "Docker: off";
    if (docker.enabled) {
      const n = (docker.images || []).length;
      addonsDesc = "Docker: on" + (n ? " (" + n + (n === 1 ? " image" : " images") + ")" : "");
    }
    if (web.enabled) {
      addonsDesc += " \u00b7 Web browse: on";
    } else {
      addonsDesc += " \u00b7 Web browse: off";
    }
    cards.appendChild(mgmtCard({
      icon: "whale",
      title: "Add-ons",
      desc: addonsDesc,
      actions: [actionButton("Manage", () => modals.addons(), busy || !ready)],
    }).card);

    // 5b · Usage — read-only CPU/memory/disk summary + history modal.
    const usageCard = mgmtCard({
      icon: "cpu",
      title: "Usage",
      desc: usageDesc(),
      actions: [actionButton("View history", () => modals.usage(), false)],
    });
    usageDescNode = usageCard.descNode;
    cards.appendChild(usageCard.card);

    // 6 · Files · Activity & logs — the entry to Task 6's sub-pages
    // (#/s/<id>/files, with /logs as their sibling link).
    const filesCard = mgmtCard({
      icon: "folder",
      title: "Files \u00b7 Activity & logs",
      desc: "Folder contents \u00b7 what the sandbox is doing",
    });
    const openFiles = el("a", "btn btn-outline", "Open");
    openFiles.href = "#/s/" + encodeURIComponent(id) + "/files";
    filesCard.actionsNode.appendChild(openFiles);
    cards.appendChild(filesCard.card);

    // 7 · AMBER Stop (recoverable caution, digest copy verbatim) — danger group.
    danger.appendChild(mgmtCard({
      icon: "warning",
      variant: "card-amber",
      title: "Stop sandbox",
      desc: "The assistant goes offline. Nothing is lost.",
      actions: [actionButton("Stop", () => modals.stop(), busy || !running || !ready)],
    }).card);

    // 8 · RED Reset (state gone, folder kept) — danger group. MIN-7/CAR-2
    // ruling: the card carries exactly ONE commit-weight door — "Reset" —
    // because two equal-weight red pills read as one action group with two
    // destructive doors (shots 38/71). The spec's other half of the reset
    // promise (a home backup made there is restorable from this page) rides
    // as a QUIET link at the hierarchy floor — borderless, paper ink, the
    // same weight family as the instructions modal's Reset-to-default — so
    // the card reads as one destructive verb plus one quiet alternative.
    // The modal states the route's real gate (stopped only) and lists the
    // names the server has.
    const resetCard = mgmtCard({
      icon: "list",
      variant: "card-red",
      title: "Reset to clean state",
      desc: "Your folder stays. The sandbox's working state starts over.",
      actions: [actionButton("Reset", () => modals.reset(), busy || !ready)],
    });
    const restoreDoor = el("button", "btn btn-quiet", "Restore a backup");
    restoreDoor.type = "button";
    restoreDoor.disabled = busy || !ready;
    restoreDoor.addEventListener("click", () => modals.backups());
    resetCard.actionsNode.appendChild(restoreDoor);
    danger.appendChild(resetCard.card);

    // 9 · RED Delete (asks about the folder — the modal does) — danger group.
    danger.appendChild(mgmtCard({
      icon: "warning",
      variant: "card-red",
      title: "Delete sandbox",
      desc: "Removes the sandbox. Asks what to do with the folder.",
      actions: [actionButton("Delete", () => modals.delete(), busy || !ready)],
    }).card);

    mount.appendChild(cards);
    mount.appendChild(danger);

    if (!detail) mount.appendChild(el("p", "panel-note", "Reading the sandbox\u2026"));

    ensureUsagePoll();
    if (jobs.length) pollTimer = setTimeout(refresh, 5000); // the belt
  }

  // First paint from whatever the shell already has, then the server truth.
  render();
  refresh();
  return cleanup;
}
