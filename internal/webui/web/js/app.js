/* app.js — panel shell: theme, header, hash router, boot (Plan C Tasks 2-3).

   What is real here: the shell, the theme toggle, the api.js client, the
   hash router, sign-in (js/views/signin.js), the first-run setup screen
   (js/views/first-run.js), the dashboard grid (js/views/dashboard.js),
   the five-step create wizard (js/views/wizard.js), the sandbox page
   (js/views/sandbox.js) and its files and logs sub-pages
   (js/views/files.js, js/views/logs.js), and the This-server page with its
   rebuild dialog and Docker manager (js/views/server.js).
   What is NOT here yet, by plan: the About card's update check (Task 8
   wires the update engine to the placeholder that page shows today).

   Router contract:
   - #/        dashboard (console grid, js/views/dashboard.js)
   - #/server  this-server page (js/views/server.js): the six cards, the
               rebuild dialog, the Docker image manager, the inline
               long-action block for build/pull jobs
   - #/new     five-step create wizard (js/views/wizard.js)
   - #/s/<id>  sandbox page (js/views/sandbox.js); optional /files and
               /logs sub-hashes, id and sub passed to the view as
               params = {id, sub} (the id is percent-decoded from the hash)
   - #/signin  sign-in (guest-only)
   - #/setup   first-run setup (guest-only; reached from the sign-in
               screen's own entry point — unauthenticated GET /api/state
               answers 401 and carries no firstRun flag, so the panel
               cannot discover first run on its own; the setup routes
               answer honestly if the machine is already configured)
   Unknown hashes fall back to #/. Guest routes bounce to #/ when a session
   is present; protected routes render sign-in when it is not (the hash
   stays put, so a deep link survives the sign-in). Views receive
   (ctx, params); params is null for the exact-match routes above.

   Cleanup contract (plan decision 2): a view function must be SYNC and may
   return a cleanup function directly; the router calls that hook before
   rendering any next view (and when a 401 swaps in the sign-in screen). A
   top-level `async` view CANNOT register cleanup — its Promise return value
   is ignored and its EventSources/poll timers leak — so do async work
   INSIDE the view and return the hook synchronously. Views that hold
   EventSources or poll timers MUST return one — the dashboard does.

   XSS house rule (Task 10 pins it in the browser): dynamic values never
   reach innerHTML; every builder here is el()/textContent from ui.js.
*/

import { getState, ApiError } from "/js/api.js";
import { el, svgIcon, clear } from "/js/ui.js";
import { renderSignIn } from "/js/views/signin.js";
import { renderFirstRun } from "/js/views/first-run.js";
import { renderDashboard } from "/js/views/dashboard.js";
import { renderWizard } from "/js/views/wizard.js";
import { renderSandbox } from "/js/views/sandbox.js";
import { renderServer } from "/js/views/server.js";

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
/* "● ready — N sandboxes" (mockup digest, This-server header). The dot and
   count only show once a session made GET /api/state readable. */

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

/* ------------------------------- session ------------------------------- */
/* null: not fetched yet; false: no session (401); object: the GET /api/state
   DTO, refreshed by boot() after every sign-in and setup.
   hadSession: this visit has at least one successful authenticated state
   read behind it — the difference between "the session ended" and a cold
   first visit that never had one. unreachableError: set when boot() could
   not reach the daemon at all (network error, not a 401); it is STICKY
   until a getState succeeds, so a later hashchange cannot quietly flip the
   honest "Cannot reach the server" card into a sign-in screen that implies
   we know the server is asking for a session when in fact we cannot talk
   to it at all. */

let session = null;
let hadSession = false;
let unreachableError = null;

const ROUTES = {
  "#/": { view: renderDashboard },
  "#/server": { view: renderServer },
  "#/new": { view: renderWizard },
  "#/signin": { view: renderSignIn, guest: true },
  "#/setup": { view: renderFirstRun, guest: true },
};

// The sandbox routes carry their id in the hash, so they cannot live in the
// exact-match ROUTES table. The /files and /logs sub-hashes reach
// renderSandbox's params.sub, which dispatches to js/views/files.js and
// js/views/logs.js (Task 6); this resolution and the cleanup contract are
// untouched by that dispatch.
const SANDBOX_HASH = /^#\/s\/([^/]+)(?:\/(files|logs))?$/;
const SANDBOX_ROUTE = { view: renderSandbox };

