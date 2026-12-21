/* sandboxmodals.js — the sandbox page's modal builders (Plan C Task 5,
   split out of js/views/sandbox.js so each file stays reviewable).
   The digest-pinned copy lives here verbatim: wizard step-2/step-3 option
   words (the wizard and this page must speak the same words), the amber
   Stop and red Reset/Delete one-liners, the reset "back up the assistant's
   home first" checkbox, and the delete folder question.

   The page hands in one small API:
     settings()  the live sandbox.Settings view (from the detail DTO),
     isRunning() the live-instance verdict (shows the "restarts" note),
     patch(body, handle, line, saveButton)  PATCH + bounce/next-start
       handling + re-read; the catch re-enables saveButton (its own node)
       so a refusal — the 409 especially — stays retryable,
     runAction(button, path, body, handle, line) POST-job tail: refusals
       (the 409 sentence included) land in `line` verbatim, acceptance
       closes the modal and lets the page's strip narrate the job,
     getBackups()  promise of the home-backup file names (GET .../home-backups
       answers {"backups":[…]} — BARE names, newest first; the modal shows
       names only, never invented dates).

   Review M-2 (wiring hardening): every action button is built as a NODE,
   its listener attached before it is handed to openModal, and the verb
   handlers reference their own node directly (for disabling) — nothing is
   looked up by position inside the mounted modal, so a future action-order
   change cannot silently wire the wrong verb.

   XSS house rule as everywhere: strings (names, domains, image names,
   server sentences) enter the DOM through el()/textContent only.

   Lazy probes (model list, Docker catalog) are cached HERE; each modal
   redraws in place when its probe lands, and the redraw no-ops once the
   modal is gone (isConnected guard).
*/

import { apiFetch, ApiError } from "/js/api.js";
import { el, clear, openModal, toast } from "/js/ui.js";
import { lineChart } from "/js/charts.js";
import { formatBytes, formatPercent } from "/js/format.js";
import { tileGroup, sitesEditor, selectField } from "/js/controls.js";

// Spec §Shape internet words + the wizard step-3 descriptions, verbatim.
const INTERNET_ENTRIES = [
  { value: "model-only", title: "Nothing but the model (default)",
    desc: "The assistant reaches the model server and nothing else." },
  { value: "sites", title: "Only these sites",
    desc: "The assistant reaches the model server and the sites you list." },
  { value: "all", title: "Everything",
    desc: "The assistant reaches any site on the internet." },
];

// Wizard step-2 binding copy (wizard-v6-agentcopy.html).
const AGENT_ENTRIES = [
  { value: "opencode", title: "OpenCode",
    desc: "A coding agent made for software development." },
  { value: "hermes", title: "Hermes",
    desc: "A general-purpose agent for chat, writing, questions and everyday tasks. Remembers you and your past conversations between sessions." },
];

function errorLine() {
  const line = el("p", "error-line");
  line.hidden = true;
  line.setAttribute("role", "alert");
  return line;
}

function button(label, variant) {
  const node = el("button", "btn " + variant, label);
  node.type = "button";
  return node;
}

// pwField is server.js's labelled-field shape with a password input: the
// browser must never re-populate it (autocomplete=new-password).
function pwField(labelText) {
  const node = el("label", "field");
  node.appendChild(el("span", "field-label", labelText));
  const input = document.createElement("input");
  input.type = "password";
  input.autocomplete = "new-password";
  node.appendChild(input);
  return { node, input };
}

// passwordProblem mirrors the route's ONLY forced refusal (a line break —
// every env file that installs the secret is line-based) plus the repeat
// check and the empty-field nudge. The operator owns the rest of the policy:
// quotes, backslashes, spaces, UTF-8 and length all pass through verbatim.
function passwordProblem(value, repeat) {
  if (value === "") return "Type the new password first.";
  if (/[\n\r]/.test(value)) return "The password cannot contain line breaks.";
  if (value !== repeat) return "The two passwords do not match.";
  return "";
}

// randomPasswordFill is the old blind rotation, kept but visible: it fills
// both fields with a client-side secret so nothing is applied until Set.
function randomPasswordFill() {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
  const bytes = crypto.getRandomValues(new Uint8Array(18));
  let out = "";
  for (const b of bytes) out += alphabet[b % alphabet.length];
  return out;
}

