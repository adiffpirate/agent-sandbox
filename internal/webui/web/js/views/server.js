/* server.js — the #/server This-server page (Plan C Tasks 7+8): the seven
   cards, the Rebuild dialog, the Docker image manager, the model change
   dialog, the passphrase change dialog, the About & updates flow, and the
   inline long-action block.

   Card inventory, order and one-liners are BINDING copy from the mockup
   digest §This server (ground truth: this-server.html): System image · The
   model · Docker images · Household passphrase · Health & diagnostics ·
   About & updates — each the same icon-card anatomy as the sandbox page
   (36px tile + title/desc + outline actions). Task 10 re-weights the
   hierarchy: affirmative commits are the filled accent (Check for updates
   on the card, Save/Change/Install inside the dialogs) while the card doors
   and dismissals stay outline — the digest's "orange once per screen"
   rhythm survives because only one filled verb rides the card stack.
   Plan E adds one card to that inventory, Web browse,
   right after Docker images: read-only, no verbs (the pipe boots and stops
   with the sandbox add-on toggles, never from this page).

   First-run checklist (spec Goals: "the 'This server' page doubles as the
   setup checklist"): cards never disappear. A card whose fact is not set yet
   renders muted with a hollow dot and says what is missing, so a fresh
   machine reads the page top-down as the order of work (image → model →
   images → passphrase → health), and each card lights up (filled dot, real
   values) as its prerequisite is met.

   Data flow (same pattern as the dashboard and the sandbox page, per plan
   decision 2 — and the cleanup contract from app.js):
   - GET /api/state is the job truth (state.jobs, running only): a job with an
     EMPTY sandboxId is server-wide (kind build/pull/update-check/
     update-install) and gets the digest's
     long-action block inline on this page — header, progress bar, step
     caption with the binding "usually takes 15–25 minutes…" duration for a
     rebuild, and the mono log tail — followed over SSE and re-attached on
     reload purely from state.jobs. There is no cancel route for a build or a
     pull, so the block says honestly that it cannot be cancelled rather than
     showing the mockup's Cancel affordance.
   - GET /api/server/diagnostics (prereqs, golden stamp, disk, RAM, version),
     GET /api/server/model (host, port, keySet — never the key), GET
     /api/server/docker/images ({"available":…, "images":[…]}), GET
     /api/server/web-service ({"available":…, "services":[{name,state,
     image}…] | "error":sentence}, always a 200), GET /api/server/model/list
     (the endpoint probe) feed the cards.
   - POST /api/server/update {"action":"check"|"install"} (Plan C Task 8)
     queues a global-barrier job (kind update-check/update-install, empty
     sandboxId) with the standard {"job":…} envelope, so the inline block
     narrates it and it re-attaches on reload like every other long action.
     The check's verdict is cached server-side and surfaces in the
     diagnostics "update" section: {current, latest?, upToDate, checkedAt?}
     — latest and checkedAt stay absent until a check has succeeded. The
     About card renders the version line, the Check for updates verb, and
     once a check found a newer release "Latest: vX · this server runs vY"
     plus Install update (amber confirm: the server restarts for a few
     seconds, sandboxes keep running). A dev build says "Development
     build — no update check." with Check disabled — the honest verdict
     the check job itself gives if asked. Install refusals ("Check for an
     update first.", "This version is already the latest.") surface in the
     dialog's error line.
   - POST /api/server/build answers 409 sandboxes_running naming the running
     sandboxes unless stopAll is sent: the dialog surfaces that sentence
     verbatim and reveals the second verb "Stop them and rebuild" (spec:
     "refuses while any sandbox runs, after offering to stop them"). A 409
     job_running — another global job, or a sandbox job holding the barrier —
     surfaces its sentence the same way.
   - POST /api/server/change-passphrase {current, next}: verified against the
     stored hash; the caller's own session survives, every other browser's
     session is revoked, and the card states exactly that.
   - POST /api/server/model REPLACES the endpoint key wholesale, so an empty
     key field CLEARS a key that is set (pinned by TestModelSaveEmptyKeyClears
     in internal/api). The dialog cannot read the key back — the panel never
     ships it to the browser — so the dialog says plainly what an empty field
     does.
   - The Rebuild dialog's advanced section edits the agent version pins. The
     server accepts both spellings per field (internal/api buildPins):
     opencode_pin/openCodePin, opencode_target/openCodeTarget,
     hermes_pin/hermesPin, hermes_webui_pin/hermesWebuiPin. We send the
     camelCase ones, and ONLY the fields the operator typed: an omitted field
     keeps the configured pin, while an explicit "" clears it for that build.
     Pins are per-build and are never persisted.

   XSS house rule as everywhere: version strings, pin values, image names,
   prereq names/help, sandbox names in the 409 sentence and every server
   error message enter the DOM through el()/textContent only.
*/

import { apiFetch, getState, startJob, jobEventSource, ApiError } from "/js/api.js";
import { el, svgIcon, clear, openModal, toast } from "/js/ui.js";

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

// The digest's long-action header words, and the done words for the toast
// (same word through flow and toast).
const JOB_HEAD = {
  build: "Rebuilding system image",
  pull: "Pulling a Docker image",
  "update-check": "Checking for updates",
  "update-install": "Installing the update",
  "update-branch-check": "Checking the tracked branch",
  "update-branch-upgrade": "Upgrading from the tracked branch",
};
const JOB_DONE = {
  build: "System image rebuilt.",
  pull: "Docker image pulled.",
  "update-check": "Update check finished.",
  "update-install": "Update installed \u2014 the server restarts.",
  "update-branch-check": "Branch check finished.",
  "update-branch-upgrade": "Upgrade installed \u2014 the server restarts.",
};
// Sandbox-owned jobs, for the honest "what else is happening here" strip.
const SANDBOX_WORDS = {
  create: "Setting up",
  start: "Starting",
  stop: "Stopping",
  restart: "Restarting",
  reset: "Resetting",
  delete: "Deleting",
  "rotate-password": "Changing the password",
  restore: "Restoring",
};

// The API's availability sentence for a server with no Docker daemon, kept in
// sync with internal/api dockerAbsentSentence (its contract wording).
const DOCKER_ABSENT = "this server has no Docker daemon running \u2014 the Docker add-on needs it.";

// The web-service route's one gate sentence, kept in sync with internal/api
// webServiceAbsentSentence (same contract pattern; the body usually carries
// the server's own copy — this is the fallback it falls back to).
const WEB_SERVICE_ABSENT = "this server has no Docker daemon running \u2014 web browse needs it.";

