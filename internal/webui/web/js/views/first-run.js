/* first-run.js — the first-run setup screen (Plan C Task 2).

   Shown while the machine has no passphrase. Two steps on one screen:

   A. Model endpoint. POST /api/server/model takes {host, port, key}
      (internal/api/server_routes.go saveModel — host+port, not a base URL;
      the model NAME is per-sandbox, decided by the wizard, not here).
      "Test connection" saves first and then POSTs /api/server/model/test,
      because testModel probes the SAVED endpoint; the result line goes
      green on the probe answering, red with the server's honest
      "Could not reach host:port. Check the address…" sentence otherwise.
      The key field is a password input and is never re-populated.

   B. Household passphrase. POST /api/server/passphrase is the one
      bootstrap write allowed without a session (there is no way to have a
      cookie yet); confirm-match is guarded client-side and the server's
      own refusal ("Passphrase already set.") still surfaces verbatim.
      On success the screen signs the browser straight in with the
      passphrase it just set and lands on #/server — the checklist.

   Both routes demand the X-Requested-With header, which apiFetch attaches
   to every mutation. No innerHTML: every server string lands in a text
   node.

   Layout (Task 9, audit M4+m1): one wider .panel-setup holding two
   .setup-section blocks separated by a hairline. Each section owns its own
   controls — the model section keeps Host+Port (a .field-row, side by side
   on desktop), the API key, the Save/Test connection row AND the result
   line; the passphrase section keeps its fields, the Set passphrase button
   and the error line. Nothing commits between the sections, and the whole
   surface plus the footer honesty line fits a 1280x800 viewport.
*/

import { apiFetch, ApiError } from "/js/api.js";
import { el, clear } from "/js/ui.js";

