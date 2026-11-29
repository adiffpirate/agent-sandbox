/* wizard.js — the five-step create wizard at #/new (Plan C Task 4).

   Steps per mockup digest §Wizard (wizard-v6-agentcopy.html +
   wizard-v8-step5.html are ground truth): Name → Assistant → Internet →
   Sizing → Add-ons, with ○/● step dots, Back left, Next / Create sandbox
   right, and the header line "Step N of 5 — <title>". Steps 2, 4 and 5
   carry the digest's binding copy verbatim; steps 1 and 3 are unmocked and
   stay honest (no pitch), the internet option labels coming straight from
   spec §Shape: "Nothing but the model (default)" / "Only these sites" /
   "Everything".

   Payload (POST /api/sandboxes — createSandboxRequest, sandbox_routes.go
   :281-291): every choice is sent explicitly. folder and context are left
   out on purpose: empty folder means the server's own per-sandbox default
   (<stateDir>/projects/<id>, createSandbox:405-407) and context 0 becomes
   124000 (createSandbox:362-365); the mockups expose neither, so the
   wizard does not either. The server is the authority: its 400/409
   sentences (bad_name, name_taken, no_slots, invalid_agent,
   invalid_network_mode, invalid_memory, invalid_context, bad_request)
   surface verbatim in the step's error line.

   Name validation mirrors registry.go slugFor client-side (honesty, not
   security): ≤40 characters, no leading/trailing space, and the lower-cased
   whitespace-collapsed form matching ^[a-z0-9]([a-z0-9 -]{0,38}[a-z0-9])?$.
   A name like `<img src=x onerror=alert(1)>` is refused HERE and by the
   server (bad_name); belt and braces, every dynamic string still enters the
   DOM only through textContent (Task 10's XSS pin).

   Long-action pattern (spec §Shape, this-server.html's progress block):
   after Create the SAME view shows the job — header `Creating <name>`,
   progress bar, "Step X of 4: <step> — usually takes …  You can leave this
   page; it keeps working.", mono log tail, honest elapsed seconds. The
   create job is runJob/bootJob with exactly four steps (Preparing VM →
   Checking memory budget → Starting VM → Sandbox ready,
   sandbox_routes.go:142-213), and the route never calls j.Progress, so the
   bar honestly advances on step/4 until the terminal 100. There is NO
   Cancel: the jobs API has no cancel route (api/server.go route table),
   and we do not fake one.

   On done → fresh GET /api/state → ctx.setState → #/ (the dashboard shows
   the new card). On error → the job's honest sentence + "Try again" back to
   step 5 with every answer intact (the closure state survives; it is the
   same view). The sandbox itself stays registered on a failed create, so
   the error block says so plainly — a second Create with the same name
   meets the server's "name taken" sentence, and the dashboard can Start
   it later.

   Reload mid-create (decision 2): the job keeps running server-side; this
   view is gone, but the dashboard's job chip from state.jobs shows
   "Setting up…". Acceptable per plan; deep-linking back to a progress view
   is Task 10 polish, not built here.

   Cleanup contract (app.js): the view is SYNC, does its async work inside,
   and returns one hook that closes the job EventSource and clears the
   tick/belt timers. All state lives in this closure; steps re-render from
   it, so Back/Next never reloads the page.
*/

import { apiFetch, getState, jobEventSource, ApiError } from "/js/api.js";
import { el, svgIcon, clear } from "/js/ui.js";

const TITLES = ["Name", "Pick your assistant", "Internet", "Sizing", "Add-ons"];

// Create's job step count (runJob/bootJob, stopFirst=false).
const CREATE_STEPS = 4;
// Live matrix: full boots measured ~15-20 s each on the reference machine
// (tests/live-matrix.md rows 2-3), so an honest create estimate is a minute
// at most — the mockup's "15–25 minutes" belongs to the image BUILD, not
// to create.
const CREATE_TAKES =
  "Usually takes under a minute. You can leave this page; it keeps working.";

