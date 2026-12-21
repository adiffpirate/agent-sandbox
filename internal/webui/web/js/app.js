/* app.js — panel shell: theme, hash router, boot (Plan C Tasks 2-3).

   What is real here: the shell, the theme toggle, the api.js client, the
   hash router, sign-in (js/views/signin.js), the first-run setup screen
   (js/views/first-run.js), the dashboard grid (js/views/dashboard.js),
   the five-step create wizard (js/views/wizard.js), the sandbox page
   (js/views/sandbox.js) and its files and logs sub-pages
   (js/views/files.js, js/views/logs.js), and the System Settings page with its
   rebuild dialog and Docker manager (js/views/server.js).
   What is NOT here yet, by plan: the About card's update check (Task 8
   wires the update engine to the placeholder that page shows today).

   The chrome AROUND the views (sidebar, topbar, drawer, status digest,
   contextual title, auth-aware guest mode) lives in js/shell.js (Homebase
   shell, Task 3.1); this file drives it at the same points where it used
   to poke the header directly: setShellMode where setChromeAuthed was,
   setActiveNav where updateActiveNav was, setStatus/setContextTitle/
   setSidebarSandboxes at the chrome update points below. The command
   palette (Task 3.4) lives in js/command.js; this file wires its state
   accessor, hash navigation, and the shared theme cycle at boot, and
   closes it on every route change, 401 swap, and the unreachable screen.

   Router contract:
   - #/        dashboard (console grid, js/views/dashboard.js)
   - #/server  System Settings page (js/views/server.js): the six cards, the
               rebuild dialog, the Docker image manager, the inline
               long-action block for build/pull jobs
   - (create is NOT a route: the wizard renders in the create overlay over the
     current page — js/views/wizard.js — opened by the topbar action or the
     dashboard ghost tile; an old #/new deep link falls back to #/)
   - #/s/<id>  sandbox page (js/views/sandbox.js); optional /files,
               /logs, and /assistant sub-hashes, id and sub passed to
               the view as params = {id, sub} (the id is percent-decoded
               from the hash). The #/s/<id>/assistant sub-route
               (Task 3.2, js/views/assistant.js) autohides the shell:
               topbar and footer out, the sidebar an overlay drawer
               opened by the floating Homebase pill, main a
               full-viewport stage for the agent's framed web UI.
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
import { el, svgIcon, clear, openOverlay, closeAllModals } from "/js/ui.js";
import {
  initShell,
  setShellMode,
  setActiveNav,
  setStatus,
  setContextTitle,
  setSidebarSandboxes,
  closeDrawer,
} from "/js/shell.js";
import { initCommandPalette, openPalette, closePalette } from "/js/command.js";
import { renderSignIn } from "/js/views/signin.js";
import { renderFirstRun } from "/js/views/first-run.js";
import { renderDashboard } from "/js/views/dashboard.js";
import { renderWizard } from "/js/views/wizard.js";
import { renderSandbox } from "/js/views/sandbox.js";
import { renderMonitor } from "/js/views/monitor.js";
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

/* The cycle lives in module state so the toggle button and the command
   palette action (Task 3.4, js/command.js) share ONE implementation:
   themeMode is the current choice, cycleTheme advances it, setTheme
   persists + applies it. The stored contract is unchanged: key
   "asb-theme", order auto -> light -> dark -> auto, setItem for
   light/dark, removeItem for auto, and <html data-theme> via applyTheme
   (the index.html pre-apply snippet reads the same key before first
   paint). */

let themeMode = "auto";

function persistTheme(mode) {
  try {
    if (mode === "auto") localStorage.removeItem(THEME_KEY);
    else localStorage.setItem(THEME_KEY, mode);
  } catch { /* storage blocked: cycle still applies for this visit */ }
}

function setTheme(mode) {
  themeMode = mode;
  persistTheme(mode);
  applyTheme(mode);
}

/* The two accessors the command palette consumes. */
function getTheme() {
  return themeMode;
}

function cycleTheme() {
  const next = THEME_ORDER[(THEME_ORDER.indexOf(themeMode) + 1) % THEME_ORDER.length];
  setTheme(next);
  return next;
}

function initTheme() {
  themeMode = storedTheme();
  applyTheme(themeMode);
  const button = document.getElementById("theme-toggle");
  if (!button) return;
  button.addEventListener("click", () => cycleTheme());
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
    if (themeMode === "auto") applyTheme(themeMode);
  });
}