export function renderFirstRun(ctx) {
  const view = document.getElementById("view");
  clear(view);

  const panel = el("section", "panel panel-setup");
  panel.appendChild(el("h1", "panel-title", "Set up this server"));
  panel.appendChild(el("p", "panel-note",
    "Nothing is configured on this server yet. This screen sets the model endpoint and the household passphrase. It is only shown while no passphrase exists."));

  /* ---------------- step A: the model endpoint ---------------- */
  // The section owns EVERYTHING of step A — fields, commit row and result
  // line — so the verbs can never read as belonging to the passphrase
  // section below (audit M4).
  const modelSection = el("section", "setup-section");
  modelSection.appendChild(el("h2", "panel-title", "Model endpoint"));
  modelSection.appendChild(el("p", "panel-note",
    "The OpenAI-compatible server every sandbox's assistant talks to."));

  const hostField = field("Host", "text", "192.168.1.20");
  hostField.input.autocomplete = "on";
  const portField = field("Port", "text", "8000");
  portField.input.inputMode = "numeric";
  const keyField = field("API key (optional)", "password", "");
  keyField.input.autocomplete = "new-password"; // never re-populated
  // Host + Port share one row on desktop and stack on phones (.field-row).
  const addressRow = el("div", "field-row");
  addressRow.appendChild(hostField.node);
  addressRow.appendChild(portField.node);
  modelSection.appendChild(addressRow);
  modelSection.appendChild(keyField.node);

  const endpointActions = el("div", "actions");
  // Final-review m1: the model section's Save is the section's filled CTA
  // (the same verb in the model dialog is filled) — an operator can set only
  // the passphrase and leave the endpoint unsaved, and the hierarchy says
  // which verb carries the section. Test connection stays the outline probe.
  const saveButton = el("button", "btn btn-primary", "Save");
  saveButton.type = "button";
  const testButton = el("button", "btn btn-outline", "Test connection");
  testButton.type = "button";
  endpointActions.appendChild(saveButton);
  endpointActions.appendChild(testButton);
  modelSection.appendChild(endpointActions);

  const endpointLine = el("p", "result-line is-muted");
  endpointLine.hidden = true;
  endpointLine.setAttribute("role", "status");
  modelSection.appendChild(endpointLine);
  panel.appendChild(modelSection);

  function modelBody() {
    return {
      host: hostField.input.value.trim(),
      port: Number(portField.input.value) || 0, // 0 -> the server's own "Port must be between 1 and 65535."
      key: keyField.input.value,
    };
  }

  function setLine(kind, text) {
    endpointLine.className = "result-line " + kind;
    endpointLine.textContent = text;
    endpointLine.hidden = false;
  }

  // saveModel answers the form as it stands; returns true when stored.
  async function saveEndpoint() {
    setLine("is-muted", "Saving…");
    try {
      await apiFetch("/api/server/model", { method: "POST", body: modelBody() });
      return true;
    } catch (err) {
      setLine("is-bad", err instanceof ApiError ? err.message : "Could not reach the server.");
      return false;
    }
  }

  async function save() {
    saveButton.disabled = true;
    if (await saveEndpoint()) setLine("is-muted", "Model endpoint saved.");
    saveButton.disabled = false;
  }

  async function test() {
    testButton.disabled = true;
    if (await saveEndpoint()) {
      setLine("is-muted", "Testing the saved endpoint…");
      try {
        await apiFetch("/api/server/model/test", { method: "POST" });
        setLine("is-ok", "Reached the model endpoint.");
      } catch (err) {
        setLine("is-bad", err instanceof ApiError ? err.message : "Could not reach the server.");
      }
    }
    testButton.disabled = false;
  }

  saveButton.addEventListener("click", save);
  testButton.addEventListener("click", test);

  /* ---------------- step B: the household passphrase ---------------- */
  // Its own section: heading, note, the field pair, the commit verb and the
  // error line all live inside .setup-section — a required step that reads
  // as optional because it sat below the fold is the bug this fixes.
  const passSection = el("section", "setup-section");
  passSection.appendChild(el("h2", "panel-title", "Household passphrase"));
  passSection.appendChild(el("p", "panel-note",
    "The one password for this page. Everyone who knows it manages every sandbox on this server."));

  const passField = field("Household passphrase", "password", "");
  passField.input.autocomplete = "new-password";
  const repeatField = field("Repeat passphrase", "password", "");
  repeatField.input.autocomplete = "new-password";
  const passRow = el("div", "field-row");
  passRow.appendChild(passField.node);
  passRow.appendChild(repeatField.node);
  passSection.appendChild(passRow);

  const passActions = el("div", "actions");
  const passButton = el("button", "btn btn-primary", "Set passphrase");
  passButton.type = "button";
  passActions.appendChild(passButton);
  passSection.appendChild(passActions);

  const passLine = el("p", "error-line");
  passLine.hidden = true;
  passLine.setAttribute("role", "alert");
  passSection.appendChild(passLine);
  panel.appendChild(passSection);

  async function setPassphrase() {
    passButton.disabled = true;
    passLine.hidden = true;
    if (passField.input.value !== repeatField.input.value) {
      passLine.textContent = "The two passphrases do not match.";
      passLine.hidden = false;
      passButton.disabled = false;
      return;
    }
    try {
      await apiFetch("/api/server/passphrase",
        { method: "POST", body: { passphrase: passField.input.value } });
    } catch (err) {
      passLine.textContent =
        err instanceof ApiError ? err.message : "Could not reach the server.";
      passLine.hidden = false;
      passButton.disabled = false;
      return;
    }
    // The passphrase now exists; sign this browser straight in with it so
    // the checklist can be read. If that fails the passphrase is still set:
    // say so plainly instead of pretending setup ended.
    try {
      await apiFetch("/api/session",
        { method: "POST", body: { passphrase: passField.input.value } });
    } catch (err) {
      passLine.textContent =
        "Passphrase set, but sign-in did not complete: " +
        (err instanceof ApiError ? err.message : "could not reach the server.");
      passLine.hidden = false;
      passButton.disabled = false;
      return;
    }
    ctx.afterSetup(); // lands on #/server and re-reads GET /api/state
  }
  passButton.addEventListener("click", setPassphrase);
  for (const f of [passField, repeatField]) {
    f.input.addEventListener("keydown", (event) => {
      if (event.key === "Enter") setPassphrase();
    });
  }

  view.appendChild(panel);
  hostField.input.focus();
}

// field builds one labelled input; a password input never echoes a stored
// value because none is ever handed in.
function field(labelText, type, placeholder) {
  const node = el("label", "field");
  node.appendChild(el("span", "field-label", labelText));
  const input = document.createElement("input");
  input.type = type;
  if (placeholder) input.placeholder = placeholder;
  node.appendChild(input);
  return { node, input };
}
