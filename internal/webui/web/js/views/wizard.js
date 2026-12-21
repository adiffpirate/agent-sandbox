/* wizard.js — the five-step create wizard (Plan C Task 4; Task 4 of the UI
   redesign renders it in the create overlay — a panel over the current page —
   rather than as a full-page #/new route).

   Steps per mockup digest §Wizard (wizard-v6-agentcopy.html +
   wizard-v8-step5.html are ground truth): Name → Assistant → Internet →
   Sizing → Add-ons, with ○/● step dots, Back left, Next / Create sandbox
   right, and the header line "Step N of 5 — <title>". Steps 2, 4 and 5
   carry the digest's binding copy verbatim; steps 1 and 3 are unmocked and
   stay honest (no pitch), the internet option labels coming straight from
   spec §Shape: "Nothing but the model (default)" / "Only these sites" /
   "Everything".

   Payload (POST /api/sandboxes — createSandboxRequest, sandbox_routes.go):
   every choice is sent explicitly. folder is left out on purpose: empty folder
   means the server's own per-sandbox default (<stateDir>/projects/<id>); the
   mockups expose no folder control, so the wizard does not either. (Task 11:
   the ○/● glyph string became five state dots — .wiz-dot is-active/is-done —
   and a refused step now marks the offending field, .has-error +
   aria-invalid, beside the red line.) Context IS
   sent now: the Sizing step's "Context window" field carries a number, or 0
   when left blank — 0 means "detect the model's real window from the model
   server, else 256000" (resolveContextSize, the old hardcoded 124000 is gone).
   The server is the authority: its 400/409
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

   Shared controls (Task 4 review factoring): the tile pickers, the
   domain-chip editor and labelled selects come from js/controls.js —
   Task 5's sandbox-page "Internet change" and "Add-ons Manage" import the
   SAME builders rather than forking this file.

   Web browse add-on: the step-5 row is a plain {enabled} toggle — the
   searches go through the appliance's own SearXNG pipe, so web browse is
   legal in EVERY internet mode and this file holds no provider words.
   The create payload carries BOTH add-on rows (the server replaces the
   whole add-ons map), and the whitelist is exactly what the user typed.
*/

import { apiFetch, getState, jobEventSource, ApiError } from "/js/api.js";
import { el, svgIcon, clear } from "/js/ui.js";
import { tileGroup, sitesEditor, selectField } from "/js/controls.js";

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