// Mirror of internal/sandbox/registry.go slugPattern + slugFor rules.
const SLUG = /^[a-z0-9]([a-z0-9 -]{0,38}[a-z0-9])?$/;
function nameProblem(name) {
  if (name === "") return "Give the sandbox a name.";
  if (name !== name.trim()) return "The name cannot start or end with a space.";
  if (Array.from(name).length > 40) return "The name is at most 40 characters long.";
  const slug = name.toLowerCase().replace(/\s+/g, "-");
  if (!SLUG.test(slug)) {
    return "Use letters, digits, spaces or hyphens, and a letter or digit at each end.";
  }
  return "";
}

// Loose client-side domain sanity. The server is the authority (its
// WriteWhitelist only trims whitespace and de-dupes; the host proxy matches
// whole hostnames or their suffixes), so we refuse only shapes that could
// never work.
const DOMAIN = /^[a-z0-9]([a-z0-9-]*\.)+[a-z0-9-]+$/;
function domainProblem(entry) {
  const value = entry.trim();
  if (value === "") return "Type a site name first.";
  if (/\s/.test(value) || value.includes("/")) return "That is not a site name. Try example.com.";
  if (!DOMAIN.test(value.toLowerCase())) return "That does not look like a site name. Try example.com.";
  return "";
}

