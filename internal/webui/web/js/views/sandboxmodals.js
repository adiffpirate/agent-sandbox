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

   Lazy probes (model list, Docker catalog, web provider catalog) are
   cached HERE; each modal redraws in place when its probe lands, and the
   redraw no-ops once the modal is gone (isConnected guard). The web
   provider catalog is cached at MODULE level and exported (webCatalogNow
   / getWebCatalog) because the Add-ons CARD reads it too for the provider
   label word — the JS never hardcodes a provider id, label or host; the
   words come straight from the GET /api/server/web-providers rows.
*/

import { apiFetch, ApiError } from "/js/api.js";
import { el, clear, openModal, toast } from "/js/ui.js";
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

/* ---- web provider catalog: one shared lazy read (see header note) ------
   GET /api/server/web-providers is static and read-only, so the panel
   fetches it at most once per session. webCatalogNow() answers null until
   the read lands (the honest "still reading…" state in the modals) and
   webCatalogNote carries the failure sentence when it failed; the JS
   keeps no provider ids, labels or hosts of its own anywhere. */
let webCatalog = null;
let webCatalogNote = "";
let webCatalogPromise = null;

export function webCatalogNow() {
  return webCatalog; // null = still unread; else the catalog rows, in display order
}

export function getWebCatalog() {
  if (!webCatalogPromise) {
    webCatalogPromise = (async () => {
      try {
        const data = await apiFetch("/api/server/web-providers");
        webCatalog = data && Array.isArray(data.providers) ? data.providers : [];
      } catch (err) {
        webCatalog = [];
        webCatalogNote = err instanceof ApiError
          ? err.message
          : "The provider list could not be read.";
      }
      if (webCatalog.length === 0 && webCatalogNote === "") {
        webCatalogNote = "This server does not offer any web browse providers.";
      }
      return webCatalog;
    })();
  }
  return webCatalogPromise;
}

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