export function renderWizard(ctx, root, hooks = {}) {
  // root is the node the wizard owns and re-renders into: the create
  // overlay's sheet (Task 4), floating over the current page. With no root
  // it falls back to a panel in #view.
  let panel;
  if (root) {
    panel = root;
    clear(panel);
  } else {
    const view = document.getElementById("view");
    clear(view);
    panel = el("section", "panel panel-wide");
    view.appendChild(panel);
  }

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
    context: 0, // 0 = "detect from the model server"; a positive number overrides
    memory: "4G",
    workdirRO: false,
    docker: false,
    images: [],
    web: false,
  };

  // Step 4 / 5 endpoint probes, loaded lazily on first entry and cached
  // here so Back/Next costs no refetch.
  let modelProbe = null; // null = not loaded; else {manual, models, note}
  let modelLoading = false;
  let catalog = null; // null = not loaded; else the docker/images DTO

  function closeJobSources() {
    for (const es of sources) es.close();
    sources.length = 0;
  }

  function cleanup() {
    alive = false;
    if (tickTimer) { clearInterval(tickTimer); tickTimer = null; }
    if (beltTimer) { clearTimeout(beltTimer); beltTimer = null; }
    closeJobSources();
  }

  // Leave the wizard: onClose dismisses (stay where we were); onCreated
  // dismisses and lands on the dashboard. The overlay wires both; with no
  // hooks the legacy #view form navigates as before.
  function closeWizard() {
    if (hooks.onClose) hooks.onClose();
    else location.hash = "#/";
  }
  function createdWizard() {
    if (hooks.onCreated) hooks.onCreated();
    else location.hash = "#/";
  }

  function setError(text) {
    if (!errorNode) return;
    errorNode.textContent = text;
    errorNode.hidden = false;
  }

  /* Task 11 (audit m2): a refused step touches the FIELD, not only the red
     line — the offending control carries .has-error + aria-invalid while the
     error is up. Typing again clears the mark AND retires the line (fix
     round M-4): the two never half-clear. errorField is the current step's
     primary field; each step builder registers its own. */
  let errorField = null;

  function markFieldError() {
    if (!errorField) return;
    errorField.classList.add("has-error");
    errorField.setAttribute("aria-invalid", "true");
  }

  function clearFieldError() {
    /* Clear the field mark and the red LINE together (M-4): typing is the
       operator's fix, so the error sentence retires with the mark — a clean
       border beside a live red line is a mixed signal. errorNode is the
       current step's line (renderStep builds a fresh hidden one per step). */
    if (errorNode) {
      errorNode.textContent = "";
      errorNode.hidden = true;
    }
    if (!errorField) return;
    errorField.classList.remove("has-error");
    errorField.removeAttribute("aria-invalid");
  }

  /* The progress row: five state dots (m2 readability — the old ●/○ glyph
     string read as decoration). Decorative repetition of the h1's step
     sentence, so the row is hidden from assistive tech: the title already
     announces "Step N of 5". */
  function dotsLine() {
    const row = el("div", "wiz-dots");
    row.setAttribute("aria-hidden", "true");
    for (let i = 0; i < 5; i++) {
      row.appendChild(el("span", "wiz-dot" + (i === step ? " is-active" : i < step ? " is-done" : "")));
    }
    return row;
  }

  /* Final-review m2 — the create gate. A server with no system image cannot
     create a sandbox (the orchestrator refuses with "Build the system image
     first."), so the wizard says so AT STEP 1 instead of letting the operator
     walk all five steps to meet the refusal at Create: a blocking notice with
     the link to System Settings, and the Create verb itself stays disabled
     until an image exists. The nav CTAs (topbar action, ghost tile) stay
     functional — the wizard is still walkable to review, and the server
     remains the authority on create. The gate reads ctx.state.golden (the
     live GET /api/state DTO) and blocks ONLY on a known-absent image: an
     unreadable state never blocks a create that might succeed. */
  function goldenMissing() {
    const golden = ctx.state && ctx.state.golden;
    return !!(golden && golden.present === false);
  }

  function goldenGateNotice() {
    const box = el("p", "wiz-gate");
    box.appendChild(document.createTextNode(
      "This server has no system image yet \u2014 a sandbox cannot be created until one exists. Build one in "));
    const link = el("a", null, "System Settings");
    link.href = "#/server";
    box.appendChild(link);
    box.appendChild(document.createTextNode(" first."));
    return box;
  }

  /* --------------------------- step 1: Name --------------------------- */
  function stepName(nextButton) {
    if (goldenMissing()) panel.appendChild(goldenGateNotice());
    const field = el("label", "field");
    field.appendChild(el("span", "field-label", "Sandbox name"));
    const input = document.createElement("input");
    input.type = "text";
    input.value = draft.name;
    input.autocomplete = "off";
    errorField = input; // m2: the name field is this step's error target
    input.addEventListener("input", () => { draft.name = input.value; clearFieldError(); });
    input.addEventListener("keydown", (event) => {
      if (event.key === "Enter") { event.preventDefault(); nextButton.click(); }
    });
    field.appendChild(input);
    panel.appendChild(field);
    // Every other field's helper sits beneath its input (final-review MIN-6):
    // the rule hint rides right under the name field, not above its label.
    field.appendChild(el("p", "panel-note",
      "Letters, digits, spaces or hyphens. Up to 40 characters. Start and end with a letter or digit."));
    input.focus();
  }

  /* ------------------------ step 2: Assistant ------------------------- */
  /* Binding copy (wizard-v6-agentcopy.html, verbatim). */
  function stepAssistant() {
    panel.appendChild(tileGroup({
      name: "agent",
      entries: [
        { value: "opencode", title: "OpenCode",
          desc: "A coding agent made for software development." },
        { value: "hermes", title: "Hermes",
          desc: "A general-purpose agent for chat, writing, questions and everyday tasks. Remembers you and your past conversations between sessions." },
      ],
      selected: draft.agent,
      onSelect: (value) => { draft.agent = value; renderStep(); },
    }));
    panel.appendChild(el("p", "panel-note",
      "You can switch assistants later \u2014 the folder stays."));
  }

  /* ------------------------- step 3: Internet -------------------------- */
  /* Option labels are spec §Shape binding copy; the one-line descriptions
     are unmocked and describe only what each mode does. */
  function stepInternet() {
    panel.appendChild(tileGroup({
      name: "networkMode",
      columns: true,
      entries: [
        { value: "model-only", title: "Nothing but the model (default)",
          desc: "The assistant reaches the model server and nothing else." },
        { value: "sites", title: "Only these sites",
          desc: "The assistant reaches the model server and the sites you list." },
        { value: "all", title: "Everything",
          desc: "The assistant reaches any site on the internet." },
      ],
      selected: draft.networkMode,
      onSelect: (value) => { draft.networkMode = value; renderStep(); },
    }));
    if (draft.networkMode === "sites") {
      panel.appendChild(sitesEditor(() => draft.domains, () => renderStep()));
      // m2: the site input is this step's error target (the "add at least
      // one site" refusal lands on its border, not only on the line).
      const siteInput = panel.querySelector(".wiz-sites input");
      if (siteInput) {
        errorField = siteInput;
        siteInput.addEventListener("input", clearFieldError);
      }
    }
  }

  /* -------------------------- step 4: Sizing --------------------------- */
  /* Tiles, select wording and footnote are wizard-v8-step5.html binding
     copy. The model control reads GET /api/server/model/list: a list of
     names, or {"manual":true} when the endpoint is silent — then a
     type-a-name input with an honest helper line. */
  function stepSizing() {
    panel.appendChild(tileGroup({
      name: "memory",
      entries: [
        { value: "4G", title: "Standard", desc: "4 GB \u00b7 suits most work" },
        { value: "8G", title: "Large", desc: "8 GB \u00b7 big builds, busy agents" },
      ],
      selected: draft.memory,
      onSelect: (value) => { draft.memory = value; renderStep(); },
    }));

    if (!modelProbe && !modelLoading) loadModels();
    if (!modelProbe) {
      panel.appendChild(el("p", "panel-note", "Asking the model endpoint for its model list\u2026"));
    } else if (!modelProbe.manual) {
      if (!draft.model) {
        draft.model = modelProbe.models.includes("code") ? "code" : modelProbe.models[0];
      }
      const modelField = selectField(
        "Model",
        modelProbe.models.map((name) => ({ value: name, label: name })),
        draft.model,
        (value) => { draft.model = value; clearFieldError(); },
      );
      panel.appendChild(modelField);
      errorField = modelField.querySelector("select"); // m2 error target
    } else {
      if (!draft.model) draft.model = "code"; // the server's own default
      const field = el("label", "field");
      field.appendChild(el("span", "field-label", "Model"));
      const input = document.createElement("input");
      input.type = "text";
      input.value = draft.model;
      input.autocomplete = "off";
      errorField = input; // m2 error target
      input.addEventListener("input", () => { draft.model = input.value; clearFieldError(); });
      field.appendChild(input);
      panel.appendChild(field);
      panel.appendChild(el("p", "panel-note",
        (modelProbe.note || "The model endpoint did not offer a list.") +
        " Type the model name here."));
    }

    // Context window: the token window OpenCode is configured with. Blank
    // means "detect it from the model server" — the server resolves
    // manual → detected → 256000 (resolveContextSize) — and a number overrides
    // detection. The wizard owns no detection logic; the helper line states the
    // contract honestly. A number input, blank by default.
    const ctxField = el("label", "field");
    ctxField.appendChild(el("span", "field-label", "Context window"));
    const ctxInput = document.createElement("input");
    ctxInput.type = "number";
    ctxInput.min = "0";
    ctxInput.step = "1";
    ctxInput.placeholder = "auto";
    ctxInput.autocomplete = "off";
    if (draft.context > 0) ctxInput.value = String(draft.context);
    ctxInput.addEventListener("input", () => {
      draft.context = ctxInput.value === "" ? 0 : (parseInt(ctxInput.value, 10) || 0);
    });
    ctxField.appendChild(ctxInput);
    panel.appendChild(ctxField);
    panel.appendChild(el("p", "panel-note",
      "Leave blank to detect it from the model server; 256000 is used when detection fails."));

    panel.appendChild(selectField(
      "Folder writes",
      [
        { value: "rw", label: "assistant may change files" },
        { value: "ro", label: "assistant cannot change files" },
      ],
      draft.workdirRO ? "ro" : "rw",
      (value) => { draft.workdirRO = value === "ro"; },
    ));

    panel.appendChild(el("p", "panel-note",
      "The model, context window and assistant can be changed later; Memory and Folder writes are fixed for this sandbox."));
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
     verbatim. The Web browse row follows the same row anatomy minus the
     expansion: its pill flips the {enabled} bit and nothing else. */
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
    const pill = el("button", "pill", draft.docker ? "On" : "Off");
    pill.type = "button";
    // Final-gate M3: one pill anatomy for both add-on toggles — the image
    // picker simply appears below when Docker is On, no dropdown caret.
    pill.setAttribute("aria-pressed", String(draft.docker));
    pill.addEventListener("click", () => {
      draft.docker = !draft.docker;
      if (!draft.docker) draft.images = []; // an off add-on never carries images (validateAddons refuses that)
      renderStep();
    });
    row.appendChild(pill);
    panel.appendChild(row);

    if (draft.docker) panel.appendChild(imagePicker());

    const webRow = el("div", "addon-row");
    const webIcon = el("span", "icon-tile");
    webIcon.appendChild(svgIcon("globe"));
    webRow.appendChild(webIcon);
    const webBody = el("div", "addon-body");
    webBody.appendChild(el("b", "tile-title", "Web browse"));
    webBody.appendChild(el("div", "tile-desc",
      "Search the web and read pages \u2014 searches go through your own private web search (SearXNG), and pages are only fetched after showing up in a search."));
    webRow.appendChild(webBody);
    const webPill = el("button", "pill", draft.web ? "On" : "Off");
    webPill.type = "button";
    // The web row expands nothing (unlike the Docker row's image picker), so
    // it is a pressed-state toggle, not a disclosure (final-review B5).
    webPill.setAttribute("aria-pressed", String(draft.web));
    webPill.addEventListener("click", () => {
      draft.web = !draft.web;
      renderStep();
    });
    webRow.appendChild(webPill);
    panel.appendChild(webRow);

    panel.appendChild(el("p", "panel-note",
      "Nothing needed here? Leave everything off \u2014 you can add add-ons later from the sandbox page."));

    // Final-review m2: the create gate's notice rides the step whose only
    // verb is Create — the disabled footer verb above it needs its reason
    // right there, with the link to the fix.
    if (goldenMissing()) panel.appendChild(goldenGateNotice());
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
        "No images on this server yet. Add them under System Settings first."));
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
    if (step === 2 && draft.networkMode === "sites") {
      if (draft.domains.length === 0) {
        return "Add at least one site, or pick a different internet option.";
      }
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
    if (problem) { setError(problem); markFieldError(); return; }
    clearFieldError();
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
    errorField = null; // each step builder registers its own error target
    panel.appendChild(el("h1", "panel-title", "Step " + (step + 1) + " of 5 \u2014 " + TITLES[step]));
    panel.appendChild(dotsLine());

    const nav = el("div", "wiz-nav");
    const back = el("button", "btn btn-outline", step === 0 ? "Cancel" : "Back");
    back.type = "button";
    back.addEventListener("click", () => {
      if (step === 0) { closeWizard(); return; }
      step -= 1;
      renderStep();
    });
    const next = el("button", "btn btn-primary", step === 4 ? "Create sandbox" : "Next");
    next.type = "button";
    next.addEventListener("click", () => tryAdvance());
    // Final-review m2 + interim MIN-3: the create gate blocks the WALK, not
    // only the final CTA — while the no-system-image notice shows, the footer
    // verb is disabled on EVERY step (step 1's notice carries the System
    // Settings link, the way forward; step 5 keeps its own notice above the
    // same disabled verb). With an image the wizard walks as before, and an
    // unreadable state never blocks (goldenMissing reads present === false).
    if (goldenMissing()) {
      next.disabled = true;
      next.title = "This server has no system image yet \u2014 build one in System Settings first.";
    }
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
      context: draft.context,
      memory: draft.memory,
      networkMode: draft.networkMode,
      domains: draft.networkMode === "sites" ? draft.domains : [],
      workdirRO: draft.workdirRO,
      addons: {
        // Both rows on every create: the server replaces the whole add-ons
        // map, so a payload carrying only one row would silently switch the
        // other off (same rule as the modals' PATCH, sandbox_routes.go).
        docker: { enabled: draft.docker, images: draft.docker ? draft.images : [] },
        web: { enabled: draft.web },
      },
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
      closeJobSources(); // terminal NOW: an open EventSource auto-reconnects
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
      // Review I-1: this phase does NOT navigate, so the stream must die
      // here — closed, it cannot auto-reconnect into a terminal-frame loop
      // that outlives "Try again". ("Open dashboard" still cleans up via
      // the route hook; sources is already empty by then.)
      closeJobSources();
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
    const dash = el("button", "btn btn-outline", "Open dashboard");
    dash.type = "button";
    dash.addEventListener("click", () => createdWizard());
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
    createdWizard(); // overlay: dismiss + land on the dashboard; legacy: navigate
  }

  renderStep();
  return cleanup;
}