function resolveRoute() {
  const hash = location.hash || "#/";
  if (ROUTES[hash]) return { route: ROUTES[hash], params: null };
  const match = SANDBOX_HASH.exec(hash);
  if (match) {
    try {
      return {
        route: SANDBOX_ROUTE,
        params: { id: decodeURIComponent(match[1]), sub: match[2] || "" },
      };
    } catch {
      // A malformed percent-escape in the id is just an unknown hash.
    }
  }
  return { route: ROUTES["#/"], params: null }; // unknown hashes fall back to #/
}

const ctx = {
  note: "", // sign-in note override ("The session ended. Sign in again.")
  state: null, // the live GET /api/state DTO; renderRoute refreshes it per route
  // A view that learns fresher state (the dashboard's job polling) hands it
  // here so the header status and the next route render stay in step — this
  // updates the shell's copy WITHOUT re-rendering the current view.
  setState(state) {
    session = state;
    ctx.state = state;
    hadSession = true;
    unreachableError = null;
    setStatus(state);
  },
  afterSignIn() {
    ctx.note = "";
    if (currentHash() === "#/signin") history.replaceState(null, "", "#/");
    boot();
  },
  afterSetup() {
    history.replaceState(null, "", "#/server"); // land on the checklist
    boot();
  },
};

/* The router owns at most one view cleanup (see the cleanup contract in the
   header). It runs before every route render and before the 401 sign-in
   swap, so a view's EventSources and poll timers die with its DOM. */
let viewCleanup = null;

function cleanupView() {
  const fn = viewCleanup;
  viewCleanup = null;
  if (fn) fn();
}

function mountResult(result) {
  viewCleanup = typeof result === "function" ? result : null;
}

function currentHash() {
  const hash = location.hash || "#/";
  return ROUTES[hash] ? hash : "#/";
}

function renderRoute() {
  cleanupView();
  if (unreachableError) {
    // Sticky: while the daemon is unreachable we refuse to render ANY
    // route — a sign-in screen would claim knowledge we cannot have.
    // Only a successful getState (boot) lifts this.
    setStatus(null);
    ctx.state = null;
    renderUnreachable(unreachableError);
    return;
  }
  const { route, params } = resolveRoute();
  if (session === null) return; // boot() renders when the state arrives
  if (session) {
    setStatus(session);
    if (route.guest) {
      history.replaceState(null, "", "#/");
      renderRoute();
      return;
    }
    ctx.state = session;
    mountResult(route.view(ctx, params));
    return;
  }
  setStatus(null);
  ctx.state = session;
  if (route.guest) mountResult(route.view(ctx, params));
  else mountResult(renderSignIn(ctx)); // hash stays put: the sign-in lands back on it
}

/* Unreachable daemon (network error, not 401): state cannot be known. */
function renderUnreachable(err) {
  const view = document.getElementById("view");
  clear(view);
  const card = el("section", "card");
  card.appendChild(el("h2", null, "Cannot reach the server"));
  card.appendChild(el("p", null, err instanceof ApiError ? err.message : "Unknown error."));
  view.appendChild(card);
}

/* -------------------------------- boot --------------------------------- */

async function boot() {
  try {
    session = await getState();
    hadSession = true;
    unreachableError = null;
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      session = false;
      unreachableError = null;
      renderRoute();
      return;
    }
    session = false;
    unreachableError = err; // sticky until the next successful getState
    setStatus(null);
    ctx.state = null;
    cleanupView();
    renderUnreachable(err);
    return;
  }
  renderRoute();
}

// A 401 from ANY api.js call drops the panel back to sign-in without waiting
// for a manual reload — but the copy depends on what actually happened:
// the "session ended" sentence is true only if this visit HAD a working
// session (hadSession); a cold first visit sees the plain sign-in note.
// While the initial boot fetch is still in flight (session === null) the
// listener stays out of the way entirely — boot()'s own catch renders the
// right screen, and there is no session that could have ended.
// The password-input check (kept from Task 1) is the loop guard: if the
// screen the failing call came from is itself a sign-in or first-run form,
// its own inline error line stays visible and no re-render happens.
window.addEventListener("asb:unauthorized", () => {
  if (session === null) return;
  session = false;
  const view = document.getElementById("view");
  if (view && !view.querySelector("input[type=password]")) {
    if (hadSession) ctx.note = "The session ended. Sign in again.";
    cleanupView(); // drop the dying view's EventSources and timers first
    mountResult(renderSignIn(ctx));
  }
});

window.addEventListener("hashchange", renderRoute);

initTheme();
boot();