/* --------------------------- chrome ownership --------------------------- */
/* The header status digest ("● ready — N sandboxes", or the honest
   "● setting up — N sandboxes" until the system image exists), the
   auth-aware chrome
   hiding, and the active-nav marking moved into js/shell.js (Homebase shell,
   Task 3.1): setStatus, setShellMode, setActiveNav, setContextTitle,
   setSidebarSandboxes. This file only decides WHEN they run — the same points
   as before (ctx.setState, renderRoute, renderUnreachable, the 401 swap).
   The guest rule is unchanged: nav + primary action are real affordances
   only for a signed-in visitor; for a guest they are HIDDEN, not merely
   inert (a link that goes nowhere is a fake affordance — spec decision).
   The wordmark and the theme toggle stay for everyone. */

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
// The sandbox id the current route is inside (any #/s/<id>…) — the sidebar
// list highlights that row even across live-state refreshes that bypass a
// route render (ctx.setState). Null outside a sandbox route.
let currentSandboxId = null;

const ROUTES = {
  "#/": { view: renderDashboard },
  "#/monitoring": { view: renderMonitor },
  "#/server": { view: renderServer },
  "#/signin": { view: renderSignIn, guest: true },
  "#/setup": { view: renderFirstRun, guest: true },
};

// The sandbox routes carry their id in the hash, so they cannot live in the
// exact-match ROUTES table. The /files, /logs, and /assistant sub-hashes
// reach renderSandbox's params.sub, which dispatches to js/views/files.js,
// js/views/logs.js (Task 6), and js/views/assistant.js (Task 3.2); this
// resolution and the cleanup contract are untouched by that dispatch.
const SANDBOX_HASH = /^#\/s\/([^/]+)(?:\/(files|logs|assistant))?$/;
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
    setSidebarSandboxes(state && state.sandboxes, currentSandboxId);
    // Ring the bell for views that follow live state WITHOUT re-rendering
    // (the assistant route reconciles its sandbox against every refresh;
    // plan §1.8). The fresh DTO rides as detail.
    window.dispatchEvent(new CustomEvent("asb:state", { detail: state }));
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
   swap, so a view's EventSources and poll timers die with its DOM.

   The create overlay's lifecycle rides the SAME hook (Review Focus #1): the
   shell owns openCreateOverlay and the closeActiveOverlay pointer, and
   cleanupView dismisses any open overlay BEFORE the next view renders. So a
   half-finished wizard can never survive a route change or a 401 sign-in
   swap and float over another screen. Task 4's overlay primitive registers
   its close() through registerOverlayClose; until then the pointer is null
   and dismissActiveOverlay is a no-op. */
let viewCleanup = null;
let closeActiveOverlay = null;

function registerOverlayClose(fn) {
  closeActiveOverlay = fn;
}

function dismissActiveOverlay() {
  const fn = closeActiveOverlay;
  closeActiveOverlay = null;
  if (fn) fn();
}