export function createSandboxModals(page) {
  let modelProbe = null; // null = not loaded; else {manual, models, note}
  let modelLoading = false;
  let assistantRedraw = null; // set while the Assistant modal is mounted
  let catalog = null; // null = not loaded; else the docker/images DTO
  let catalogLoading = false;
  let addonRedraw = null; // set while the Add-ons modal is mounted

  /* ---- Card 1: Internet access (reuses the wizard's internet controls) ---- */
  function internet() {
    const draft = {
      networkMode: page.settings().network_mode || "model-only",
      domains: [...(page.settings().domains || [])],
    };
    const note = el("p", "panel-note", "Nothing is deleted when the internet option changes.");
    const restartNote = el("p", "panel-note", "This restarts the sandbox to apply the change.");
    restartNote.hidden = !page.isRunning();
    const line = errorLine();
    const bodyBox = el("div");
    let handle = null;

    function redraw() {
      // Only while mounted.
      if (!handle || !handle.node.isConnected) return;
      clear(bodyBox);
      bodyBox.appendChild(tileGroup({
        name: "net",
        columns: true,
        entries: INTERNET_ENTRIES,
        selected: draft.networkMode,
        onSelect: (value) => { draft.networkMode = value; redraw(); },
      }));
      if (draft.networkMode === "sites") {
        bodyBox.appendChild(sitesEditor(() => draft.domains, () => redraw()));
      }
    }

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const save = button("Save", "btn-primary");
    save.addEventListener("click", () => {
      if (draft.networkMode === "sites" && draft.domains.length === 0) {
        line.textContent = "Add at least one site, or pick a different internet option.";
        line.hidden = false;
        return;
      }
      save.disabled = true;
      // Final-confirm M1: "Nothing is deleted when the internet option
      // changes." must be TRUE — switching away from "Only these sites"
      // omits `domains` so the server keeps the stored whitelist untouched
      // (patchSettings skips a nil field); returning to "sites" later shows
      // the same list. Chips are only removed when the operator removes them.
      const patch = { networkMode: draft.networkMode };
      if (draft.networkMode === "sites") patch.domains = draft.domains;
      page.patch(patch, handle, line, save);
    });
    handle = openModal({
      title: "Internet access",
      body: [note, restartNote, bodyBox, line],
      actions: [cancel, save],
    });
    redraw();
  }

  /* ----------------- Card 2: Assistant (agent + model + context) ---------- */
  function assistant() {
    const draft = {
      agent: page.settings().agent || "opencode",
      model: page.settings().model || "",
      context: page.settings().context_size || 0,
    };
    const note = el("p", "panel-note", "You can switch assistants later \u2014 the folder stays.");
    const restartNote = el("p", "panel-note", "This restarts the sandbox to apply the change.");
    restartNote.hidden = !page.isRunning();
    const line = errorLine();
    const bodyBox = el("div");
    let handle = null;

    function redraw() {
      // Only meaningful while this modal is mounted; the probe can land late.
      if (!handle || !handle.node.isConnected) return;
      clear(bodyBox);
      bodyBox.appendChild(tileGroup({
        name: "agent",
        entries: AGENT_ENTRIES,
        selected: draft.agent,
        onSelect: (value) => { draft.agent = value; },
      }));
      if (!modelProbe) {
        bodyBox.appendChild(el("p", "panel-note", "Asking the model endpoint for its model list\u2026"));
      } else if (!modelProbe.manual) {
        bodyBox.appendChild(selectField(
          "Model",
          modelProbe.models.map((name) => ({ value: name, label: name })),
          draft.model,
          (value) => { draft.model = value; },
        ));
      } else {
        const field = el("label", "field");
        field.appendChild(el("span", "field-label", "Model"));
        const input = document.createElement("input");
        input.type = "text";
        input.value = draft.model;
        input.autocomplete = "off";
        input.addEventListener("input", () => { draft.model = input.value; });
        field.appendChild(input);
        bodyBox.appendChild(field);
        bodyBox.appendChild(el("p", "panel-note",
          (modelProbe.note || "The model endpoint did not offer a list.") + " Type the model name here."));
      }
    }

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const save = button("Save", "btn-primary");
    save.addEventListener("click", () => {
      if (!modelProbe) {
        line.textContent = "Still reading the model list. Try again in a moment.";
        line.hidden = false;
        return;
      }
      if (draft.model === "") {
        line.textContent = "Pick or type a model name.";
        line.hidden = false;
        return;
      }
      // An existing sandbox always carries a concrete window — unlike the
      // create wizard, where blank means "detect from the model server". So
      // blank/0/negative is refused here before the PATCH: the route answers
      // invalid_context anyway, but the honest sentence belongs in the modal.
      if (!(draft.context > 0)) {
        line.textContent = "Context window must be a positive number of tokens.";
        line.hidden = false;
        return;
      }
      save.disabled = true;
      page.patch({ agent: draft.agent, model: draft.model, context: draft.context }, handle, line, save);
    });
    // Context window: the model's token window, prefilled with the stored
    // context_size so the operator can correct a bad one — the old hardcoded
    // 124000 had no UI to fix it. Lives OUTSIDE bodyBox on purpose: it does
    // not depend on the model-list probe, so the late probe re-render (which
    // clears bodyBox) must not wipe it. DOM via el()/createElement only.
    const ctxField = el("label", "field");
    ctxField.appendChild(el("span", "field-label", "Context window"));
    const ctxInput = document.createElement("input");
    ctxInput.type = "number";
    ctxInput.min = "1";
    ctxInput.step = "1";
    ctxInput.autocomplete = "off";
    if (draft.context > 0) ctxInput.value = String(draft.context);
    ctxInput.addEventListener("input", () => {
      draft.context = ctxInput.value === "" ? 0 : (parseInt(ctxInput.value, 10) || 0);
      syncCtxMirror();
    });
    ctxField.appendChild(ctxInput);
    const ctxHelp = el("p", "panel-note", "The model's context window, in tokens.");
    // Interim MIN-4 + final-gate M1: the wizard's blank-means-detect meaning
    // mirrored as ADJACENT copy, but the second sentence must match the
    // FIELD: an existing box with a stored number says so; a blank field
    // (legacy/imported box with 0) asks for a positive number instead of
    // claiming one already exists.
    const ctxMirror = el("p", "panel-note", "");
    function syncCtxMirror() {
      ctxMirror.textContent = "A new sandbox can leave this blank to detect it from the model server; 256000 is used when detection fails." +
        (draft.context > 0
          ? " This box already has a number, so it must stay positive."
          : " Type a positive number of tokens here.");
    }
    syncCtxMirror();
    handle = openModal({
      title: "Assistant",
      body: [note, restartNote, bodyBox, ctxField, ctxHelp, ctxMirror, line],
      actions: [cancel, save],
    });
    assistantRedraw = redraw;
    redraw();
    if (!modelProbe && !modelLoading) loadModelProbe();
  }

  function loadModelProbe() {
    modelLoading = true;
    (async () => {
      let probe;
      try {
        const data = await apiFetch("/api/server/model/list");
        if (data && Array.isArray(data.models) && data.models.length > 0) {
          probe = { manual: false, models: data.models, note: "" };
        } else if (data && data.manual) {
          probe = { manual: true, models: [], note: "The model endpoint did not offer a list." };
        } else {
          probe = { manual: true, models: [], note: "The model endpoint offered no models." };
        }
      } catch (err) {
        probe = {
          manual: true, models: [],
          note: err instanceof ApiError ? err.message : "The model list could not be read.",
        };
      }
      modelLoading = false;
      modelProbe = probe;
      if (assistantRedraw) assistantRedraw();
    })();
  }

  /* ---- Card 5: Add-ons (docker pill + image catalog, web browse pill) --
     The server REPLACES the whole add-ons map on a settings PATCH, so one
     save carries BOTH rows — sending only the row the user touched would
     silently switch the other add-on off. Amended bounce rule
     (2026-12-02): flipping the web row's enabled bit DOES bounce a LIVE
     box (a per-sandbox safety kill-switch — off stops browsing now, on
     wires the pipe now; the row is {enabled} only), so this modal shows
     the pinned restart note and the page rides the restart job like any
     other bounce. Docker-only changes never bounce (their sync step runs
     inside Run), and on a STOPPED box nothing bounces: the page's Saved
     line reads "next start" there. */
  function addons() {
    const dockerAddon = (page.settings().addons || {}).docker || {};
    const webAddon = (page.settings().addons || {}).web || {};
    const draft = {
      enabled: !!dockerAddon.enabled,
      images: [...(dockerAddon.images || [])],
      webEnabled: !!webAddon.enabled,
    };
    // The pinned restart note (same verbatim sentence as the Internet and
    // Assistant modals), but CONDITIONAL: an add-ons save bounces a live
    // box only when the WEB row actually changes (sandbox_routes.go
    // webRowChanged), so the note shows only while the draft's web bit
    // differs from the saved settings (the row is {enabled} only) —
    // docker-only edits never bounce and must not flash it. redraw()
    // re-evaluates this on every toggle.
    const restartNote = el("p", "panel-note", "This restarts the sandbox to apply the change.");
    function webRowDiffers() {
      const saved = (page.settings().addons || {}).web || {};
      return !!saved.enabled !== draft.webEnabled;
    }
    const line = errorLine();
    const bodyBox = el("div");
    let handle = null;

    function imageBox() {
      const box = el("div", "addon-picker");
      if (!catalog) {
        box.appendChild(el("p", "panel-note", "Reading the server's image list\u2026"));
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

    function addonRow(title, descText, on, onToggle) {
      // Wizard-step5 row anatomy minus the icon: title + the same plain
      // description the wizard gives (final-review MIN-1/B5), plus a
      // pressed-state toggle (no disclosure chevron: these rows expand
      // nothing).
      const row = el("div", "addon-row");
      const body = el("div", "addon-body");
      body.appendChild(el("b", "tile-title", title));
      body.appendChild(el("div", "tile-desc", descText));
      row.appendChild(body);
      const pill = el("button", "pill", on ? "On" : "Off");
      pill.type = "button";
      pill.setAttribute("aria-pressed", String(on));
      pill.addEventListener("click", onToggle);
      row.appendChild(pill);
      return row;
    }

    function redraw() {
      // Only meaningful while this modal is mounted; the probes can land late.
      if (!handle || !handle.node.isConnected) return;
      clear(bodyBox);

      bodyBox.appendChild(addonRow("Docker",
        "Lets the assistant use Docker inside the sandbox. Images you pick from the server are made available without internet.",
        draft.enabled, () => {
        draft.enabled = !draft.enabled;
        if (!draft.enabled) draft.images = []; // an off add-on never carries images
        redraw();
      }));
      if (draft.enabled) bodyBox.appendChild(imageBox());

      bodyBox.appendChild(addonRow("Web browse",
        "Search the web and read pages \u2014 searches go through your own private web search (SearXNG), and pages are only fetched after showing up in a search.",
        draft.webEnabled, () => {
        draft.webEnabled = !draft.webEnabled;
        redraw();
      }));
      // Live box AND a flipped web bit → the bounce is coming, say so;
      // a stopped box or a docker-only draft keeps the note hidden.
      restartNote.hidden = !(page.isRunning() && webRowDiffers());
    }

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const save = button("Save", "btn-primary");
    save.addEventListener("click", () => {
      if (draft.enabled && !catalog) {
        line.textContent = "Still reading the server's image list. Try again in a moment.";
        line.hidden = false;
        return;
      }
      save.disabled = true;
      const body = {
        // One PATCH, both rows: the server replaces the whole add-ons map.
        addons: {
          docker: { enabled: draft.enabled, images: draft.enabled ? draft.images : [] },
          web: { enabled: draft.webEnabled },
        },
      };
      page.patch(body, handle, line, save);
    });
    handle = openModal({
      title: "Add-ons",
      body: [restartNote, bodyBox, line],
      actions: [cancel, save],
    });
    addonRedraw = redraw;
    redraw();
    if (!catalog && !catalogLoading) loadCatalog();
  }

  function loadCatalog() {
    catalogLoading = true;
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
      catalogLoading = false;
      catalog = data || { available: false, error: "The image list could not be read." };
      if (addonRedraw) addonRedraw();
    })();
  }

  /* ---- Card 3b: Port forwarding (draft walk over settings().forwards) ----
     The server resolves the host side (detail.forwardPorts) and owns the
     validation; this modal is the draft walk only. The restart note follows
     the addons-modal rule: shown only while the box is LIVE and the draft
     differs from the saved list — the PATCH bounces only on a real change.
     The client checks below MIRROR the route's invalid_forwards sentences
     (server stays authoritative); DOM through el()/textContent, numeric
     input only. */
  const maxForwards = 8;
  // Mirrors the route's maxInstructionsRunes (internal/api/sandbox_routes.go);
  // the server stays authoritative — a future cap change must touch both.
  const maxInstructions = 8000;

  function ports() {
    const draft = [...(page.settings().forwards || [])];
    // The LAN toggle governs the whole list: on, the server binds every
    // interface and any device on the network can reach the ports.
    let lan = page.settings().forwards_lan === true;
    const note = el("p", "panel-note",
      "The server itself can always reach the forwarded ports. The checkbox below decides whether every other device on your network can reach them too.");
    const bindNote = el("p", "panel-note",
      "The app inside the sandbox must listen on all interfaces (for example --host 0.0.0.0). A server bound only to the sandbox's own 127.0.0.1 is not reachable.");
    const lanWarn = el("p", "panel-note",
      "LAN exposure means anyone on your network can reach these ports — a forwarded app carries its own protection, not the panel's.");
    lanWarn.hidden = !lan;
    const restartNote = el("p", "panel-note",
      "This restarts the sandbox to apply the change.");
    restartNote.hidden = true;
    const line = errorLine();
    const bodyBox = el("div");
    let handle = null;

    // The toggle row: a labelled checkbox (the harness's fieldNode matches
    // label.field + .field-label, same anatomy as every other field) sitting
    // INLINE with its label (m3, Task 8's .field-check row).
    const lanRow = el("label", "field field-check");
    const lanBox = document.createElement("input");
    lanBox.type = "checkbox";
    lanBox.checked = lan;
    lanRow.appendChild(lanBox);
    lanRow.appendChild(el("span", "field-label", "Expose forwarded ports on the LAN"));

    // The persistent input row: a labelled number field + Add, the
    // sitesEditor anatomy (label.field + .field-label is what the browser
    // harness's fieldNode matches on). Enter adds, like the button. Blur
    // deliberately does NOT auto-add: a half-typed port must never become a
    // chip on its own.
    const row = el("div", "wiz-inline");
    const field = el("label", "field");
    field.appendChild(el("span", "field-label", "Port"));
    const input = document.createElement("input");
    input.type = "number";
    input.min = "1024";
    input.max = "65535";
    input.step = "1";
    input.placeholder = "e.g. 3000";
    input.autocomplete = "off";
    field.appendChild(input);
    row.appendChild(field);
    const add = el("button", "btn btn-outline", "+ add port");
    add.type = "button";
    row.appendChild(add);

    const savedList = () => page.settings().forwards || [];
    const savedLan = () => page.settings().forwards_lan === true;
    lanBox.addEventListener("change", () => {
      lan = lanBox.checked;
      lanWarn.hidden = !lan;
      redraw();
    });
    function differs() {
      const saved = savedList();
      return saved.length !== draft.length || saved.some((v, i) => v !== draft[i]) ||
        lan !== savedLan();
    }
    function refuse(message) {
      line.textContent = message;
      line.hidden = false;
    }

    function redraw() {
      // Only while mounted.
      if (!handle || !handle.node.isConnected) return;
      clear(bodyBox);
      bodyBox.appendChild(row);
      const chips = el("div", "chip-list");
      draft.forEach((port) => {
        const chip = el("span", "chip-item", String(port));
        const remove = el("button", "chip-x", "\u00d7");
        remove.type = "button";
        remove.setAttribute("aria-label", "Remove port " + port);
        remove.addEventListener("click", () => {
          const at = draft.indexOf(port);
          if (at !== -1) draft.splice(at, 1);
          line.hidden = true;
          redraw();
        });
        chip.appendChild(remove);
        chips.appendChild(chip);
      });
      bodyBox.appendChild(chips);
      restartNote.hidden = !(page.isRunning() && differs());
    }

    function addPort() {
      if (!row.isConnected) return;
      const raw = String(input.value).trim();
      if (raw === "") {
        refuse("Type a port number first.");
        return;
      }
      const value = Number(raw);
      if (!Number.isInteger(value) || value < 1024 || value > 65535) {
        refuse("Ports must be between 1024 and 65535.");
        return;
      }
      if (draft.includes(value)) {
        refuse("Port " + value + " is already listed.");
        return;
      }
      if (draft.length >= maxForwards) {
        refuse("At most " + maxForwards + " port forwards per sandbox.");
        return;
      }
      draft.push(value);
      input.value = "";
      line.hidden = true;
      redraw();
    }
    add.addEventListener("click", addPort);
    input.addEventListener("keydown", (event) => {
      if (event.key === "Enter") { event.preventDefault(); addPort(); }
    });

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const save = button("Save", "btn-primary");
    save.addEventListener("click", () => {
      save.disabled = true;
      page.patch({ forwards: draft, forwardsLAN: lan }, handle, line, save);
    });
    handle = openModal({
      title: "Port forwarding",
      // Logical control order (Task 10): what the toggle does, the toggle
      // row, its warning, the conditional restart note, the port field +
      // chips, the refusal line — and the --host bind jargon LAST, as the
      // reference footnote it is (both notes verbatim).
      body: [note, lanRow, lanWarn, restartNote, bodyBox, line, bindNote],
      actions: [cancel, save],
    });
    redraw();
  }

  /* ---- Card 3c: Global instructions (editable FIRST, fixed part collapsed) ----
     One file, two surfaces. M1 (Task 10) fixes the inverted hierarchy: the
     operator's own text is the modal's FIRST surface (a full-width styled
     textarea), the server-rendered FIXED part (standing notice + injected
     mapping section) collapses into a closed <details> BELOW it — a
     reference the operator can open, not a wall that owns the top slot —
     and a status line says which surface the agent uses right now —
     re-read LIVE from the SAVED settings, never from the unsaved draft
     (review I-1: a draft-derived "Right now…" line contradicted the
     restart note on a live box and lied after Reset/Cancel). The
     textarea holds ONLY the operator's editable part, appended verbatim
     under a fixed heading; blank = the standard notice alone. "Reset to
     default" clears the editable part (draft-only, like every verb) and
     sits quiet at the row's left; Save is the filled commit. The restart
     note follows the changed-only rule against the SAVED editable text. The
     client cap mirrors the route's (server stays authoritative); DOM
     through el()/textContent only. */
  function instructions() {
    // I-1 (Task 10 review): the SAVED editable part is re-read LIVE (the
    // ports-modal pattern) — the status line claims what the agent receives
    // RIGHT NOW, so it must never derive from the unsaved draft, and the
    // restart note's differs check compares against the live saved text too
    // (a page re-read after a save/reset flow converges without a reopen).
    const savedNow = () => page.settings().instructions || "";
    let draft = savedNow();
    let handle = null;
    const note = el("p", "panel-note",
      "The agent receives the fixed part below at every boot, followed by your text. Your text is appended verbatim; leave it blank for the standard notice alone.");
    // M1.4 (Task 10): the saved state lives on the card behind the modal —
    // inside it the operator could not tell blank-from-default from
    // blank-from-cleared. This line says what the agent uses RIGHT NOW.
    const status = el("p", "panel-note");
    const restartNote = el("p", "panel-note",
      "This restarts the sandbox to apply the change.");
    const line = errorLine();

    // The editable part: the modal's first surface.
    const field = el("label", "field");
    field.appendChild(el("span", "field-label", "Your instructions"));
    const input = document.createElement("textarea");
    input.rows = 7;
    input.autocomplete = "off";
    input.value = draft; // draft === the live saved text at open
    input.placeholder = "Blank = the standard notice alone.";
    field.appendChild(input);

    // The FIXED part: server-rendered per sandbox (it carries this box's
    // mapping), read-only, CLOSED by default — the collapsible frame says
    // "this always installs; you cannot edit it" for free.
    const details = el("details", "notice-details");
    details.appendChild(el("summary", null, "What the agent always receives (fixed)"));
    const fixed = el("pre", "notice-fixed");
    fixed.textContent = "Reading the fixed notice…";
    details.appendChild(fixed);

    function tooLong() {
      return draft.length > maxInstructions;
    }
    function syncStatus() {
      // I-1: the "Right now…" claim reads the SAVED settings (live), never
      // the draft — typing an edit must not claim the agent already receives
      // it, and Reset/Cancel must not flip the line.
      status.textContent = savedNow() === ""
        ? "Right now the agent receives the standard notice."
        : "Right now the agent receives your custom instructions.";
    }
    function syncNote() {
      restartNote.hidden = !(page.isRunning() && draft !== savedNow());
      syncStatus();
    }
    input.addEventListener("input", () => {
      draft = input.value;
      if (tooLong()) {
        line.textContent = "Global instructions are limited to " + maxInstructions + " characters.";
        line.hidden = false;
      } else {
        line.hidden = true;
      }
      syncNote();
    });

    // A failed fetch withholds the display, never the editor.
    const failFixed = () => {
      if (!handle || !handle.node.isConnected) return;
      fixed.textContent = "The fixed notice could not be read.";
    };
    page.getNotice().then((text) => {
      if (!handle || !handle.node.isConnected) return;
      fixed.textContent = text !== "" ? text : "The fixed notice could not be read.";
    }).catch(failFixed);

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const reset = button("Reset to default", "btn-quiet");
    reset.addEventListener("click", () => {
      draft = "";
      input.value = "";
      line.hidden = true;
      syncNote();
    });
    const save = button("Save", "btn-primary");
    save.addEventListener("click", () => {
      if (tooLong()) {
        line.textContent = "Global instructions are limited to " + maxInstructions + " characters.";
        line.hidden = false;
        return;
      }
      save.disabled = true;
      // Re-sync once the PATCH settles (I-1): success closes the modal (the
      // isConnected guard skips it); a refusal keeps it open and the page
      // re-reads its settings, so the status line converges on the live
      // saved text instead of riding a stale captured copy.
      Promise.resolve(page.patch({ instructions: draft }, handle, line, save)).then(() => {
        if (handle && handle.node.isConnected) syncNote();
      });
    });
    handle = openModal({
      title: "Global instructions",
      wide: true,
      // Editor first, then its error/restart feedback, then the collapsed
      // fixed-notice reference last.
      body: [note, status, field, line, restartNote, details],
      // M3 (Task 10): the draft-clearing verb sits quiet at the row's left
      // (CSS pushes .btn-quiet left), Cancel stays outline, Save is filled.
      actions: [reset, cancel, save],
    });
    // The editor is the modal's first surface — focus belongs THERE, not on
    // the first action button (the draft-clearing verb), which is what
    // openModal's first-control rule would otherwise land on.
    input.focus();
    syncNote();
  }

  /* ---- Card 7: Stop (amber confirm, digest one-liner verbatim) ----------
     Interim D-3 (ruled by measurement): the amber outline door and the
     amber paper's commit wear ONE treatment — the door's own — because
     --amber-outline clears WCAG AA on BOTH fixed-light papers in every ramp
     (4.62:1 amber paper, 4.59:1 red paper; pinned in color_contract_test,
     TestAmberOutlineClearsBothFixedPapers). The recoverable caution commits
     in its own family; the destructive commits keep the danger outline and
     the affirmative SAVE commits keep the cobalt fill (the amended M3 ramp
     is pinned in task10_polish_test's TestModalVerbWeights). */
  function stop() {
    const line = errorLine();
    let handle = null;
    // Final-gate D1: inside the amber card only the commit wears amber.
    const cancel = button("Cancel", "btn-outline btn-cancel-neutral");
    cancel.addEventListener("click", () => handle.close());
    const act = button("Stop", "btn-outline");
    act.addEventListener("click", () => page.runAction(act, "/stop", {}, handle, line));
    handle = openModal({
      title: "Stop sandbox",
      variant: "card-amber",
      body: [el("p", "card-desc", "The assistant goes offline. Nothing is lost."), line],
      actions: [cancel, act],
    });
  }

  /* ---- Card 8: Reset (red modal; backup-first checkbox default ON) ------
     Checkbox label is the spec's binding phrase; the sentence below states
     what that backup actually is (orchestrator.BackupHome: the in-VM home,
     shared folder excluded, three newest kept, restorable later). */
  function reset() {
    const line = errorLine();
    let handle = null;
    const check = document.createElement("input");
    check.type = "checkbox";
    check.checked = true;
    const checkLabel = el("label", "img-row");
    checkLabel.appendChild(check);
    checkLabel.appendChild(el("span", null, "Back up the assistant's home first"));
    // Review M-5: inside the red card ONLY the commit verb wears red —
    // Cancel keeps the neutral outline so it never reads as destructive.
    const cancel = button("Cancel", "btn-outline btn-cancel-neutral");
    cancel.addEventListener("click", () => handle.close());
    const act = button("Reset", "btn-danger-outline");
    act.addEventListener("click", () =>
      page.runAction(act, "/reset", { backupFirst: check.checked }, handle, line));
    handle = openModal({
      title: "Reset to clean state",
      variant: "card-red",
      body: [
        el("p", "card-desc", "Your folder stays. The sandbox's working state starts over."),
        el("p", "panel-note", "The sandbox is left stopped; the clean state starts on the next start."),
        checkLabel,
        el("p", "panel-note", "The backup holds the assistant's own files, not your folder. The three newest backups are kept."),
        line,
      ],
      actions: [cancel, act],
    });
  }

  /* ---- Card 8b: Restore a backup ----------------------------------------
     The spec's promise: home backups are "restorable from the sandbox
     page". Interim MIN-2/D-2: the verb REPLACES the assistant's home, so
     the modal wears the destructive family's treatment (red paper,
     danger-outline commit, neutral Cancel) like Reset/Delete do.
     ACTUAL route semantics (internal/api restoreHome +
     orchestrator.RestoreHomeInto, read before writing this copy): the
     sandbox must be STOPPED — a live one gets 409 "Stop the sandbox before
     restoring." — and the job boots a TEMPORARY agent-less VM, copies the
     archive in and tar-extracts it into /home/agent inside the VM (the
     shared project folder is excluded from backups and never touched),
     then stops the VM: the sandbox is left stopped. The DTO carries bare
     file names (newest first), so the list shows names — no invented
     dates. */
  function backups() {
    let handle = null;
    const draft = { file: "" };
    let names = null; // null = still reading; then the bare-name list
    let listNote = ""; // honest sentence when the list itself failed
    const line = errorLine();
    const whatNote = el("p", "panel-note",
      "The backup's files replace the assistant's home inside the sandbox. Your project folder is untouched, and the sandbox stays stopped.");
    const stopNote = el("p", "panel-note", "Stop the sandbox before restoring.");
    stopNote.hidden = !page.isRunning();
    const bodyBox = el("div");

    const cancel = button("Cancel", "btn-outline btn-cancel-neutral");
    cancel.addEventListener("click", () => handle.close());
    // Interim MIN-2/D-2: restoring REPLACES the assistant's home, so the
    // commit joins the destructive family instead of the safe cobalt fill:
    // the red paper (the Reset/Delete dialogs' own paper — a danger-outline
    // commit on a theme-flipped surface measured 2.54:1 in dark, unreadable)
    // with the danger-outline commit and the M-5 neutral Cancel. The body
    // copy stays verbatim; the door on the Reset card stays a quiet outline.
    const act = button("Restore", "btn-danger-outline");
    act.disabled = true; // nothing chosen yet (and never while live)
    act.addEventListener("click", () =>
      page.runAction(act, "/restore-home", { file: draft.file }, handle, line));

    function redraw() {
      // Only while mounted: the GET can land late.
      if (!handle || !handle.node.isConnected) return;
      clear(bodyBox);
      if (names === null) {
        bodyBox.appendChild(el("p", "panel-note", "Reading the sandbox's home backups\u2026"));
        act.hidden = false;
        act.disabled = true;
      } else if (names.length === 0) {
        // Honest empty state (or the list-reading refusal): Cancel only.
        bodyBox.appendChild(el("p", "panel-note", listNote ||
          "No home backups yet. Reset with 'Back up the assistant's home first' ticked to make one."));
        act.hidden = true;
      } else {
        bodyBox.appendChild(el("p", "panel-note", "The three newest backups are kept."));
        for (const name of names) {
          const row = el("label", "img-row");
          const radio = document.createElement("input");
          radio.type = "radio";
          radio.name = "home-backup";
          radio.checked = draft.file === name;
          radio.addEventListener("change", () => {
            draft.file = name;
            // Own-node wiring: choosing arms Restore ONLY while the box is
            // stopped (the route 409s a live one); the redraw path also
            // pins the empty-choice case.
            act.disabled = page.isRunning();
          });
          row.appendChild(radio);
          row.appendChild(el("span", null, name));
          bodyBox.appendChild(row);
        }
        act.hidden = false;
        // Review fix: the route REQUIRES the sandbox stopped — Restore is
        // enabled iff a backup is chosen AND the box is not running (the
        // first cut had this polarity inverted).
        act.disabled = page.isRunning() || draft.file === "";
      }
    }

    handle = openModal({
      title: "Restore a backup",
      variant: "card-red",
      body: [whatNote, stopNote, bodyBox, line],
      actions: [cancel, act],
    });
    redraw();
    page.getBackups().then((list) => {
      names = list;
      if (draft.file && !names.includes(draft.file)) draft.file = "";
      redraw();
    }).catch((err) => {
      listNote = err instanceof ApiError ? err.message : "The backup list could not be read.";
      names = [];
      redraw();
    });
  }

  /* ---- Card 9: Delete (red modal asking the folder question) ------------ */
  function remove() {
    const line = errorLine();
    let handle = null;
    const keep = document.createElement("input");
    keep.type = "radio";
    keep.name = "delete-folder";
    keep.checked = true;
    const purge = document.createElement("input");
    purge.type = "radio";
    purge.name = "delete-folder";
    const keepLabel = el("label", "img-row");
    keepLabel.appendChild(keep);
    keepLabel.appendChild(el("span", null, "Keep the folder \u2014 its files stay on the server."));
    const purgeLabel = el("label", "img-row");
    purgeLabel.appendChild(purge);
    purgeLabel.appendChild(el("span", null, "Delete the folder too \u2014 the files inside it are removed as well. This cannot be undone."));
    // Review M-5: inside the red card ONLY the commit verb wears red —
    // Cancel keeps the neutral outline so it never reads as destructive.
    const cancel = button("Cancel", "btn-outline btn-cancel-neutral");
    cancel.addEventListener("click", () => handle.close());
    const act = button("Delete", "btn-danger-outline");
    act.addEventListener("click", () => page.runAction(act, "/delete", { purge: purge.checked }, handle, line));
    handle = openModal({
      title: "Delete sandbox",
      variant: "card-red",
      body: [
        el("p", "card-desc", "Removes the sandbox. Asks what to do with the folder."),
        keepLabel,
        purgeLabel,
        line,
      ],
      actions: [cancel, act],
    });
  }

  // A quiet line for PATCHes that did NOT bounce (the server says the
  // change persisted without a restart): same words flow and toast.
  function savedForNextStart() {
    toast("Saved. The change applies at the sandbox's next start.");
  }

  /* ---- Card 10: Set password (two fields + generate) ---------------------
      The password card's Change button opens this. The operator types the
      new password twice — the repeat is the typo check — or fills both
      fields with Generate's client-side random value. Nothing is applied
      until Set; the route takes the value verbatim and the job response
      never carries it, so Reveal on the card stays the only sight. */
  function password() {
    const line = errorLine();
    let handle = null;
    const newField = pwField("New password");
    const repeatField = pwField("Repeat new password");
    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const gen = button("Generate", "btn-outline");
    gen.addEventListener("click", () => {
      const value = randomPasswordFill();
      newField.input.value = value;
      repeatField.input.value = value;
      line.hidden = true;
    });
    const act = button("Set", "btn-primary");
    act.addEventListener("click", () => {
      const problem = passwordProblem(newField.input.value, repeatField.input.value);
      if (problem) {
        line.textContent = problem;
        line.hidden = false;
        return;
      }
      line.hidden = true;
      page.runAction(act, "/rotate-password", { password: newField.input.value }, handle, line);
    });
    // Final-confirm M2: the route installs the value through a Stop+Run
    // job, so on a STOPPED box Set actually starts the sandbox and leaves
    // it running. Say exactly that — never "the next start" / "restarts
    // briefly" on a box that was not running.
    const running = page.isRunning();
    const desc = running
      ? "The assistant's own login on this box. Set restarts the box briefly to install the value; Reveal on the password card is the only place it is shown again."
      : "The assistant's own login on this box. Set starts the sandbox to install this password and leaves it running; Reveal on the password card is the only place it is shown again.";
    const note = "Generate fills both fields with a random password. Nothing changes until Set.";
    handle = openModal({
      title: "Set the password",
      body: [el("p", "card-desc", desc), newField.node, repeatField.node, el("p", "panel-note", note), line],
      actions: [cancel, gen, act],
    });
    newField.input.focus();
  }

  /* ---- Card 5b: Usage history (read-only) -----------------------------
     Charts for this sandbox over a selected range. Fetch on open and on
     range change only (no timer to leak); a late response after close is
     ignored via the handle.isConnected guard. */
  function usage() {
    const line = errorLine();
    const current = el("p", "usage-current", "Collecting the first sample\u2026");
    const charts = el("div", "usage-charts");
    function chartSlot(caption) {
      const wrap = el("div", "monitor-chart");
      wrap.appendChild(el("div", "monitor-chart-caption", caption));
      const body = el("div", "monitor-chart-body");
      wrap.appendChild(body);
      return { wrap, body };
    }
    const cpuSlot = chartSlot("CPU %");
    const memSlot = chartSlot("Memory");
    const diskSlot = chartSlot("Disk");
    charts.appendChild(cpuSlot.wrap);
    charts.appendChild(memSlot.wrap);
    charts.appendChild(diskSlot.wrap);
    const rangeBox = el("div", "range-chips");
    const ranges = [
      { key: "1h", label: "1 hour" },
      { key: "24h", label: "24 hours" },
      { key: "7d", label: "7 days" },
      { key: "30d", label: "30 days" },
      { key: "all", label: "All" },
    ];
    let range = "24h";
    let handle = null;
    const rangeButtons = [];

    function currentText(latest) {
      if (!latest) return "Collecting the first sample\u2026";
      if (!latest.running) return "Stopped — Disk " + formatBytes(latest.diskBytes);
      return "CPU " + formatPercent(latest.cpuPct) +
        " \u00b7 Memory " + formatBytes(latest.memBytes) +
        " \u00b7 Disk " + formatBytes(latest.diskBytes);
    }

    async function load() {
      try {
        const resp = await apiFetch("/api/monitor?window=" + range);
        if (!handle || !handle.node.isConnected) return;
        line.hidden = true;
        const row = (resp && Array.isArray(resp.sandboxes) ? resp.sandboxes : [])
          .find((s) => s.id === page.sandboxId);
        const latest = row ? row.latest : null;
        current.textContent = currentText(latest);
        const series = row && Array.isArray(row.series) ? row.series : [];
        const sandboxLabel = typeof page.sandboxName === "function" ? page.sandboxName() : (page.sandboxId || "Sandbox");
        clear(cpuSlot.body);
        cpuSlot.body.appendChild(lineChart({
          points: series.map((p) => ({ t: p.t, v: typeof p.cpuPct === "number" ? p.cpuPct : null })),
          max: 100,
          format: formatPercent,
          label: sandboxLabel + " CPU % history",
        }));
        clear(memSlot.body);
        memSlot.body.appendChild(lineChart({
          points: series.map((p) => ({ t: p.t, v: typeof p.memBytes === "number" ? p.memBytes : null })),
          format: formatBytes,
          label: sandboxLabel + " Memory history",
        }));
        clear(diskSlot.body);
        diskSlot.body.appendChild(lineChart({
          points: series.map((p) => ({ t: p.t, v: typeof p.diskBytes === "number" ? p.diskBytes : null })),
          format: formatBytes,
          label: sandboxLabel + " Disk history",
        }));
      } catch (err) {
        if (!handle || !handle.node.isConnected) return;
        line.textContent = err instanceof ApiError ? err.message : "Could not reach the server.";
        line.hidden = false;
      }
    }

    for (const r of ranges) {
      const chip = el("button", "range-chip", r.label);
      chip.type = "button";
      chip.setAttribute("aria-pressed", r.key === range ? "true" : "false");
      if (r.key === range) chip.classList.add("is-active");
      chip.addEventListener("click", () => {
        range = r.key;
        for (const entry of rangeButtons) {
          const active = entry.key === range;
          entry.node.classList.toggle("is-active", active);
          entry.node.setAttribute("aria-pressed", active ? "true" : "false");
        }
        load();
      });
      rangeButtons.push({ key: r.key, node: chip });
      rangeBox.appendChild(chip);
    }

    const close = button("Close", "btn-outline");
    close.addEventListener("click", () => handle.close());
    handle = openModal({
      title: "Usage",
      wide: true,
      body: [current, rangeBox, charts, line],
      actions: [close],
    });
    load();
  }

  return { internet, assistant, addons, ports, instructions, usage, stop, reset, backups, delete: remove, password, savedForNextStart };
}