export function createSandboxModals(page) {
  let modelProbe = null; // null = not loaded; else {manual, models, note}
  let modelLoading = false;
  let assistantRedraw = null; // set while the Assistant modal is mounted
  let catalog = null; // null = not loaded; else the docker/images DTO
  let catalogLoading = false;
  let addonRedraw = null; // set while the Add-ons modal is mounted
  let webRedraw = null; // set while a modal that reads the provider catalog is mounted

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

    // While web browse is on and this draft sits in sites mode, the
    // provider's hosts belong to the add-on, not to the user: they render
    // as locked chips (no ×) — the server re-unions them on every write
    // anyway — and their removal is the add-ons toggle's job.
    function lockedDomains() {
      if (draft.networkMode !== "sites") return [];
      const web = (page.settings().addons || {}).web || {};
      if (!web.enabled) return [];
      const row = (webCatalogNow() || []).find((p) => p.id === web.provider);
      return row ? row.domains : [];
    }

    function redraw() {
      // Only while mounted: the provider catalog can land late.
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
        bodyBox.appendChild(sitesEditor(() => draft.domains, () => redraw(), lockedDomains));
        if (webCatalogNow() === null
          && ((page.settings().addons || {}).web || {}).enabled) {
          getWebCatalog().then(() => { if (webRedraw === redraw) redraw(); });
        }
      }
    }

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const save = button("Save", "btn-outline");
    save.addEventListener("click", () => {
      if (draft.networkMode === "sites" && draft.domains.length === 0) {
        line.textContent = "Add at least one site, or pick a different internet option.";
        line.hidden = false;
        return;
      }
      save.disabled = true;
      page.patch(
        { networkMode: draft.networkMode, domains: draft.networkMode === "sites" ? draft.domains : [] },
        handle, line, save,
      );
    });
    handle = openModal({
      title: "Internet access",
      body: [note, restartNote, bodyBox, line],
      actions: [cancel, save],
    });
    webRedraw = redraw;
    redraw();
  }

  /* ----------------- Card 2: Assistant (agent + model) ------------------- */
  function assistant() {
    const draft = {
      agent: page.settings().agent || "opencode",
      model: page.settings().model || "",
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
    const save = button("Save", "btn-outline");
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
      save.disabled = true;
      page.patch({ agent: draft.agent, model: draft.model }, handle, line, save);
    });
    handle = openModal({
      title: "Assistant",
      body: [note, restartNote, bodyBox, line],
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

  /* ---- Card 5: Add-ons (docker pill + image catalog, web browse pill +
     provider tiles) -------------------------------------------------
     The server REPLACES the whole add-ons map on a settings PATCH, so one
     save carries BOTH rows — sending only the row the user touched would
     silently switch the other add-on off. Amended bounce rule
     (2026-12-02): changing the web row's enabled bit or provider DOES
     bounce a LIVE box (a per-sandbox safety kill-switch — off stops
     browsing now, on configures now), so this modal shows the pinned
     restart note and the page rides the restart job like any other
     bounce. Docker-only changes never bounce (their sync step runs
     inside Run), and on a STOPPED box nothing bounces: the page's Saved
     line reads "next start" there. The web-consent save additionally
     switches network mode, which bounces on its own.
     Consent: enabling web on a model-only box is what the server refuses
     outright, so the modal asks first: the digest-pinned warning body
     (verbatim, DOMAINS rendered from the catalog) replaces the plain
     note and the Save button reads "Switch & enable web browse" — that
     click IS the acknowledgement. */
  function addons() {
    const dockerAddon = (page.settings().addons || {}).docker || {};
    const webAddon = (page.settings().addons || {}).web || {};
    const draft = {
      enabled: !!dockerAddon.enabled,
      images: [...(dockerAddon.images || [])],
      webEnabled: !!webAddon.enabled,
      webProvider: webAddon.provider || "",
    };
    // The pinned restart note (same verbatim sentence as the Internet and
    // Assistant modals), but CONDITIONAL: an add-ons save bounces a live
    // box only when the WEB row actually changes (sandbox_routes.go
    // webRowChanged), so the note shows only while the draft's web row
    // (enabled bit, provider value) differs from the saved settings —
    // docker-only edits never bounce and must not flash it. redraw()
    // re-evaluates this on every toggle.
    const restartNote = el("p", "panel-note", "This restarts the sandbox to apply the change.");
    function webRowDiffers() {
      const saved = (page.settings().addons || {}).web || {};
      const provider = draft.webEnabled ? draft.webProvider : "";
      return !!saved.enabled !== draft.webEnabled
        || (saved.provider || "") !== provider;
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

    function addonRow(title, on, onToggle) {
      // Wizard-step5 row anatomy minus the icon: labelled body + On/Off pill.
      const row = el("div", "addon-row");
      const body = el("div", "addon-body");
      body.appendChild(el("b", "tile-title", title));
      row.appendChild(body);
      const pill = el("button", "pill", (on ? "On" : "Off") + " \u25be");
      pill.type = "button";
      pill.setAttribute("aria-expanded", String(on));
      pill.addEventListener("click", onToggle);
      row.appendChild(pill);
      return row;
    }

    function providerRow() {
      return (webCatalogNow() || []).find((row) => row.id === draft.webProvider) || null;
    }

    // Consent is about model-only boxes only: a sites box already carries
    // a whitelist the provider host joins, an "Everything" box already
    // reaches anything (both stay as-is, no downgrade), and web-on +
    // model-only is a state the server refuses, so it cannot be saved.
    function needsConsent() {
      return draft.webEnabled && (page.settings().network_mode || "model-only") === "model-only";
    }

    function ensureWebCatalog() {
      if (webCatalogNow() === null) {
        getWebCatalog().then(() => { if (webRedraw === redraw) redraw(); });
      }
    }

    function webProviderBox() {
      const cat = webCatalogNow();
      const box = el("div", "addon-picker");
      if (cat === null) {
        box.appendChild(el("p", "panel-note", "Reading the provider list\u2026"));
        return box;
      }
      if (cat.length === 0) {
        // Honest empty state — or the read's own refusal sentence.
        box.appendChild(el("p", "result-line is-muted",
          webCatalogNote || "This server does not offer any web browse providers."));
        return box;
      }
      box.appendChild(tileGroup({
        name: "web",
        columns: true,
        entries: cat.map((row) => ({ value: row.id, title: row.label, desc: row.blurb })),
        selected: draft.webProvider,
        onSelect: (value) => { draft.webProvider = value; redraw(); },
      }));
      return box;
    }

    function redraw() {
      // Only meaningful while this modal is mounted; the probes can land late.
      if (!handle || !handle.node.isConnected) return;
      clear(bodyBox);

      bodyBox.appendChild(addonRow("Docker", draft.enabled, () => {
        draft.enabled = !draft.enabled;
        if (!draft.enabled) draft.images = []; // an off add-on never carries images
        redraw();
      }));
      if (draft.enabled) bodyBox.appendChild(imageBox());

      if (draft.webEnabled && !draft.webProvider) {
        const cat = webCatalogNow();
        if (cat && cat.length) draft.webProvider = cat[0].id; // the catalog's first row is its default
      }
      bodyBox.appendChild(addonRow("Web browse", draft.webEnabled, () => {
        draft.webEnabled = !draft.webEnabled;
        if (draft.webEnabled) ensureWebCatalog(); // the tiles need the catalog now
        redraw();
      }));
      if (draft.webEnabled) {
        bodyBox.appendChild(webProviderBox());
        const picked = needsConsent() ? providerRow() : null;
        if (picked) {
          // The consent warning (digest-pinned, verbatim; DOMAINS rendered
          // from the picked provider's catalog row) in place of the plain
          // note, next to the swapped footer button.
          bodyBox.appendChild(el("p", "panel-note",
            "Web browse lets the assistant search the web and read pages through a provider. "
            + "It needs internet access. Accepting switches this sandbox to \"Only these sites\" "
            + "mode: only the provider's address (" + picked.domains.join(", ") + ") stays "
            + "allowed \u2014 nothing else, and nothing on your home network. The sandbox restarts."));
        }
      }
      // The consent swap: the button click IS the acknowledgement (the
      // spec's checkbox-free pattern) — the label states the whole verb.
      save.textContent = needsConsent() ? "Switch & enable web browse" : "Save";
      // Live box AND a changed web row → the bounce is coming, say so;
      // a stopped box or a docker-only draft keeps the note hidden.
      restartNote.hidden = !(page.isRunning() && webRowDiffers());
    }

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const save = button("Save", "btn-outline");
    save.addEventListener("click", () => {
      if (draft.enabled && !catalog) {
        line.textContent = "Still reading the server's image list. Try again in a moment.";
        line.hidden = false;
        return;
      }
      if (draft.webEnabled) {
        if (webCatalogNow() === null) {
          line.textContent = "Still reading the provider list. Try again in a moment.";
          line.hidden = false;
          return;
        }
        if (!draft.webProvider) {
          line.textContent = "Pick a web browse provider.";
          line.hidden = false;
          return;
        }
      }
      save.disabled = true;
      const body = {
        // One PATCH, both rows: the server replaces the whole add-ons map.
        addons: {
          docker: { enabled: draft.enabled, images: draft.enabled ? draft.images : [] },
          web: { enabled: draft.webEnabled, provider: draft.webEnabled ? draft.webProvider : "" },
        },
      };
      const picked = providerRow();
      if (draft.webEnabled && needsConsent() && picked) {
        // Consent save: the same PATCH switches the mode and carries the
        // whitelist the warning promised — current domains ∪ the picked
        // provider's catalog hosts. The server re-unions on every write
        // regardless, but the modal said this exact list, so this is the
        // list sent.
        body.networkMode = "sites";
        body.domains = [...(page.settings().domains || [])];
        // Match the server's normalizeDomain fold (sandbox_routes.go): ALL
        // internal whitespace stripped plus lowercase — for the dedup
        // comparison only; stored entries are still SENT as entered.
        const foldDomain = (d) => String(d).split(/\s+/).join("").toLowerCase();
        for (const domain of picked.domains) {
          if (!body.domains.some((d) => foldDomain(d) === foldDomain(domain))) {
            body.domains.push(domain);
          }
        }
      }
      page.patch(body, handle, line, save);
    });
    handle = openModal({
      title: "Add-ons",
      body: [restartNote, bodyBox, line],
      actions: [cancel, save],
    });
    addonRedraw = redraw;
    webRedraw = redraw;
    redraw();
    if (!catalog && !catalogLoading) loadCatalog();
    if (draft.webEnabled) ensureWebCatalog();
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

  /* ---- Card 7: Stop (amber confirm, digest one-liner verbatim) ---------- */
  function stop() {
    const line = errorLine();
    let handle = null;
    const cancel = button("Cancel", "btn-outline");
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
    const cancel = button("Cancel", "btn-outline");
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
     page". ACTUAL route semantics (internal/api restoreHome +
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

    const cancel = button("Cancel", "btn-outline");
    cancel.addEventListener("click", () => handle.close());
    const act = button("Restore", "btn-outline");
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
    const cancel = button("Cancel", "btn-outline");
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

  return { internet, assistant, addons, stop, reset, backups, delete: remove, savedForNextStart };
}