function errorLine() {
  const line = el("p", "error-line");
  line.hidden = true;
  line.setAttribute("role", "alert");
  return line;
}

function statusLine() {
  const line = el("p", "result-line is-muted");
  line.hidden = true;
  line.setAttribute("role", "status");
  return line;
}

function button(label, variant) {
  const node = el("button", "btn " + variant, label);
  node.type = "button";
  return node;
}

// field builds one labelled input. A password input is never handed a stored
// value, because the panel never reads a secret back.
function field(labelText, type, placeholder) {
  const node = el("label", "field");
  node.appendChild(el("span", "field-label", labelText));
  const input = document.createElement("input");
  input.type = type;
  input.autocomplete = "off";
  if (placeholder) input.placeholder = placeholder;
  node.appendChild(input);
  return { node, input };
}

function checkbox(labelText, checked) {
  const input = document.createElement("input");
  input.type = "checkbox";
  input.checked = checked;
  const label = el("label", "img-row");
  label.appendChild(input);
  label.appendChild(el("span", null, labelText));
  return { label, input };
}

// humanDate turns the stamp's built= value into a readable date. The Go
// builder writes RFC3339; if a value does not parse we show it verbatim —
// an odd string from the stamp file beats a wrong pretty one.
function humanDate(raw) {
  if (!raw) return "";
  const when = new Date(raw);
  if (Number.isNaN(when.getTime())) return raw;
  return MONTHS[when.getUTCMonth()] + " " + when.getUTCDate() + ", " + when.getUTCFullYear();
}

// mb reads megabytes the way an operator counts them: gigabytes with one
// decimal above 1 GB, megabytes below.
function mb(total) {
  if (typeof total !== "number" || !Number.isFinite(total)) return "?";
  if (Math.abs(total) >= 1024) {
    const gb = total / 1024;
    return (gb >= 10 ? Math.round(gb) : Math.round(gb * 10) / 10) + " GB";
  }
  return Math.round(total) + " MB";
}

function message(err) {
  return err instanceof ApiError ? err.message : "Could not reach the server.";
}

