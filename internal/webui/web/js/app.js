/* app.js — panel scaffold (Plan C Task 1).

   What is real here: the shell, the theme toggle, the api.js client, and a
   working sign-in against POST /api/session. What is NOT here yet, by plan:
   the dashboard (Task 3), wizard (Task 4), sandbox page (Task 5), files and
   logs (Task 6), this-server (Task 7) — js/views/* arrive with those tasks.

   XSS house rule (Task 10 pins it in the browser): dynamic values never
   reach innerHTML. Everything below builds DOM nodes with createElement and
   textContent; strings from the server (error messages, names) go through
   text nodes only.
*/

import { apiFetch, getState, ApiError } from "/js/api.js";

/* ---------- tiny DOM helpers (textContent-only by construction) ---------- */

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

function svgIcon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("class", "icon");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#icon-" + name);
  svg.appendChild(use);
  return svg;
}

function clear(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
}

/* --------------------------- theme toggle ------------------------------ */
/* auto follows the OS; light/dark pin it. Choice persists in localStorage
   under "asb-theme" and lands on <html data-theme=…>. The inline snippet in
   index.html applies the stored value before first paint; we wire the
   button and the cycle (auto -> light -> dark -> auto) here. */

const THEME_KEY = "asb-theme";
const THEME_ORDER = ["auto", "light", "dark"];

function storedTheme() {
  let value = "auto";
  try {
    const raw = localStorage.getItem(THEME_KEY);
    if (THEME_ORDER.includes(raw)) value = raw;
  } catch { /* storage blocked: stay on auto */ }
  return value;
}

function applyTheme(mode) {
  if (mode === "auto") {
    delete document.documentElement.dataset.theme;
  } else {
    document.documentElement.dataset.theme = mode;
  }
  const darkActive =
    mode === "dark" ||
    (mode === "auto" && window.matchMedia("(prefers-color-scheme: dark)").matches);
  const button = document.getElementById("theme-toggle");
  if (!button) return;
  button.textContent = "";
  button.appendChild(svgIcon(darkActive ? "moon" : "sun"));
  button.setAttribute(
    "aria-label",
    "Theme: " + mode + " (click for " + THEME_ORDER[(THEME_ORDER.indexOf(mode) + 1) % THEME_ORDER.length] + ")"
  );
}

function initTheme() {
  let mode = storedTheme();
  applyTheme(mode);
  const button = document.getElementById("theme-toggle");
  if (!button) return;
  button.addEventListener("click", () => {
    mode = THEME_ORDER[(THEME_ORDER.indexOf(mode) + 1) % THEME_ORDER.length];
    try {
      if (mode === "auto") localStorage.removeItem(THEME_KEY);
      else localStorage.setItem(THEME_KEY, mode);
    } catch { /* storage blocked: cycle still applies for this visit */ }
    applyTheme(mode);
  });
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
    if (mode === "auto") applyTheme(mode);
  });
}

/* --------------------------- header status ----------------------------- */

function setStatus(state) {
  const span = document.getElementById("server-status");
  if (!span) return;
  clear(span);
  if (!state) return;
  const dot = el("span", "status-dot is-live");
  const count = state.sandboxes ? state.sandboxes.length : 0;
  span.appendChild(dot);
  span.appendChild(document.createTextNode(" ready \u2014 " + count + (count === 1 ? " sandbox" : " sandboxes")));
}

/* ---------------- sign-in placeholder (Task 2 finishes this) ------------ */
/* Rendered only when GET /api/state answers 401 (or firstRun sends us here
   early). Honest error line; the message comes from the server envelope and
   is inserted as a text node. */

function renderSignIn(note) {
  const view = document.getElementById("view");
  clear(view);

  const panel = el("section", "panel");
  panel.appendChild(el("h1", "panel-title", "Sign in"));
  if (note) panel.appendChild(el("p", "panel-note", note));
  else panel.appendChild(el("p", "panel-note", "This is the home-server panel. Enter the household passphrase."));

  const field = el("label", "field");
  field.appendChild(el("span", "field-label", "Passphrase"));
  const input = document.createElement("input");
  input.type = "password";
  input.autocomplete = "current-password";
  field.appendChild(input);
  panel.appendChild(field);

  const actions = el("div", "actions");
  const button = el("button", "btn btn-primary", "Sign in");
  button.type = "button";
  actions.appendChild(button);
  panel.appendChild(actions);

  const errorLine = el("p", "error-line");
  errorLine.hidden = true;
  errorLine.setAttribute("role", "alert");
  panel.appendChild(errorLine);
  view.appendChild(panel);
  input.focus();

  async function submit() {
    button.disabled = true;
    errorLine.hidden = true;
    try {
      await apiFetch("/api/session", { method: "POST", body: { passphrase: input.value } });
      boot(); // signed in: re-read state and render the right landing view
    } catch (err) {
      errorLine.textContent =
        err instanceof ApiError ? err.message : "Could not reach the server.";
      errorLine.hidden = false;
      button.disabled = false;
      input.focus();
    }
  }
  button.addEventListener("click", submit);
  input.addEventListener("keydown", (event) => {
    if (event.key === "Enter") submit();
  });
}

/* ------------------------- scaffold landing view ------------------------ */
/* Shown once a session is confirmed, until the real views land. It says so
   honestly instead of pretending the panel is finished. */

function renderScaffold(state) {
  const view = document.getElementById("view");
  clear(view);

  const card = el("section", "card");
  card.appendChild(el("h2", null, "Panel shell ready"));
  card.appendChild(el("p", null,
    "Signed in. The dashboard, wizard and management views arrive in the next " +
    "tasks of this plan; until then this placeholder stands in for them."));
  const meta = el("p", "panel-note",
    (state.sandboxes && state.sandboxes.length ? state.sandboxes.length : 0) +
    " sandbox(es) registered" +
    (state.jobs && state.jobs.length ? " \u00b7 " + state.jobs.length + " job(s) running" : ""));
  card.appendChild(meta);
  view.appendChild(card);
}

/* -------------------------------- boot --------------------------------- */

async function boot() {
  try {
    const state = await getState();
    setStatus(state);
    if (state.firstRun) {
      // First-run wizard is Task 2's job; be honest about it, but point at
      // the bootstrap route that already works (POST /api/server/passphrase).
      renderSignIn("This server has no passphrase yet. Setting one starts here \u2014 the full first-run checklist arrives with the next task.");
      return;
    }
    renderScaffold(state);
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      setStatus(null);
      renderSignIn();
      return;
    }
    const view = document.getElementById("view");
    clear(view);
    const card = el("section", "card");
    card.appendChild(el("h2", null, "Cannot reach the server"));
    card.appendChild(el("p", null, err instanceof ApiError ? err.message : "Unknown error."));
    view.appendChild(card);
  }
}

// A 401 from ANY api.js call (session expired mid-use) drops the panel back
// to sign-in without waiting for a manual reload.
window.addEventListener("asb:unauthorized", () => {
  const view = document.getElementById("view");
  if (view && !view.querySelector("input[type=password]")) renderSignIn("The session ended. Sign in again.");
});

initTheme();
boot();