function cleanupView() {
  dismissActiveOverlay();
  // Final confirmation M2: every body-level modal (Files delete confirm,
  // System Settings dialogs, sandbox modals) dies with the view too. A live
  // destructive dialog must never survive a route change or the 401
  // sign-in swap — the central cleanup covers every view.
  closeAllModals({ restoreFocus: false });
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

/* The topbar's contextual heading for a route: the sandbox's name inside a
   sandbox route (the honest "Sandbox" fallback until/unless state resolves
   the name), "System Settings" on the server page, "Sandboxes" otherwise. */
function contextTitleFor(route, params) {
  if (params && params.id) {
    const sb = sandboxInState(params.id);
    return sb && sb.name ? sb.name : "Sandbox";
  }
  if (route === ROUTES["#/monitoring"]) return "Monitoring";
  if (route === ROUTES["#/server"]) return "System Settings";
  return "Sandboxes";
}

function sandboxInState(id) {
  const list = ctx.state && ctx.state.sandboxes ? ctx.state.sandboxes : [];
  for (const sb of list) {
    if (sb.id === id) return sb;
  }
  return null;
}

/* The router's assistant classification (Task 3.2): only the /assistant
   sub-route of a sandbox flips the shell into autohide mode
   (setShellMode assistant:true); every other route — including the guest,
   401, and unreachable paths — keeps the normal panel shell. */
function isAssistant(params) {
  return Boolean(params && params.sub === "assistant");
}

function renderRoute() {
  cleanupView();
  closeDrawer(); // a route change always dismisses an open drawer
  closePalette(); // …and the command palette: a hashchange must never leave it floating (Task 3.4)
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
  // Task 3.2: the /assistant sub-route autohides the shell. isAssistant is
  // the pure params classification; the session term in the call is the
  // guard that keeps the guest/401/unreachable paths at assistant: false —
  // a signed-out deep link must render the sign-in screen with normal
  // chrome, never an empty full-viewport stage.
  setShellMode({ authed: Boolean(session), assistant: isAssistant(params) && Boolean(session) });
  setActiveNav(location.hash || "#/");
  currentSandboxId = params && params.id ? params.id : null;
  if (session) {
    setStatus(session);
    if (route.guest) {
      history.replaceState(null, "", "#/");
      renderRoute();
      return;
    }
    ctx.state = session;
    setContextTitle(contextTitleFor(route, params));
    setSidebarSandboxes(session.sandboxes, currentSandboxId);
    mountResult(route.view(ctx, params));
    return;
  }
  setStatus(null);
  ctx.state = session;
  setContextTitle("");
  setSidebarSandboxes([], null);
  if (route.guest) mountResult(route.view(ctx, params));
  else mountResult(renderSignIn(ctx)); // hash stays put: the sign-in lands back on it
}

/* Unreachable daemon (network error, not 401): state cannot be known. */
function renderUnreachable(err) {
  setShellMode({ authed: false, assistant: false }); // nav + primary action go nowhere while offline
  closePalette(); // the honest offline screen never carries the palette
  setContextTitle("");
  currentSandboxId = null;
  setSidebarSandboxes([], null);
  const view = document.getElementById("view");
  clear(view);
  const card = el("section", "card");
  card.appendChild(el("h2", null, "Cannot reach the server"));
  card.appendChild(el("p", null, err instanceof ApiError ? err.message : "Unknown error."));
  view.appendChild(card);
}

/* --------------------------- create overlay ----------------------------- */
/* The one primary action's entry point. The create wizard renders into a
   body-level overlay — a panel over the CURRENT page with a semi-transparent
   backdrop — so the dashboard stays in context the whole time. The shell owns
   the lifecycle (pre-flight ruling): openCreateOverlay builds the overlay,
   renders the wizard into its sheet, and registers the overlay's close() with
   the router's cleanup so a route change or a 401 dismisses it. A
   half-finished wizard can never float over another screen (Review Focus #1).

   Two entry points call it: the topbar "New sandbox" button (initNewSandbox)
   and the dashboard's ghost tile, which dispatches "asb:create-sandbox"
   (dashboard.js can't import app.js — that would be a cycle — so it rings a
   bell the shell listens for). */
let createOverlay = null;

function openCreateOverlay() {
  if (createOverlay) return; // one create wizard at a time
  if (!session) return; // signed out: no wizard over the sign-in screen
  let wizardCleanup = null;
  const handle = openOverlay({
    label: "Create a sandbox",
    onDismiss: () => {
      createOverlay = null;
      if (wizardCleanup) wizardCleanup();
    },
  });
  createOverlay = handle;
  // Register the dismiss BEFORE rendering: if renderWizard ever throws
  // synchronously, the overlay is already open and a route change / 401 must
  // still be able to dismiss it (and clear the createOverlay guard).
  registerOverlayClose(handle.close);
  wizardCleanup = renderWizard(ctx, handle.sheet, {
    onClose: () => handle.close(),
    onCreated: () => {
      handle.close();
      // Land on the dashboard so the new card + "Setting up…" chip show.
      if ((location.hash || "#/") !== "#/") location.hash = "#/";
      else renderRoute();
    },
  });
  const first = handle.sheet.querySelector("button, input, select, a[href]");
  if (first) first.focus();
  else handle.sheet.focus();
}

function initNewSandbox() {
  const button = document.getElementById("new-sandbox");
  if (button) button.addEventListener("click", openCreateOverlay);
  window.addEventListener("asb:create-sandbox", openCreateOverlay);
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
  // A 401 means the visitor is signed out: hide the auth-aware chrome too, or
  // the nav and the live "New sandbox" action would float over the sign-in
  // screen as fake affordances (and a same-hash click would never re-run
  // renderRoute to hide them).
  setShellMode({ authed: false, assistant: false });
  closeDrawer();
  closePalette(); // the sign-out swap dismisses the palette too (Task 3.4)
  setContextTitle("");
  currentSandboxId = null;
  setSidebarSandboxes([], null);
  const view = document.getElementById("view");
  if (view && !view.querySelector("input[type=password]")) {
    if (hadSession) ctx.note = "The session ended. Sign in again.";
    cleanupView(); // drop the dying view's EventSources and timers first
    mountResult(renderSignIn(ctx));
  }
});

window.addEventListener("hashchange", renderRoute);

initTheme();
initNewSandbox();
initShell({ onPalette: () => openPalette() }); // the shell gates the trigger on auth and forwards here
/* Task 3.4: the command palette. getState IS the auth gate — a guest
   (false), a cold boot (null), or the unreachable screen all read as
   null, so the palette never opens without a session (and the shell
   hides the trigger for guests anyway). navigate rides the hash router;
   openCreate is the existing wizard opener; the theme actions reuse the
   shared cycle above. */
initCommandPalette({
  getState: () => (session && typeof session === "object" ? session : null),
  navigate: (hash) => { location.hash = hash; },
  openCreate: openCreateOverlay,
  getTheme,
  cycleTheme,
});
setShellMode({ authed: false, assistant: false }); // guest-first: no authenticated chrome flashes before boot resolves
boot();