export function renderServer(ctx) {
  const view = document.getElementById("view");
  clear(view);

  let alive = true; // route-epoch guard: late arrivals die with the view
  const sources = []; // live EventSource handles (all closed by cleanup)
  let pollTimer = null; // 5s belt while any job runs

  let state = ctx.state || { sandboxes: [], jobs: [] }; // GET /api/state DTO
  let diag = null; // GET /api/server/diagnostics DTO
  let endpoint = null; // GET /api/server/model DTO {modelHost, modelPort, keySet}
  let catalog = null; // GET /api/server/docker/images DTO
  let webState = null; // GET /api/server/web-service DTO {available, services[], error}
  let probe = null; // {answered, text}: the model/list verdict
  let probing = false;
  let modelLine = null; // {kind, text}: the last Test result
  let passLine = null; // {kind, text}: the last passphrase-change result
  let catalogLoading = false;
  let webLoading = false;

  function cleanup() {
    alive = false;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }
    for (const es of sources) es.close();
    sources.length = 0;
  }

  /* ------------------------------ loading ------------------------------ */
  // One re-read of state, then a full re-render: the single source of truth
  // after any job event, any 409 surfacing, or the 5s belt.
  async function loadState() {
    if (!alive) return;
    try {
      const st = await getState();
      if (!alive) return;
      ctx.setState(st);
      state = st;
      render();
    } catch {
      // 401 already swapped the shell to sign-in; other errors: the next
      // belt round or the next navigation tries again.
    }
  }

  async function loadDetails() {
    if (!alive) return;
    try {
      const [d, ep] = await Promise.all([
        apiFetch("/api/server/diagnostics"),
        apiFetch("/api/server/model"),
      ]);
      if (!alive) return;
      diag = d;
      endpoint = ep;
      render();
    } catch {
      // The cards keep their honest "not read yet" lines; the belt or a
      // navigation retries.
    }
  }

  async function loadCatalog() {
    if (catalogLoading) return;
    catalogLoading = true;
    try {
      const data = await apiFetch("/api/server/docker/images");
      if (alive) catalog = data || { available: false, error: DOCKER_ABSENT };
    } catch (err) {
      if (alive) catalog = { available: false, error: message(err) };
    }
    catalogLoading = false;
    if (alive) render();
  }

  // The route is honest 200 in both branches (internal/api webService):
  // services when the host can run the pipe, one error sentence when it
  // cannot. A failed FETCH is our error, never the contract sentence.
  async function loadWebService() {
    if (webLoading) return;
    webLoading = true;
    try {
      const data = await apiFetch("/api/server/web-service");
      if (alive) webState = data || { available: false, error: WEB_SERVICE_ABSENT };
    } catch (err) {
      if (alive) webState = { available: false, error: message(err) };
    }
    webLoading = false;
    if (alive) render();
  }

  // The model/list probe answers {"models":[…]} when the endpoint speaks and
  // {"manual":true} when it does not (unset or silent — the route does not
  // tell the two apart, so the line says only what the probe found).
  async function loadProbe() {
    if (probing) return;
    probing = true;
    let verdict;
    try {
      const data = await apiFetch("/api/server/model/list");
      if (data && Array.isArray(data.models)) {
        const n = data.models.length;
        verdict = { answered: true, text: "Answers \u00b7 " + n + (n === 1 ? " model" : " models") + " listed." };
      } else {
        verdict = { answered: false, text: "The endpoint is not answering." };
      }
    } catch {
      verdict = { answered: false, text: "The endpoint is not answering." };
    }
    probing = false;
    if (!alive) return;
    probe = verdict;
    render();
  }

  /* -------------------------- long-action block ------------------------- */
  /* The digest's long-action pattern, mounted inline (not in a modal):
     header + progress bar + step caption + mono log tail. */
  function jobBlock(job) {
    const block = el("div", "job-strip srv-job");
    block.appendChild(el("h2", "card-title", JOB_HEAD[job.kind] || "Working"));
    const caption = el("p", "panel-note");
    block.appendChild(caption);
    const bar = el("div", "progress");
    const fill = el("div", "progress-fill");
    fill.style.width = "0%";
    bar.appendChild(fill);
    block.appendChild(bar);
    block.appendChild(el("p", "panel-note",
      "You can leave this page; it keeps working." +
      (job.kind === "build" ? " A rebuild cannot be cancelled once it starts." : "")));
    block.appendChild(el("p", "panel-note",
      "Sandboxes cannot start or stop until it finishes."));
    const log = el("div", "log-block srv-job-log");
    log.hidden = true;
    block.appendChild(log);
    follow(job, { caption, fill, log, kind: job.kind });
    return block;
  }

  // Follow one job over SSE; on a terminal status close the stream (an open
  // EventSource auto-reconnects and would loop on terminal frames), say what
  // happened, and re-read the truth.
  function follow(job, nodes) {
    const es = jobEventSource(job.id);
    sources.push(es);
    es.onmessage = (event) => {
      if (!alive) return;
      let snap;
      try {
        snap = JSON.parse(event.data);
      } catch {
        return; // never act on a frame we cannot read
      }
      if (nodes) paintSnapshot(snap, nodes);
      if (snap.status && snap.status !== "running") {
        es.close();
        if (snap.status === "error") {
          toast(snap.error || "The server reported an error while working.");
        } else if (JOB_DONE[job.kind]) {
          toast(JOB_DONE[job.kind]);
        }
        loadState();
        if (job.kind === "pull") {
          catalog = null;
          loadCatalog(); // the pool changed
        }
        if (job.kind === "update-check" || job.kind === "update-install" ||
            job.kind === "update-branch-check" || job.kind === "update-branch-upgrade") {
          loadDetails(); // the About card re-reads its verdict (and version)
        }
      }
    };
    // es.onerror stays unwired: EventSource reconnects, Subscribe replays the
    // latest snapshot, and the 5s belt is the backstop.
  }

  function paintSnapshot(snap, nodes) {
    const steps = snap.steps || [];
    const total = Math.max(1, steps.length);
    nodes.fill.style.width =
      (snap.percent > 0 ? snap.percent : Math.round(((snap.step || 0) / total) * 100)) + "%";
    const last = steps.length ? steps[steps.length - 1] : "";
    nodes.caption.textContent = (snap.step || 0) > 0
      ? "Step " + snap.step + " of " + total + ": " + last +
        (nodes.kind === "build" ? " \u2014 usually takes 15\u201325 minutes." : ".")
      : "\u2026";
    nodes.log.textContent = (snap.logs || []).join("\n");
    nodes.log.hidden = !snap.logs || snap.logs.length === 0;
    nodes.log.scrollTop = nodes.log.scrollHeight;
  }

  /* ------------------------------- verbs ------------------------------- */
  // Every job POST ends the same way: the refusal sentence (the 409s
  // included) stays in the dialog, acceptance closes it and lets the inline
  // block narrate the job.
  async function runJob(dialog, path, body, line, buttons) {
    for (const b of buttons) b.disabled = true;
    try {
      await startJob(path, body);
      if (!alive) return;
      dialog.close();
      loadState();
    } catch (err) {
      for (const b of buttons) b.disabled = false;
      line.textContent = message(err);
      line.hidden = false;
      loadState(); // our picture may be stale: converge on who owns a job
      return err;
    }
    return null;
  }

  /* ----------------------------- the cards ----------------------------- */
  function mgmtCard({ icon, title, desc, descClass = "", dot = null, word = "", chips = null, extra = null, actions = [] }) {
    const card = el("section", "card mgmt-card");
    const tile = el("span", "icon-tile");
    tile.appendChild(svgIcon(icon));
    card.appendChild(tile);
    const body = el("div", "card-row-body");
    // The checklist signal rides next to the title, not trailing the action
    // buttons — a lone circle after a button reads as a loading spinner, and
    // next to the title it clearly marks THIS card's configured/not-yet
    // state. Task 10 (m7): the dot alone read as decoration, so it rides
    // inside a state chip WITH a clear word — the chip is the signal, the
    // dot only carries the hue.
    const titleRow = el("div", "card-title-row");
    titleRow.appendChild(el("span", "card-title", title));
    if (dot) {
      const chip = el("span", "state-chip" + (dot === "is-live" ? " is-done" : ""));
      chip.appendChild(el("span", "status-dot " + dot));
      if (word) chip.appendChild(el("span", null, word));
      titleRow.appendChild(chip);
    }
    body.appendChild(titleRow);
    const descNode = el("span", "card-desc" + (descClass ? " " + descClass : ""), desc);
    // An empty desc (e.g. the absent-golden branch, whose whole message lives
    // in `extra`) must not leave a blank flex row.
    if (desc) body.appendChild(descNode);
    if (chips) body.appendChild(chips);
    if (extra) body.appendChild(extra);
    // Final-review m5: a card whose body carries the service rows (Web
    // browse) is taller than its 40px icon — the row's centering floated the
    // tile beside the service rows instead of the title. Those cards
    // top-align the icon with the title row.
    if (extra && extra.querySelector(".detail-row")) {
      card.classList.add("mgmt-card-rows");
    }
    card.appendChild(body);
    // Self-eval round 1 (Minor-1): same action GROUP as the sandbox page's
    // mgmtCard — on a phone the verbs wrap whole and right-align instead of
    // stranding a lone verb (the model card's Change) under the icon column.
    const actionsNode = el("div", "card-actions");
    for (const action of actions) actionsNode.appendChild(action);
    card.appendChild(actionsNode);
    return { card, descNode, actionsNode };
  }

  function actionButton(label, onClick, busy) {
    const node = button(label, "btn-outline");
    if (busy) node.disabled = true;
    node.addEventListener("click", onClick);
    return node;
  }

  // The checklist signal: a filled dot is set, a hollow one is not yet.
  const doneDot = (ok) => (ok ? "is-live" : "is-stopped");

  function serverJobRunning() {
    return (state.jobs || []).some((j) => !j.sandboxId);
  }

  function golden() {
    return (diag && diag.golden) || (state && state.golden) || {};
  }

  function systemImageCard() {
    const goldenState = golden();
    const stamp = goldenState.stamp || null;
    const built = goldenState.present && stamp;
    const parts = [];
    if (built) parts.push("Built " + humanDate(stamp.built));
    if (built && stamp.opencode) parts.push("OpenCode " + stamp.opencode);
    if (built && stamp.hermes) parts.push("Hermes " + stamp.hermes);
    const extra = el("div");
    if (!goldenState.present) {
      extra.appendChild(el("p", "panel-note",
        "No system image yet \u2014 a sandbox cannot start until one is built. A build takes 15\u201325 minutes."));
    } else if (!stamp) {
      // The server says an image exists but could not read its provenance.
      extra.appendChild(el("p", "panel-note", "The build stamp file could not be read."));
    } else if (stamp.built && humanDate(stamp.built) === stamp.built) {
      // Not a date we can read: say which string the server gave us.
      extra.appendChild(el("p", "panel-note", "The build date is recorded as \u201c" + stamp.built + "\u201d."));
    }
    return mgmtCard({
      icon: "cpu",
      title: "System image",
      // Absent golden: desc stays empty — the full honest sentence (and build
      // time) in `extra` is the only line, so the opener isn't said twice.
      desc: built ? parts.join(" \u00b7 ")
        : goldenState.present ? "System image present \u2014 its build record could not be read." : "",
      dot: doneDot(!!goldenState.present),
      word: goldenState.present ? "Ready" : "Not built",
      extra,
      // Interim D-1: the card's door is labelled by the fact it acts on —
      // "Build" while no image exists (the first-build door the reviewers
      // saw mislabelled "Rebuild" beside "Not built"), "Rebuild" once one
      // does. The click semantics are identical: the same rebuildDialog().
      actions: [actionButton(goldenState.present ? "Rebuild" : "Build", () => rebuildDialog(), serverJobRunning())],
    }).card;
  }

  function modelCard() {
    const ep = endpoint;
    const host = ep && ep.modelHost ? ep.modelHost : "";
    const port = ep && ep.modelPort ? ep.modelPort : 0;
    const set = !!(host && port);
    const chips = ep && ep.keySet ? chipBox(["key set"]) : null;
    const extra = el("div");
    // Final-review m4: with NO endpoint configured there is nothing to probe
    // — the old code printed "The endpoint is not answering." beside "No
    // model endpoint set yet.", implying a failed probe of a configured
    // endpoint. The probe line (asking… + verdict) exists only once an
    // endpoint is set.
    if (set) {
      const probeLine = statusLine();
      if (probe) {
        probeLine.className = "result-line " + (probe.answered ? "is-ok" : "is-muted");
        probeLine.textContent = probing ? "Asking the model endpoint\u2026" : probe.text;
        probeLine.hidden = false;
      } else {
        probeLine.textContent = "Asking the model endpoint\u2026";
        probeLine.hidden = false;
      }
      extra.appendChild(probeLine);
    }
    if (modelLine) {
      const line = el("p", "result-line " + modelLine.kind, modelLine.text);
      line.setAttribute("role", "status");
      extra.appendChild(line);
    }
    return mgmtCard({
      icon: "plug",
      title: "The model",
      desc: set ? host + ":" + port : "No model endpoint set yet.",
      dot: doneDot(set),
      word: set ? "Ready" : "Not set",
      chips,
      extra,
      actions: [
        actionButton("Test", async () => {
          modelLine = { kind: "is-muted", text: "Testing the saved endpoint\u2026" };
          render();
          try {
            await apiFetch("/api/server/model/test", { method: "POST" });
            modelLine = { kind: "is-ok", text: "Reached the model endpoint." };
          } catch (err) {
            modelLine = { kind: "is-bad", text: message(err) };
          }
          if (!alive) return;
          probe = null;
          loadProbe();
        }, !set),
        actionButton("Change", () => modelDialog(), false),
      ],
    }).card;
  }

  function dockerCard() {
    let desc = "Reading the server\u2019s image list\u2026";
    let ok = false;
    if (catalog) {
      if (catalog.available) {
        const n = (catalog.images || []).length;
        desc = n === 0 ? "No images on this server yet." : n + (n === 1 ? " image" : " images") + " available for sandboxes";
        ok = n > 0;
      } else {
        desc = catalog.error || DOCKER_ABSENT;
      }
    }
    return mgmtCard({
      icon: "whale",
      title: "Docker images",
      desc,
      dot: catalog ? doneDot(ok) : null,
      word: catalog ? (ok ? "Ready" : "Not ready") : "",
      actions: [actionButton("Manage", () => dockerDialog(), false)],
    }).card;
  }

  // The Plan E web-service state card: read-only facts about the three host
  // containers the web browse add-on boots (names and docker states come
  // from the route, never hardcoded here). No verbs and no dialog: booting
  // and stopping belong to the sandbox's Add-ons toggles. A hollow dot
  // simply states the plain fact that no part of the pipe runs right now.
  function webServiceCard() {
    let desc = "Reading the server\u2019s web services\u2026";
    let running = false;
    const extra = el("div");
    if (webState) {
      if (webState.available) {
        desc = "Containers on this server that the web browse add-on uses.";
        for (const svc of webState.services || []) {
          const row = el("div", "detail-row");
          row.appendChild(el("span", "detail-name", svc.name || "?"));
          // Final-gate M2: Docker's raw "exited" reads as jargon on a
          // household card — the plain word is "stopped"; other states stay
          // as the daemon reports them honestly.
          const plainState = svc.state === "exited" ? "stopped" : (svc.state || "?");
          row.appendChild(el("span", "detail-state" + (svc.state === "running" ? " is-ok" : ""), plainState));
          extra.appendChild(row);
        }
        running = (webState.services || []).some((svc) => svc.state === "running");
      } else {
        desc = webState.error || WEB_SERVICE_ABSENT; // the route's sentence, verbatim
      }
    }
    return mgmtCard({
      icon: "globe",
      title: "Web browse",
      desc,
      dot: webState ? doneDot(running) : null,
      word: webState ? (running ? "Running" : "Idle") : "",
      extra,
    }).card;
  }

  function passphraseCard() {
    const extra = el("div");
    if (passLine) {
      const line = el("p", "result-line " + passLine.kind, passLine.text);
      line.setAttribute("role", "status");
      extra.appendChild(line);
    }
    return mgmtCard({
      icon: "key",
      title: "Household passphrase",
      desc: "The one password for this page",
      dot: doneDot(true), // this page is behind it: it is always set here
      word: "Set",
      extra,
      actions: [actionButton("Change", () => passphraseDialog(), false)],
    }).card;
  }

  // The prereq rows split three ways: everything, the failures that matter
  // (advisory failures like docker are optional: only the add-on needs it).
  function prereqRows() {
    const rows = (diag && diag.prereqs) || [];
    return {
      all: rows,
      failing: rows.filter((row) => !row.ok && !row.advisory),
      advisory: rows.filter((row) => !row.ok && row.advisory),
    };
  }

  function healthCard() {
    if (!diag) {
      return mgmtCard({
        icon: "list",
        title: "Health & diagnostics",
        desc: "Reading the server\u2019s report\u2026",
        actions: [actionButton("Details", () => detailsDialog(), false)],
      }).card;
    }
    const rows = prereqRows();
    const kvm = rows.all.find((row) => row.name === "/dev/kvm");
    const green = rows.failing.length === 0;
    const desc = green
      ? "All good \u2014 " + (kvm && kvm.ok ? "KVM, " : "") +
        "disk " + mb(diag.diskFreeMB) + " free, RAM " + mb(diag.memAvailableMB) + " free"
      : rows.failing.length + (rows.failing.length === 1 ? " check" : " checks") + " not ready";
    const extra = el("div");
    for (const row of rows.failing) {
      extra.appendChild(el("p", "card-problem", row.name + " \u2014 " + row.help));
    }
    if (green && rows.advisory.length) {
      extra.appendChild(el("p", "panel-note",
        rows.advisory.map((row) => row.name).join(", ") + " not found (optional)."));
    }
    // Final-review m7: the verdict line names KVM without saying what it is.
    // The pinned sentence stays verbatim; the plain gloss rides beside it.
    if (green && kvm && kvm.ok) {
      extra.appendChild(el("p", "panel-note",
        "KVM is hardware virtualization \u2014 each sandbox runs in its own isolated machine on this server."));
    }
    return mgmtCard({
      icon: "list",
      title: "Health & diagnostics",
      desc,
      descClass: green ? "is-ok" : "is-bad",
      dot: doneDot(green),
      word: green ? "Healthy" : "Needs attention",
      extra,
      actions: [actionButton("Details", () => detailsDialog(), false)],
    }).card;
  }

  function aboutCard() {
    // The About & updates card (Plan C Task 8). The version line is the
    // daemon's real build stamp (diagnostics "version"); the update verdict
    // comes from the diagnostics "update" section, which the server fills
    // only after a successful check job. A dev build cannot compare itself
    // against a release, so the card says that and Check stays disabled —
    // the same verdict the check job gives when forced.
    const version = diag && diag.version ? diag.version : "unknown";
    const dev = !!(diag && diag.version === "dev");
    const upd = (diag && diag.update) || null;
    // The branch-tracking surface rides the deploy manifest (install.sh
    // --dev writes it): when present the card tracks THAT branch instead of
    // the release channel — a dev build cannot compare itself against a
    // release, but it can compare itself against origin/<tracked branch>.
    const br = diag && diag.branch ? diag.branch : null;
    const hasBranch = !!(br && br.branch);
    const extra = el("div");
    const line = errorLine();
    if (hasBranch) {
      extra.appendChild(el("p", "panel-note", "Tracked branch: " + br.branch + " @ " + br.commit));
      if (br.errText) {
        extra.appendChild(el("p", "result-line", "Branch check failed: " + br.errText));
      } else if (!br.checkedAt) {
        extra.appendChild(el("p", "panel-note", "Not checked against the branch yet."));
      } else if (!br.behind) {
        const verdict = el("p", "result-line is-ok", "Up to date with origin/" + br.branch + ".");
        verdict.setAttribute("role", "status");
        extra.appendChild(verdict);
      } else {
        const verdict = el("p", "result-line",
          (br.behind === 1 ? "1 commit behind on origin/" : br.behind + " commits behind on origin/") +
          br.branch + " \u2014 this server runs " + br.commit + ".");
        verdict.setAttribute("role", "status");
        extra.appendChild(verdict);
      }
    } else if (dev) {
      extra.appendChild(el("p", "panel-note", "Development build \u2014 no update check."));
    } else if (upd && upd.latest) {
      if (upd.upToDate) {
        const verdict = el("p", "result-line is-ok", "This is the latest version.");
        verdict.setAttribute("role", "status");
        extra.appendChild(verdict);
      } else {
        const verdict = el("p", "result-line",
          "Latest: " + upd.latest + " \u00b7 this server runs " + upd.current);
        verdict.setAttribute("role", "status");
        extra.appendChild(verdict);
      }
    } else if (diag) {
      extra.appendChild(el("p", "panel-note", "Not checked for updates yet."));
    } else {
      extra.appendChild(el("p", "panel-note", "Reading the server\u2019s version\u2026"));
    }
    extra.appendChild(line);

    const actions = [];
    if (hasBranch) {
      // The branch flow's affirmative verb — filled, like the release flow's.
      const checkBranch = button("Check branch", "btn-primary");
      checkBranch.disabled = serverJobRunning();
      checkBranch.addEventListener("click", async () => {
        checkBranch.disabled = true;
        try {
          await startJob("/api/server/update", { action: "branch-check" });
          if (!alive) return;
          line.hidden = true;
          loadState(); // the inline block narrates the job; the belt lands the verdict
        } catch (err) {
          if (!alive) return;
          checkBranch.disabled = serverJobRunning();
          line.textContent = message(err);
          line.hidden = false;
          loadState();
        }
      });
      actions.push(checkBranch);
      // The swap verb appears only on evidence: a successful check that found
      // commits behind. Its commit lives behind an amber confirm (below).
      if (br.checkedAt && br.behind > 0) {
        const upgrade = button("Upgrade now", "btn-outline");
        upgrade.disabled = serverJobRunning();
        upgrade.addEventListener("click", () => upgradeDialog(br));
        actions.push(upgrade);
      }
    } else {
      // M3 (Task 10): Check for updates is the update flow's affirmative
      // verb — filled. (Install update on the card stays a door into its
      // amber confirm; the confirm's commit is the filled verb there.)
      const check = button("Check for updates", "btn-primary");
      check.disabled = dev || serverJobRunning();
      check.addEventListener("click", async () => {
        check.disabled = true;
        try {
          await startJob("/api/server/update", { action: "check" });
          if (!alive) return;
          line.hidden = true;
          loadState(); // the inline block narrates the job; the belt lands the verdict
        } catch (err) {
          if (!alive) return;
          check.disabled = dev || serverJobRunning();
          line.textContent = message(err);
          line.hidden = false;
          loadState();
        }
      });
      actions.push(check);

      if (!dev && upd && upd.latest && !upd.upToDate) {
        const install = button("Install update", "btn-outline");
        install.disabled = serverJobRunning();
        install.addEventListener("click", () => installDialog(upd));
        actions.push(install);
      }
    }
    return mgmtCard({
      icon: "info",
      title: "About & updates",
      desc: "app " + version,
      extra,
      actions,
    }).card;
  }

  /* Install update: the amber card semantics — a restart pause, not data
     loss. The VMs live in separate processes (qemu is started detached,
     the host helpers are pidfile-tracked daemons) and the unit's
     KillMode=process leaves them running across the daemon's restart; the
     panel re-reads them from pidfiles when the server is back. Every
     sentence here says only what that means. */
  function installDialog(upd) {
    const line = errorLine();
    const body = [
      el("p", "card-desc", "Install " + upd.latest + " on this server (it now runs " + upd.current + ")."),
      el("p", "panel-note",
        "The download is checked against the release\u2019s SHA256SUMS.txt before anything is replaced. A mismatch changes nothing."),
      el("p", "panel-note",
        "The server restarts for a few seconds; sandboxes keep running \u2014 their VMs are separate processes. The panel reconnects them once the server is back."),
      el("p", "panel-note", "While the update runs, rebuilds, pulls and sandbox start/stop wait."),
      line,
    ];
    let dialog = null;
    // Final-gate D1: inside the amber card only the commit verb wears amber.
    const cancel = button("Cancel", "btn-outline btn-cancel-neutral");
    cancel.addEventListener("click", () => dialog.close());
    const go = button("Install update", "btn-primary");
    go.addEventListener("click", () =>
      runJob(dialog, "/api/server/update", { action: "install" }, line, [go]));
    dialog = openModal({ title: "Install the update", variant: "card-amber", body, actions: [cancel, go] });
  }

  /* Upgrade from the tracked branch: the same amber semantics as the release
     install — a restart pause, not data loss. The engine's rails are said
     out loud here: fast-forward only, a clean checkout required (your
     uncommitted work is never touched), atomic swap, sandboxes keep
     running across the restart. */
  function upgradeDialog(br) {
    const line = errorLine();
    const body = [
      el("p", "card-desc", "Upgrade from " + br.branch + " in " + br.checkout + "."),
      el("p", "panel-note",
        "The checkout is pulled fast-forward only and must be clean — uncommitted work is never touched. The daemon is rebuilt there and the new binary is swapped in atomically; a dirty tree or a refused fast-forward changes nothing."),
      el("p", "panel-note",
        "The server restarts for a few seconds; sandboxes keep running — their VMs are separate processes. The panel reconnects them once the server is back."),
      el("p", "panel-note", "While the upgrade runs, rebuilds, pulls and sandbox start/stop wait."),
      line,
    ];
    let dialog = null;
    // Inside the amber card only the commit verb wears amber-family weight:
    // the commit is btn-primary like every other confirm; Cancel stays
    // neutral (final-gate D1).
    const cancel = button("Cancel", "btn-outline btn-cancel-neutral");
    cancel.addEventListener("click", () => dialog.close());
    const go = button("Upgrade now", "btn-primary");
    go.addEventListener("click", () =>
      runJob(dialog, "/api/server/update", { action: "branch-upgrade" }, line, [go]));
    dialog = openModal({ title: "Upgrade from " + br.branch, variant: "card-amber", body, actions: [cancel, go] });
  }

  function chipBox(labels) {
    const box = el("div", "chip-list");
    for (const label of labels) box.appendChild(el("span", "chip-item", label));
    return box;
  }

  /* ------------------------------- modals ------------------------------ */
  /* Rebuild: the spec §Rebuild semantics in the operator's own words, the
     backup-first checkbox (default ON), and the pins advanced section. The
     wipe sentence describes exactly what runBuild does: it stops every
     sandbox, builds a new image, and then erases each sandbox's session
     image and UEFI vars — folders, settings and passwords untouched. */
  function rebuildDialog() {
    const stamp = golden().stamp || null;
    const line = errorLine();
    const backup = checkbox("Back up every sandbox\u2019s assistant home first", true);
    const pins = {
      opencode: field("OpenCode version", "text", "keep what is configured"),
      hermes: field("Hermes version", "text", "keep what is configured"),
      webui: field("hermes-webui version", "text", "keep what is configured"),
    };
    const advanced = el("details", "advanced");
    advanced.appendChild(el("summary", null, "Agent version pins for this build"));
    advanced.appendChild(el("p", "panel-note",
      "Only this build uses what you type here. What is configured stays configured."));
    if (stamp) {
      const last = [];
      if (stamp.opencode) last.push("OpenCode " + stamp.opencode);
      if (stamp.hermes) last.push("Hermes " + stamp.hermes);
      if (last.length) advanced.appendChild(el("p", "panel-note", "The image now installed uses " + last.join(" \u00b7 ") + "."));
    }
    for (const entry of [pins.opencode, pins.hermes, pins.webui]) advanced.appendChild(entry.node);

    let dialog = null;
    // Final-gate D1: inside the red card only the commit verb wears red.
    const cancel = button("Cancel", "btn-outline btn-cancel-neutral");
    cancel.addEventListener("click", () => dialog.close());
    // RES-2: the dialog wears the door's word. The card's label is
    // conditional on the image's presence (interim D-1: "Build" beside
    // "Not built", "Rebuild" beside "Ready"), so the title and the commit
    // follow the same fact — an operator who just clicked "Build" is no
    // longer told "Rebuild". The refusal's secondary verb and its offer
    // sentence carry the same word.
    const goldenState = golden();
    const verb = goldenState.present ? "Rebuild" : "Build";
    const firstBuild = !goldenState.present && ((state.sandboxes || []).length === 0);
    const stopThemLabel = goldenState.present ? "Stop them and rebuild" : "Stop them and build";
    // The second verb the spec asks for ("refuses while any sandbox runs,
    // after offering to stop them"): both stay hidden until the server
    // refuses, and the server's own sentence (which names the sandboxes)
    // stays visible in `line` as the reason.
    const stopThem = button(stopThemLabel, "btn-danger-outline");
    stopThem.hidden = true;
    const offer = el("p", "panel-note", "Choose \u201c" + stopThemLabel + "\u201d to stop them and carry on.");
    offer.hidden = true;
    const go = button(verb, firstBuild ? "btn-primary" : "btn-danger-outline");

    // First build on a fresh server (no image, no sandboxes): nothing is
    // being replaced, so the dialog speaks plainly and neutrally instead of
    // wearing replacement-first destructive framing (final-review B7). Once
    // an image exists or sandboxes do, the warning copy and red paper stay.
    const body = firstBuild ? [
      el("p", "card-desc", "Builds the system image every sandbox starts from."),
      el("p", "panel-note", "It takes 15\u201325 minutes. Nothing on this server is erased."),
      advanced,
      line,
      offer,
    ] : [
      el("p", "card-desc", "Every sandbox starts fresh from the new image on its next start."),
      // Final-review m7: "VM working state" gets its plain gloss — the state
      // lives inside the sandbox's own machine — beside the exact fact.
      el("p", "panel-note",
        "Each sandbox\u2019s VM working state \u2014 the assistants\u2019 in-VM homes and memory, everything inside the sandbox\u2019s own machine \u2014 is replaced. Shared folders, settings and passwords are untouched."),
      backup.label,
      el("p", "panel-note", "The backup holds the assistant\u2019s own files, not your folder. The three newest backups are kept."),
      el("p", "panel-note", "Every sandbox is stopped while the image builds. It takes 15\u201325 minutes."),
      advanced,
      line,
      offer,
    ];

    function buildBody(all) {
      const pinsBody = {};
      const typed = [
        ["openCodePin", pins.opencode.input.value],
        ["hermesPin", pins.hermes.input.value],
        ["hermesWebuiPin", pins.webui.input.value],
      ];
      for (const [name, value] of typed) {
        // An omitted field keeps the configured pin; sending "" would clear
        // it for this build (internal/api buildPins), so blank fields stay out.
        if (value.trim() !== "") pinsBody[name] = value.trim();
      }
      return { pins: pinsBody, backupFirst: backup.input.checked, stopAll: all };
    }

    go.addEventListener("click", async () => {
      const err = await runJob(dialog, "/api/server/build", buildBody(false), line, [go, stopThem]);
      if (err instanceof ApiError && err.code === "sandboxes_running") {
        // The refusal sentence names the running sandboxes; the verb that
        // fixes it appears next to it.
        stopThem.hidden = false;
        offer.hidden = false;
        stopThem.focus();
      }
    });
    stopThem.addEventListener("click", () =>
      runJob(dialog, "/api/server/build", buildBody(true), line, [go, stopThem]));

    dialog = openModal({ title: verb + " the system image", variant: firstBuild ? "" : "card-red", body, actions: [cancel, stopThem, go] });
  }

  function modelDialog() {
    const ep = endpoint || {};
    const host = field("Host", "text", "192.168.1.20");
    host.input.value = ep.modelHost || "";
    host.input.autocomplete = "on";
    const port = field("Port", "text", "8000");
    port.input.value = ep.modelPort ? String(ep.modelPort) : "";
    port.input.inputMode = "numeric";
    const key = field("API key", "password", "");
    key.input.autocomplete = "new-password"; // never re-populated
    const line = errorLine();
    const body = [
      el("p", "card-desc", "The OpenAI-compatible server every sandbox\u2019s assistant talks to."),
      host.node,
      port.node,
      key.node,
      el("p", "panel-note",
        "The panel never reads the key back, so this field starts empty. Saving with it empty stores no key" +
        (ep.keySet ? " \u2014 a key is set now, so type it again to keep it." : ".")),
      line,
    ];
    let dialog = null;
    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => dialog.close());
    const save = button("Save", "btn-primary");
    // The POST replaces the key wholesale (saveModel), and the panel cannot
    // read a set key back to hand it over untouched — so leaving the field
    // empty means "no key". That is worth one deliberate confirmation
    // instead of one accidental click.
    let armedToClear = false;
    save.addEventListener("click", async () => {
      if (ep.keySet && key.input.value === "" && !armedToClear) {
        armedToClear = true;
        line.textContent = "No key typed, and a key is set now. Saving clears it. Press Save again to confirm.";
        line.hidden = false;
        return;
      }
      save.disabled = true;
      try {
        await apiFetch("/api/server/model", {
          method: "POST",
          body: {
            host: host.input.value.trim(),
            port: Number(port.input.value) || 0, // 0 -> the server's own port refusal
            key: key.input.value,
          },
        });
        if (!alive) return;
        dialog.close();
        toast("Model endpoint saved.");
        probe = null;
        modelLine = null;
        loadDetails();
        loadProbe();
      } catch (err) {
        save.disabled = false;
        line.textContent = message(err);
        line.hidden = false;
      }
    });
    dialog = openModal({ title: "The model", body, actions: [cancel, save] });
  }

  function passphraseDialog() {
    const current = field("Current passphrase", "password", "");
    current.input.autocomplete = "current-password";
    const next = field("New passphrase", "password", "");
    next.input.autocomplete = "new-password";
    const repeat = field("Repeat new passphrase", "password", "");
    repeat.input.autocomplete = "new-password";
    const line = errorLine();
    const body = [
      el("p", "card-desc", "The one password for this page"),
      el("p", "panel-note", "Everyone who knows it manages every sandbox on this server."),
      current.node,
      next.node,
      repeat.node,
      el("p", "panel-note",
        "This page stays signed in. Every other browser has to sign in again with the new passphrase."),
      line,
    ];
    let dialog = null;
    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => dialog.close());
    const save = button("Change", "btn-primary");
    async function change() {
      if (save.disabled) return; // an Enter keypress can only join a finished save
      line.hidden = true;
      if (next.input.value !== repeat.input.value) {
        line.textContent = "The two passphrases do not match.";
        line.hidden = false;
        return;
      }
      save.disabled = true;
      try {
        await apiFetch("/api/server/change-passphrase", {
          method: "POST",
          body: { current: current.input.value, next: next.input.value },
        });
        if (!alive) return;
        dialog.close();
        passLine = {
          kind: "is-ok",
          text: "Passphrase changed. This page stays signed in; every other browser has to sign in again.",
        };
        toast("Passphrase changed.");
        render();
      } catch (err) {
        save.disabled = false;
        line.textContent = message(err);
        line.hidden = false;
      }
    }
    save.addEventListener("click", change);
    for (const entry of [current, next, repeat]) {
      entry.input.addEventListener("keydown", (event) => {
        if (event.key === "Enter") change();
      });
    }
    dialog = openModal({ title: "Household passphrase", body, actions: [cancel, save] });
  }

  function dockerDialog() {
    const line = errorLine();
    const image = field("Image name", "text", "e.g. python:3.12");
    const pool = el("div"); // the catalog part, redrawn when the probe lands

    function catalogRows() {
      const box = el("div", "addon-picker");
      if (!catalog) {
        box.appendChild(el("p", "panel-note", "Reading the server\u2019s image list\u2026"));
        return box;
      }
      if (!catalog.available) {
        // The API's contract sentence, verbatim.
        box.appendChild(el("p", "result-line is-muted", catalog.error || DOCKER_ABSENT));
        return box;
      }
      if (!catalog.images || catalog.images.length === 0) {
        box.appendChild(el("p", "panel-note", "No images on this server yet. Pull one by name below."));
        return box;
      }
      const list = el("div", "img-list");
      for (const img of catalog.images) {
        const row = el("div", "img-row");
        row.appendChild(el("span", "img-name", img.name));
        row.appendChild(el("span", "img-size", img.size || ""));
        list.appendChild(row);
      }
      // Final-review m12: the list is bounded (~6 rows) and scrolls inside
      // its frame — without a cue the hidden rows are invisible. The count
      // label says what the list holds, and tells the operator to scroll
      // when there is more below the fold.
      const n = catalog.images.length;
      box.appendChild(el("p", "panel-note",
        n + (n === 1 ? " image" : " images") + (n > 6 ? " \u2014 scroll for more." : " available.")));
      box.appendChild(list);
      return box;
    }

    function paint() {
      if (!dialog || !dialog.node.isConnected) return; // the probe can land late
      clear(pool);
      pool.appendChild(catalogRows());
    }

    const pullRow = el("div", "wiz-inline");
    pullRow.appendChild(image.node);
    const pull = button("Pull", "btn-primary");
    pullRow.appendChild(pull);

    pull.addEventListener("click", async () => {
      const name = image.input.value.trim();
      if (name === "") {
        line.textContent = "Type an image name first, for example python:3.12.";
        line.hidden = false;
        return;
      }
      await runJob(dialog, "/api/server/docker/pull", { image: name }, line, [pull]);
      // Accepted: the dialog is closed and the page's block narrates the
      // pull, whose end re-reads the catalog. Refused: the sentence stays
      // here, and the catalog we show may be stale, so re-read it too.
      catalog = null;
      loadCatalog();
    });

    let dialog = null;
    const close = button("Close", "btn-outline");
    close.addEventListener("click", () => dialog.close());
    dialog = openModal({
      title: "Docker images",
      body: [
        el("p", "card-desc", "The images on this server a sandbox\u2019s Docker add-on can pick from."),
        pool,
        pullRow,
        el("p", "panel-note",
          "A pull runs here on the server. While it runs, a rebuild cannot start and sandboxes cannot start or stop."),
        // Final-review m7: "root-equivalent" gets its plain gloss — the same
        // power as the server itself — beside the exact fact.
        el("p", "panel-note",
          "Docker on the host is root-equivalent \u2014 the same power as the server itself: an image a sandbox is given runs with the server\u2019s Docker privileges."),
        line,
      ],
      actions: [close],
    });
    paint();
    if (!catalog && !catalogLoading) loadCatalog();
  }

  function detailsDialog() {
    const rows = prereqRows();
    const body = [];
    if (!diag) {
      body.push(el("p", "panel-note", "The server\u2019s report has not been read yet. Close and open this again."));
    } else {
      body.push(el("p", "card-desc",
        "disk " + mb(diag.diskFreeMB) + " free \u00b7 RAM " + mb(diag.memAvailableMB) + " free \u00b7 app " + (diag.version || "unknown") + (diag.version === "dev" ? " (development build)" : "")));
      // m6 (Task 10): failures FIRST — they are the only rows that matter —
      // and red stays reserved for them; advisory failures are muted facts
      // (optional: only the Docker add-on needs docker).
      for (const row of rows.failing) {
        const entry = el("div", "detail-row");
        entry.appendChild(el("span", "detail-name", row.name));
        entry.appendChild(el("span", "detail-state is-bad", "missing"));
        entry.appendChild(el("span", "detail-help", row.help));
        body.push(entry);
      }
      for (const row of rows.advisory) {
        const entry = el("div", "detail-row");
        entry.appendChild(el("span", "detail-name", row.name));
        entry.appendChild(el("span", "detail-state", "not found (optional)"));
        if (row.help) entry.appendChild(el("span", "detail-help", row.help));
        body.push(entry);
      }
      // Passing prerequisites as a compact chip cloud instead of an 18-row
      // wall: one glance says "everything else is ready".
      const passing = rows.all.filter((row) => row.ok);
      if (passing.length) {
        body.push(el("p", "panel-note", "Ready:"));
        body.push(chipBox(passing.map((row) => row.name)));
        // Final-review m7: the cloud is a wall of the server's own
        // identifiers — one plain sentence says what those names ARE, and
        // every identifier stays.
        body.push(el("p", "panel-note",
          "Each name is one check on this server \u2014 /dev/kvm is hardware virtualization, and the others are the tools needed to build the system image and run a sandbox."));
      }
      body.push(el("p", "panel-note",
        "Only the Docker add-on needs Docker; everything else is required to build the system image and run a sandbox."));
    }
    let dialog = null;
    const close = button("Close", "btn-outline");
    close.addEventListener("click", () => dialog.close());
    dialog = openModal({ title: "Health & diagnostics", body, actions: [close], wide: true });
  }

  /* ------------------------------- render ------------------------------ */
  function render() {
    if (!alive) return;
    clear(view);
    for (const es of sources) es.close();
    sources.length = 0;
    if (pollTimer) {
      clearTimeout(pollTimer);
      pollTimer = null;
    }

    const head = el("div", "srv-head");
    head.appendChild(el("h1", "srv-title", "System Settings"));
    view.appendChild(head);

    const jobs = state.jobs || [];

    // Server-wide jobs (empty sandboxId) get the digest's long-action block,
    // mounted inline: reload or navigate back and it re-attaches purely from
    // state.jobs.
    for (const job of jobs) {
      if (job.sandboxId) continue;
      view.appendChild(jobBlock(job));
    }

    // Someone else's sandbox job still occupies the machine: say so quietly.
    for (const job of jobs) {
      if (!job.sandboxId) continue;
      const sb = (state.sandboxes || []).find((entry) => entry.id === job.sandboxId);
      const strip = el("div", "job-strip");
      strip.appendChild(el("p", null,
        (SANDBOX_WORDS[job.kind] || "Working") + (sb ? " " + sb.name : "") + "\u2026"));
      strip.appendChild(el("p", "panel-note",
        "The server is busy: a rebuild or a pull waits for it to finish."));
      view.appendChild(strip);
      follow(job, null);
    }

    const cards = el("div", "mgmt");
    cards.appendChild(systemImageCard());
    cards.appendChild(modelCard());
    cards.appendChild(dockerCard());
    cards.appendChild(webServiceCard());
    cards.appendChild(passphraseCard());
    cards.appendChild(healthCard());
    cards.appendChild(aboutCard());
    view.appendChild(cards);

    if (jobs.length) pollTimer = setTimeout(loadState, 5000); // the belt
  }

  // First paint from whatever the shell already has, then the server's truth.
  render();
  loadState();
  loadDetails();
  loadCatalog();
  loadWebService();
  loadProbe();
  return cleanup;
}
