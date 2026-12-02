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

   Shared controls (Task 4 review factoring): the tile pickers, the
   domain-chip editor and labelled selects come from js/controls.js —
   Task 5's sandbox-page "Internet change" and "Add-ons Manage" import the
   SAME builders rather than forking this file.

   Web browse add-on (Plan D Task 7): the step-5 row's provider tiles come
   from GET /api/server/web-providers — this file hardcodes no provider id,
   label or host. The interlock (spec Review Focus #5): enabling web moves
   a "model-only" draft to "Only these sites" (a draft already at
   "Everything" is NEVER downgraded), and picking "Nothing but the model"
   in step 3 while web is on turns web back off instead — web + model-only
   can therefore never reach the server, whose refusal line stays reserved
   for raw-API misuse. The create payload carries BOTH add-on rows (the
   server replaces the whole add-ons map), and the domains may omit the
   provider's hosts: the create path unions them into the whitelist
   (sandbox_routes.go, Task 2), and the step-3 sites editor shows them as
   locked chips so the user sees the full allowed set.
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
    web: false,
    webProvider: "",
  };

  // Step 4 / 5 endpoint probes, loaded lazily on first entry and cached
  // here so Back/Next costs no refetch.
  let modelProbe = null; // null = not loaded; else {manual, models, note}
  let modelLoading = false;
  let catalog = null; // null = not loaded; else the docker/images DTO
  let webProviders = null; // null = not read; else the web-providers rows, in display order
  let webProvidersNote = ""; // honest sentence when the provider read failed
  let webProvidersLoading = false; // one fetch at a time (the picker's "still reading…" state)
  let steerNote = ""; // step-3 one-liner for the click that turned web off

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
      onSelect: (value) => {
        // The web interlock, other direction: web browse reaches the world
        // through one provider host, so a draft cannot sit in model-only
        // with web on (the server refuses that pairing on create and
        // patch). Picking model-only turns web off instead — the honest
        // one-liner says so, and no refused payload can leave this step.
        if (value === "model-only" && draft.web) {
          draft.web = false;
          draft.webProvider = ""; // an off add-on never carries a provider
          steerNote = "Web browse needs internet, so switching to \"Nothing but the model\" also turned web browse off.";
        } else {
          steerNote = "";
        }
        draft.networkMode = value;
        renderStep();
      },
    }));
    if (steerNote) panel.appendChild(el("p", "panel-note", steerNote));
    if (draft.networkMode === "sites") {
      // While web browse is on, the picked provider's hosts belong to the
      // add-on: locked chips (no ×, title "Added by web browse"). The
      // server unions them into the whitelist on every write anyway, so
      // removing one here would only have it bounce back — its removal is
      // the web pill's job. No provider id, label or host is hardcoded:
      // the chips render straight from the catalog row.
      panel.appendChild(sitesEditor(() => draft.domains, () => renderStep(), webLockedDomains));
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
      panel.appendChild(selectField(
        "Model",
        modelProbe.models.map((name) => ({ value: name, label: name })),
        draft.model,
        (value) => { draft.model = value; },
      ));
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
     verbatim. The Web browse row follows the same row anatomy: its pill
     expands provider tiles read from GET /api/server/web-providers, and
     toggling it drives the step-3 internet interlock (see the header). */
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

    const webRow = el("div", "addon-row");
    const webIcon = el("span", "icon-tile");
    webIcon.appendChild(svgIcon("globe"));
    webRow.appendChild(webIcon);
    const webBody = el("div", "addon-body");
    webBody.appendChild(el("b", "tile-title", "Web browse"));
    webBody.appendChild(el("div", "tile-desc",
      "Lets the assistant search the web and read pages through a provider."));
    webRow.appendChild(webBody);
    const webPill = el("button", "pill", (draft.web ? "On" : "Off") + " \u25be");
    webPill.type = "button";
    webPill.setAttribute("aria-expanded", String(draft.web));
    webPill.addEventListener("click", () => {
      draft.web = !draft.web;
      steerNote = ""; // the step-3 sentence belongs to the click that caused it
      if (!draft.web) draft.webProvider = ""; // an off add-on never carries a provider (same rule as docker's images)
      if (draft.web) {
        ensureWebCatalog(); // the tiles need the catalog now
        // The interlock (spec Review Focus #5): web browse needs internet,
        // so a model-only draft moves to "Only these sites" — the whitelist
        // mode the provider host joins on create. A draft already at
        // "Everything" is NEVER downgraded; it reaches the provider as-is.
        if (draft.networkMode === "model-only") draft.networkMode = "sites";
      }
      renderStep();
    });
    webRow.appendChild(webPill);
    panel.appendChild(webRow);

    if (draft.web) {
      panel.appendChild(webProviderPicker());
      if (draft.networkMode === "sites") {
        // Digest-pinned copy (plan 2026-12-02-web-browse-addon, verbatim):
        // states the mode the interlock left the draft in and why.
        panel.appendChild(el("p", "panel-note",
          "Web browse needs internet, so this sandbox uses \"Only these sites\" with the provider allowed."));
      }
    }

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

  /* Web browse's provider catalog: same lazy-read pattern as the image
     catalog, same DTO shape handling as the sandbox page's modals
     (sandboxmodals.js getWebCatalog) — one read per wizard visit, cached
     here. Nothing in this file hardcodes a provider id, label or host. */
  function webProviderPicker() {
    const box = el("div", "addon-picker");
    if (webProviders === null) {
      box.appendChild(el("p", "panel-note", "Reading the provider list\u2026"));
      ensureWebCatalog();
      return box;
    }
    if (webProviders.length === 0) {
      // Honest empty state — or the read's own refusal sentence.
      box.appendChild(el("p", "result-line is-muted",
        webProvidersNote || "This server does not offer any web browse providers."));
      return box;
    }
    if (!draft.webProvider) draft.webProvider = webProviders[0].id; // the catalog's first row is its default
    box.appendChild(tileGroup({
      name: "web",
      columns: true,
      entries: webProviders.map((row) => ({ value: row.id, title: row.label, desc: row.blurb })),
      selected: draft.webProvider,
      onSelect: (value) => { draft.webProvider = value; renderStep(); },
    }));
    return box;
  }

  function ensureWebCatalog() {
    if (webProviders || webProvidersLoading) return;
    webProvidersLoading = true;
    (async () => {
      try {
        const data = await apiFetch("/api/server/web-providers");
        webProviders = data && Array.isArray(data.providers) ? data.providers : [];
      } catch (err) {
        webProviders = [];
        webProvidersNote = err instanceof ApiError
          ? err.message
          : "The provider list could not be read.";
      }
      if (webProviders.length === 0 && webProvidersNote === "") {
        webProvidersNote = "This server does not offer any web browse providers.";
      }
      webProvidersLoading = false;
      // Redraw ONLY where web state is actually on display: the add-ons
      // step (tiles + default pick) and step 3 (locked chips, the relaxed
      // sites rule). draft.web alone would redraw ANY step — the catalog
      // can land while the user is mid-typing on another step, and a
      // full renderStep() there steals focus (final review 2026-12-02:
      // step guard; same shape as loadCatalog's step===4 guard).
      if (alive && phase === "wizard" && draft.web && (step === 4 || step === 2)) renderStep();
    })();
  }

  // The catalog row the draft picked (null while unread or unpicked).
  function pickedWebProvider() {
    if (!draft.web || !webProviders) return null;
    return webProviders.find((row) => row.id === draft.webProvider) || null;
  }

  // The provider's hosts while web browse is on: locked chips in the step-3
  // sites editor, and they count toward the "at least one site" rule there
  // (the create path unions them into the whitelist, so a sites+web draft
  // with no user domains still boots a working box — refusing it here
  // would refuse a create the server accepts).
  function webLockedDomains() {
    if (draft.networkMode !== "sites") return [];
    const row = pickedWebProvider();
    return row ? row.domains : [];
  }

  /* --------------------------- step machinery -------------------------- */
  const BUILDERS = [stepName, stepAssistant, stepInternet, stepSizing, stepAddons];

  function validateStep() {
    if (step === 0) return nameProblem(draft.name);
    if (step === 2 && draft.networkMode === "sites") {
      if (draft.domains.length === 0 && draft.web && webProviders === null) {
        return "Still reading the provider list. Try Next again in a moment.";
      }
      // The provider's hosts count toward the rule (webLockedDomains) —
      // mirroring the server's create-side union instead of refusing a
      // draft the server would happily boot.
      if (draft.domains.length + webLockedDomains().length === 0) {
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
    if (step === 4 && draft.web) {
      if (webProviders === null) return "Still reading the provider list. Try again in a moment.";
      if (!draft.webProvider) return "Pick a web browse provider.";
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
      addons: {
        // Both rows on every create: the server replaces the whole add-ons
        // map, so a payload carrying only one row would silently switch the
        // other off (same rule as the modals' PATCH, sandbox_routes.go).
        docker: { enabled: draft.docker, images: draft.docker ? draft.images : [] },
        web: { enabled: draft.web, provider: draft.web ? draft.webProvider : "" },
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