export function renderWizard(ctx) {
  const view = document.getElementById("view");
  clear(view);

  let alive = true; // route-epoch guard: late SSE/fetch arrivals die with the view
  let phase = "wizard"; // "wizard" | "progress"
  let step = 0; // 0..4
  let errorNode = null; // the current step's (or progress block's) error line
  let progressNodes = null; // progress-phase DOM handles
  let tickTimer = null; // elapsed-seconds display
  let beltTimer = null; // 5s job re-read (belt for a dead SSE stream)
  let jobSettled = false;
  let jobId = "";
  let startedAt = 0;
  const sources = []; // live EventSource handles

  // The wizard's answers — the single closure state the brief calls for.
  const draft = {
    name: "",
    agent: "opencode",
    networkMode: "model-only",
    domains: [],
    model: "",
    memory: "4G",
    workdirRO: false,
    docker: false,
    images: [],
  };

  // Step 4 / 5 endpoint probes, loaded lazily on first entry and cached
  // here so Back/Next costs no refetch.
  let modelProbe = null; // null = not loaded; else {manual, models, note}
  let modelLoading = false;
  let catalog = null; // null = not loaded; else the docker/images DTO

  function cleanup() {
    alive = false;
    if (tickTimer) { clearInterval(tickTimer); tickTimer = null; }
    if (beltTimer) { clearTimeout(beltTimer); beltTimer = null; }
    for (const es of sources) es.close();
    sources.length = 0;
  }

  const panel = el("section", "panel panel-wide");
  view.appendChild(panel);

  function setError(text) {
    if (!errorNode) return;
    errorNode.textContent = text;
    errorNode.hidden = false;
  }

  function dotsLine() {
    const marks = [];
    for (let i = 0; i < 5; i++) marks.push(i === step ? "●" : "○");
    return el("div", "wiz-dots", marks.join(" "));
  }

  // One selectable tile: a labelled native radio (keyboard-reachable), the
  // selected one carrying the mockup's heavier border.
  function tile(key, value, titleText, descText) {
    const label = el("label", "wiz-tile" + (draft[key] === value ? " is-selected" : ""));
    const input = document.createElement("input");
    input.type = "radio";
    input.name = "wiz-" + key;
    input.checked = draft[key] === value;
    input.addEventListener("change", () => {
      draft[key] = value;
      renderStep(); // sites controls / defaults follow the choice
    });
    label.appendChild(input);
    label.appendChild(el("b", "tile-title", titleText));
    label.appendChild(el("div", "tile-desc", descText));
    return label;
  }

  /* --------------------------- step 1: Name --------------------------- */
  function stepName(nextButton) {
    panel.appendChild(el("p", "panel-note",
      "Letters, digits, spaces or hyphens. Up to 40 characters."));
    const field = el("label", "field");
    field.appendChild(el("span", "field-label", "Sandbox name"));
    const input = document.createElement("input");
    input.type = "text";
    input.value = draft.name;
    input.autocomplete = "off";
    input.addEventListener("input", () => { draft.name = input.value; });
    input.addEventListener("keydown", (event) => {
      if (event.key === "Enter") { event.preventDefault(); nextButton.click(); }
    });
    field.appendChild(input);
    panel.appendChild(field);
    input.focus();
  }

  /* ------------------------ step 2: Assistant ------------------------- */
  /* Binding copy (wizard-v6-agentcopy.html, verbatim). */
  function stepAssistant() {
    const row = el("div", "wiz-tiles");
    row.appendChild(tile("agent", "opencode", "OpenCode",
      "A coding agent made for software development."));
    row.appendChild(tile("agent", "hermes", "Hermes",
      "A general-purpose agent for chat, writing, questions and everyday tasks. Remembers you and your past conversations between sessions."));
    panel.appendChild(row);
    panel.appendChild(el("p", "panel-note",
      "You can switch assistants later \u2014 the folder stays."));
  }

  /* ------------------------- step 3: Internet -------------------------- */
  /* Option labels are spec §Shape binding copy; the one-line descriptions
     are unmocked and describe only what each mode does. */
  function stepInternet() {
    const col = el("div", "wiz-tiles-col");
    col.appendChild(tile("networkMode", "model-only", "Nothing but the model (default)",
      "The assistant reaches the model server and nothing else."));
    col.appendChild(tile("networkMode", "sites", "Only these sites",
      "The assistant reaches the model server and the sites you list."));
    col.appendChild(tile("networkMode", "all", "Everything",
      "The assistant reaches any site on the internet."));
    panel.appendChild(col);
    if (draft.networkMode === "sites") panel.appendChild(sitesControls());
  }

  function sitesControls() {
    const box = el("div", "wiz-sites");
    const row = el("div", "wiz-inline");
    const field = el("label", "field");
    field.appendChild(el("span", "field-label", "Site address"));
    const input = document.createElement("input");
    input.type = "text";
    input.placeholder = "example.com";
    input.autocomplete = "off";
    field.appendChild(input);
    row.appendChild(field);
    const add = el("button", "btn btn-outline", "+ add site");
    add.type = "button";
    row.appendChild(add);
    box.appendChild(row);

    const chips = el("div", "chip-list");
    for (const site of draft.domains) {
      const chip = el("span", "chip-item", site);
      const remove = el("button", "chip-x", "\u00d7");
      remove.type = "button";
      remove.setAttribute("aria-label", "Remove " + site);
      remove.addEventListener("click", () => {
        draft.domains = draft.domains.filter((s) => s !== site);
        renderStep();
      });
      chip.appendChild(remove);
      chips.appendChild(chip);
    }
    box.appendChild(chips);

    const line = el("p", "result-line is-muted");
    line.hidden = true;
    line.setAttribute("role", "status");
    box.appendChild(line);

    function addSite() {
      const value = input.value.trim();
      const problem = domainProblem(input.value);
      if (problem) {
        line.className = "result-line is-bad";
        line.textContent = problem;
        line.hidden = false;
        return;
      }
      if (draft.domains.includes(value)) {
        line.className = "result-line is-muted";
        line.textContent = "That site is already on the list.";
        line.hidden = false;
        return;
      }
      draft.domains.push(value);
      renderStep();
    }
    add.addEventListener("click", addSite);
    input.addEventListener("keydown", (event) => {
      if (event.key === "Enter") { event.preventDefault(); addSite(); }
    });
    return box;
  }

  /* -------------------------- step 4: Sizing --------------------------- */
  /* Tiles, select wording and footnote are wizard-v8-step5.html binding
     copy. The model control reads GET /api/server/model/list: a list of
     names, or {"manual":true} when the endpoint is silent — then a
     type-a-name input with an honest helper line. */
  function stepSizing() {
    const row = el("div", "wiz-tiles");
    row.appendChild(tile("memory", "4G", "Standard", "4 GB \u00b7 suits most work"));
    row.appendChild(tile("memory", "8G", "Large", "8 GB \u00b7 big builds, busy agents"));
    panel.appendChild(row);

    if (!modelProbe && !modelLoading) loadModels();
    if (!modelProbe) {
      panel.appendChild(el("p", "panel-note", "Asking the model endpoint for its model list\u2026"));
    } else if (!modelProbe.manual) {
      if (!draft.model) {
        draft.model = modelProbe.models.includes("code") ? "code" : modelProbe.models[0];
      }
      const field = el("label", "field");
      field.appendChild(el("span", "field-label", "Model"));
      const select = document.createElement("select");
      for (const name of modelProbe.models) {
        const option = el("option", null, name);
        option.value = name;
        select.appendChild(option);
      }
      select.value = draft.model;
      select.addEventListener("change", () => { draft.model = select.value; });
      field.appendChild(select);
      panel.appendChild(field);
    } else {
      if (!draft.model) draft.model = "code"; // the server's own default
      const field = el("label", "field");
      field.appendChild(el("span", "field-label", "Model"));
      const input = document.createElement("input");
      input.type = "text";
      input.value = draft.model;
      input.autocomplete = "off";
      input.addEventListener("input", () => { draft.model = input.value; });
      field.appendChild(input);
      panel.appendChild(field);
      panel.appendChild(el("p", "panel-note",
        (modelProbe.note || "The model endpoint did not offer a list.") +
        " Type the model name here."));
    }

    const rwField = el("label", "field");
    rwField.appendChild(el("span", "field-label", "Folder writes"));
    const rwSelect = document.createElement("select");
    const writable = el("option", null, "assistant may change files");
    writable.value = "rw";
    const readOnly = el("option", null, "assistant cannot change files");
    readOnly.value = "ro";
    rwSelect.appendChild(writable);
    rwSelect.appendChild(readOnly);
    rwSelect.value = draft.workdirRO ? "ro" : "rw";
    rwSelect.addEventListener("change", () => { draft.workdirRO = rwSelect.value === "ro"; });
    rwField.appendChild(rwSelect);
    panel.appendChild(rwField);

    panel.appendChild(el("p", "panel-note",
      "All of this can be changed later without losing anything."));
  }

  function loadModels() {
    modelLoading = true;
    (async () => {
      try {
        const data = await apiFetch("/api/server/model/list");
        if (data && Array.isArray(data.models) && data.models.length > 0) {
          modelProbe = { manual: false, models: data.models, note: "" };
        } else if (data && data.manual) {
          modelProbe = { manual: true, models: [], note: "The model endpoint did not offer a list." };
        } else {
          modelProbe = { manual: true, models: [], note: "The model endpoint offered no models." };
        }
      } catch (err) {
        modelProbe = {
          manual: true,
          models: [],
          note: err instanceof ApiError ? err.message : "The model list could not be read.",
        };
      }
      modelLoading = false;
      if (alive && phase === "wizard" && step === 3) renderStep();
    })();
  }

  /* -------------------------- step 5: Add-ons -------------------------- */
  /* Tile description, pill, footnote and CTA are wizard-v8-step5.html
     binding copy. The pill is a button (keyboard-reachable) that expands
     the server image catalog; the catalog's availability verdict comes
     from GET /api/server/docker/images and its no-daemon sentence renders
     verbatim. */
  function stepAddons() {
    const row = el("div", "addon-row");
    const icon = el("span", "icon-tile");
    icon.appendChild(svgIcon("whale"));
    row.appendChild(icon);
    const body = el("div", "addon-body");
    body.appendChild(el("b", "tile-title", "Docker"));
    body.appendChild(el("div", "tile-desc",
      "Lets the assistant use Docker inside the sandbox. Images you pick from the server are made available without internet."));
    row.appendChild(body);
    const pill = el("button", "pill", (draft.docker ? "On" : "Off") + " \u25be");
    pill.type = "button";
    pill.setAttribute("aria-expanded", String(draft.docker));
    pill.addEventListener("click", () => {
      draft.docker = !draft.docker;
      if (!draft.docker) draft.images = []; // an off add-on never carries images (validateAddons refuses that)
      renderStep();
    });
    row.appendChild(pill);
    panel.appendChild(row);

    if (draft.docker) panel.appendChild(imagePicker());

    panel.appendChild(el("p", "panel-note",
      "Nothing needed here? Leave everything off \u2014 you can add add-ons later from the sandbox page."));
  }

  function imagePicker() {
    const box = el("div", "addon-picker");
    if (!catalog) {
      box.appendChild(el("p", "panel-note", "Reading the server's image list\u2026"));
      loadCatalog();
      return box;
    }
    if (!catalog.available) {
      // The API's contract sentence, verbatim; nothing to select.
      box.appendChild(el("p", "result-line is-muted",
        catalog.error || "this server has no Docker daemon running \u2014 the Docker add-on needs it."));
      return box;
    }
    if (!catalog.images || catalog.images.length === 0) {
      box.appendChild(el("p", "panel-note",
        "No images on this server yet. Add them under This server first."));
      return box;
    }
    const list = el("div", "img-list");
    for (const img of catalog.images) {
      const label = el("label", "img-row");
      const check = document.createElement("input");
      check.type = "checkbox";
      check.checked = draft.images.includes(img.name);
      check.addEventListener("change", () => {
        if (check.checked) draft.images.push(img.name);
        else draft.images = draft.images.filter((n) => n !== img.name);
      });
      label.appendChild(check);
      label.appendChild(el("span", "img-name", img.name));
      label.appendChild(el("span", "img-size", img.size || ""));
      list.appendChild(label);
    }
    box.appendChild(list);
    return box;
  }

  function loadCatalog() {
    (async () => {
      let data;
      try {
        data = await apiFetch("/api/server/docker/images");
      } catch (err) {
        data = {
          available: false,
          error: err instanceof ApiError ? err.message : "The image list could not be read.",
        };
      }
      if (!alive) return;
      catalog = data || { available: false, error: "The image list could not be read." };
      if (phase === "wizard" && step === 4 && draft.docker) renderStep();
    })();
  }

  /* --------------------------- step machinery -------------------------- */
  const BUILDERS = [stepName, stepAssistant, stepInternet, stepSizing, stepAddons];

  function validateStep() {
    if (step === 0) return nameProblem(draft.name);
    if (step === 2 && draft.networkMode === "sites" && draft.domains.length === 0) {
      return "Add at least one site, or pick a different internet option.";
    }
    if (step === 3) {
      if (!modelProbe) return "Still reading the model list. Try Next again in a moment.";
      if (draft.model === "") return "Pick or type a model name.";
    }
    if (step === 4 && draft.docker && !catalog) {
      return "Still reading the server's image list. Try again in a moment.";
    }
    return "";
  }

  function tryAdvance() {
    if (creating) return; // one create POST at a time
    const problem = validateStep();
    if (problem) { setError(problem); return; }
    if (step < 4) {
      step += 1;
      renderStep();
      return;
    }
    createSandbox();
  }

  function renderStep() {
    if (!alive || phase !== "wizard") return;
    clear(panel);
    panel.appendChild(el("h1", "panel-title", "Step " + (step + 1) + " of 5 \u2014 " + TITLES[step]));
    panel.appendChild(dotsLine());

    const nav = el("div", "wiz-nav");
    const back = el("button", "btn btn-outline", step === 0 ? "Cancel" : "Back");
    back.type = "button";
    back.addEventListener("click", () => {
      if (step === 0) { location.hash = "#/"; return; }
      step -= 1;
      renderStep();
    });
    const next = el("button", "btn btn-primary", step === 4 ? "Create sandbox" : "Next");
    next.type = "button";
    next.addEventListener("click", () => tryAdvance());
    nav.appendChild(back);
    nav.appendChild(next);

    errorNode = el("p", "error-line");
    errorNode.hidden = true;
    errorNode.setAttribute("role", "alert");

    // stepName wants the Next button for its Enter handling; pass it in.
    BUILDERS[step](next);
    panel.appendChild(errorNode);
    panel.appendChild(nav);
  }

  /* ------------------------------ create ------------------------------ */
  let creating = false;
  async function createSandbox() {
    creating = true;
    const body = {
      name: draft.name,
      agent: draft.agent,
      model: draft.model,
      memory: draft.memory,
      networkMode: draft.networkMode,
      domains: draft.networkMode === "sites" ? draft.domains : [],
      workdirRO: draft.workdirRO,
      addons: { docker: { enabled: draft.docker, images: draft.docker ? draft.images : [] } },
    };
    try {
      const data = await apiFetch("/api/sandboxes", { method: "POST", body });
      if (!alive) return;
      if (!data || !data.job) {
        creating = false;
        setError("The server created the sandbox but did not report its job. Reload and check the dashboard.");
        return;
      }
      startProgress(data.job);
    } catch (err) {
      if (!alive) return; // 401 already swapped the shell to sign-in
      creating = false;
      setError(err instanceof ApiError ? err.message : "Could not reach the server.");
    }
  }

  /* -------------------------- job progress ---------------------------- */
  function startProgress(job) {
    phase = "progress";
    jobId = job.id;
    startedAt = Date.now();
    jobSettled = false;
    progressNodes = null;
    clear(panel);
    panel.appendChild(el("h1", "panel-title", "Creating " + draft.name));

    const bar = el("div", "progress");
    const fill = el("div", "progress-fill");
    fill.style.width = "0%";
    bar.appendChild(fill);
    panel.appendChild(bar);

    const caption = el("p", "panel-note");
    panel.appendChild(caption);
    const elapsed = el("p", "panel-note");
    panel.appendChild(elapsed);

    const log = el("div", "log-block wiz-log");
    panel.appendChild(log);

    const error = el("p", "error-line");
    error.hidden = true;
    error.setAttribute("role", "alert");
    panel.appendChild(error);
    const errorNote = el("p", "panel-note");
    errorNote.hidden = true;
    panel.appendChild(errorNote);
    const actions = el("div", "wiz-nav");
    actions.hidden = true;
    panel.appendChild(actions);

    progressNodes = { fill, caption, elapsed, log, error, errorNote, actions };
    tickElapsed();
    tickTimer = setInterval(tickElapsed, 1000);

    applySnapshot(job); // the POST's own snapshot seeds the view
    followJob();
  }

  function tickElapsed() {
    if (!alive || !progressNodes) return;
    const secs = Math.floor((Date.now() - startedAt) / 1000);
    progressNodes.elapsed.textContent = "Elapsed: " + secs + " s.";
  }

  function followJob() {
    const es = jobEventSource(jobId);
    sources.push(es);
    es.onmessage = (event) => {
      if (!alive) return;
      let snap;
      try {
        snap = JSON.parse(event.data);
      } catch {
        return; // never act on a frame we cannot read
      }
      applySnapshot(snap);
    };
    // es.onerror stays unwired (EventSource reconnects; Subscribe replays
    // the latest snapshot) — the 5 s belt below is the backstop.
    armBelt();
  }

  function armBelt() {
    beltTimer = setTimeout(async () => {
      beltTimer = null;
      if (!alive || phase !== "progress" || jobSettled) return;
      try {
        const snap = await apiFetch("/api/jobs/" + encodeURIComponent(jobId));
        if (alive) applySnapshot(snap);
      } catch { /* unreachable: SSE and the next belt round try again */ }
      if (alive && phase === "progress" && !jobSettled) armBelt();
    }, 5000);
  }

  function applySnapshot(snap) {
    if (!alive || !progressNodes || jobSettled || !snap) return;
    const steps = snap.steps || [];
    const total = Math.max(CREATE_STEPS, steps.length);
    progressNodes.log.textContent = (snap.logs || []).join("\n");
    progressNodes.log.scrollTop = progressNodes.log.scrollHeight;

    if (snap.status === "done") {
      jobSettled = true;
      creating = false;
      stopProgressTimers();
      progressNodes.fill.style.width = "100%";
      progressNodes.caption.textContent =
        "Step " + total + " of " + total + ": " + (steps[steps.length - 1] || "Sandbox ready") +
        " \u2014 done. Opening the dashboard\u2026";
      landOnDashboard();
      return;
    }
    if (snap.status === "error") {
      jobSettled = true;
      creating = false;
      stopProgressTimers();
      showCreateFailure(snap, steps, total);
      return;
    }
    // running: the create route never calls j.Progress (percent stays 0
    // until the terminal 100), so step/4 is the honest bar.
    const pct = snap.percent > 0
      ? snap.percent
      : Math.round(((snap.step || 0) / total) * 100);
    progressNodes.fill.style.width = pct + "%";
    progressNodes.caption.textContent = ((snap.step || 0) > 0
      ? "Step " + snap.step + " of " + total + ": " + (steps[steps.length - 1] || "") + " \u2014 "
      : "") + CREATE_TAKES;
  }

  function stopProgressTimers() {
    if (tickTimer) { clearInterval(tickTimer); tickTimer = null; }
    if (beltTimer) { clearTimeout(beltTimer); beltTimer = null; }
  }

  function showCreateFailure(snap, steps, total) {
    progressNodes.fill.style.width =
      Math.round(((snap.step || 0) / total) * 100) + "%";
    progressNodes.caption.textContent = ((snap.step || 0) > 0
      ? "Step " + snap.step + " of " + total + ": " + (steps[steps.length - 1] || "") + " \u2014 "
      : "") + CREATE_TAKES;
    progressNodes.error.textContent =
      snap.error || "The server reported an error while creating the sandbox.";
    progressNodes.error.hidden = false;
    progressNodes.errorNote.textContent =
      "The sandbox was already registered: the dashboard lists it, and it can be started later from there. " +
      "Creating it again under the same name will be refused. Try again keeps every answer you gave.";
    progressNodes.errorNote.hidden = false;
    progressNodes.actions.hidden = false;
    const again = el("button", "btn btn-primary", "Try again");
    again.type = "button";
    again.addEventListener("click", () => {
      // Back into the wizard with the closure draft intact (same view).
      phase = "wizard";
      step = 4;
      progressNodes = null;
      renderStep();
    });
    const dash = el("a", "btn btn-outline", "Open dashboard");
    dash.href = "#/";
    progressNodes.actions.appendChild(again);
    progressNodes.actions.appendChild(dash);
  }

  async function landOnDashboard() {
    // Hand the shell fresh state BEFORE navigating so the dashboard renders
    // the new card immediately (ctx.state would otherwise be the stale
    // snapshot from when #/new was mounted).
    try {
      const state = await getState();
      if (alive) ctx.setState(state);
    } catch {
      // State unreadable: the dashboard still renders from what the shell
      // has and its own belt recovers on the next navigation.
    }
    if (!alive) return;
    location.hash = "#/"; // router runs our cleanup right after
  }

  renderStep();
  return cleanup;
}
