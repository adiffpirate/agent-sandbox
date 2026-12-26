/* shell.js — the Homebase shell chrome (Task 3.1, plan §1.8).

   Owns everything around <main id="view">: the sidebar (brand, primary nav,
   the sandbox list, the server-status digest, the account area, the theme
   toggle), the topbar (mobile drawer toggle, contextual title,
   command-palette trigger, the one primary "New sandbox" action),
   the drawer mechanics (ONE <aside id="sidebar"> that becomes a full-width
   TOP-sheet drawer on phones in BOTH shells; in the assistant route a fixed
   LEFT rail on desktop that expands on hover-intent (~0.3 s rest) or
   keyboard focus into the exact homepage sidebar, and a slim full-width TOP
   strip on phones whose whole surface opens the navigation as that same
   top-sheet drawer — never a second sidebar DOM), the backdrop, focus
   handling, and the auth-aware mode switch the CSS reads via
   #app[data-shell] / #app[data-authed].

   Mode contract:
   - data-shell="panel" (default) | "assistant" — Task 3.2 sets assistant
     for #/s/<id>/assistant; the CSS/JS here are already built for it.
   - data-authed="true"/"false" — guest chrome is minimal (wordmark + theme
     toggle only); the drawer REFUSES to open for guests: a link that goes
     nowhere is a fake affordance (spec decision).
   - On phones the panel topbar is a second tap-opener: the title/background
     area opens the nav sheet (buttons, links, inputs, and kbd chips keep
     their own doors — origin-guard), mirroring the assistant strip's
     tap-anywhere language.
   - The sidebar is inert + aria-hidden whenever it is not effectively
     visible (phone drawer closed in the panel shell), so keyboard focus and
     assistive tech never land in hidden chrome. In the assistant route on
     DESKTOP the fixed left sidebar is always visible: folded it is a narrow
     rail (home icon), and resting the pointer on it (~0.3 s) or focusing it
     with the keyboard expands it in flow into the same full navigation the
     homepage shows. On PHONES it is the top strip: tapping anywhere on it
     opens the top-sheet drawer (the wordmark carries aria-controls + the
     synced aria-expanded while phones+assistant, because the topbar toggle
     is hidden in that shell).
   - While a phone overlay drawer is open (authed only, panel shell), the
     .app-main column goes inert too — the topbar, the view, and the footer
     cannot take focus behind the drawer; the backdrop sits OUTSIDE .app-main
     and stays clickable. The assistant route's hover-expanded sidebar is in
     flow, so main stays live beside it. Guests never get the drawer, so
     they are never inert.

   House rules (AGENTS.md): the DOM is built only through
   createElement/textContent/classList/attribute setters — no HTML-string
   injection anywhere; no fetches, no external URLs (air-gap rule). */

import { el, clear } from "/js/ui.js";

/* The off-canvas drawer exists when the sidebar is NOT static chrome: a
   phone viewport in the panel shell, and (as the top-sheet morph of its own
   strip) the phone assistant route. Desktop expands the assistant rail with
   hover-intent (.rail-open, toggled here) plus CSS :focus-visible — no
   drawer state. Keep this in lockstep with the CSS breakpoint
   (@media max-width: 899px). */
const MOBILE_MQ = "(max-width: 899px)";
/* Hover-intent for the desktop assistant rail: the pointer must rest on the
   folded 56px sidebar this long before it expands, so merely traveling across
   the rail on the way somewhere else never pops it open. Leaving cancels the
   pending timer and folds immediately; keyboard focus expands via CSS with
   no delay. */
const ASSISTANT_HOVER_DELAY_MS = 300;

let drawerOpen = false;
let modeAuthed = false;
let modeAssistant = false;
let paletteHandler = null;
let shellInitialized = false;
let drawerOpener = null;
let assistantRailTimer = null;

function byId(id) {
  return document.getElementById(id);
}

/* Cancel a pending hover-intent expansion and fold the assistant rail. */
function cancelAssistantRailHover() {
  if (assistantRailTimer !== null) {
    clearTimeout(assistantRailTimer);
    assistantRailTimer = null;
  }
  const sidebar = byId("sidebar");
  if (sidebar) sidebar.classList.remove("rail-open");
}

function isMobileViewport() {
  return typeof window.matchMedia === "function" && window.matchMedia(MOBILE_MQ).matches;
}

/* True when the sidebar is real chrome the user can see and tab into:
   - GUEST: the minimal strip (brand + theme toggle) is always visible
     chrome — never inert, never aria-hidden, or the sign-in screen's only
     live controls die to taps and to assistive tech.
   - ASSISTANT: the fixed left sidebar in both states — folded it is a rail
     (home icon + active sandbox gear) that must stay live to taps and AT;
     hover/focus expands it in flow into the full homepage sidebar.
   - PANEL: the desktop's fixed sidebar; on a phone viewport only while
     the drawer is open.
   The drawer-open term is what keeps an OPEN phone drawer live: a visibly
   sliding drawer that stays inert is dead to taps and to AT end-to-end. */
function sidebarEffectivelyVisible() {
  if (!modeAuthed) return true;
  if (modeAssistant) return true;
  return drawerOpen || !isMobileViewport();
}

/* Fixed-safe visibility for focus restore (Task 3.5 review): a position:
   fixed opener reports offsetParent null per CSSOM, so gating on it would
   refuse it and strand focus on <body>. The check is: connected, focusable,
   not inside an inert subtree, computed style not hidden (display:none,
   visibility:hidden/collapse), and still owning client rects (display:none
   leaves none; visibility:hidden keeps them, so the computed-style term is
   required). getComputedStyle is guarded for environments without it. */
function isVisibleFocusTarget(node) {
  if (!node || !node.isConnected || typeof node.focus !== "function") return false;
  if (typeof node.closest === "function" && node.closest("[inert]")) return false;
  if (typeof window.getComputedStyle === "function") {
    const style = window.getComputedStyle(node);
    if (style.display === "none") return false;
    if (style.visibility === "hidden" || style.visibility === "collapse") return false;
  }
  return typeof node.getClientRects === "function" && node.getClientRects().length > 0;
}

function focusablesInSidebar() {
  const sidebar = byId("sidebar");
  if (!sidebar) return [];
  return Array.from(
    sidebar.querySelectorAll(
      'a[href], button:not([disabled]), input:not([disabled]), ' +
      'select:not([disabled]), [tabindex]:not([tabindex="-1"])'
    )
  ).filter((node) => !node.hidden && node.offsetParent !== null);
}

/* Every drawer control announces the same state: the topbar toggle carries
   aria-controls="sidebar". The desktop assistant route expands by hover/focus
   CSS (there is no toggle button); the PHONE assistant strip's opener is its
   wordmark (the topbar is hidden in that shell), so while phones+assistant
   the wordmark carries aria-controls="sidebar" and the synced aria-expanded
   like any other toggle — everywhere else it stays a plain home link with no
   toggle semantics. */
function syncToggleStates() {
  const expanded = drawerOpen && modeAuthed ? "true" : "false";
  for (const node of document.querySelectorAll('[aria-controls="sidebar"]')) {
    node.setAttribute("aria-expanded", expanded);
  }
  const wm = document.querySelector("#sidebar .wordmark");
  if (wm) {
    if (modeAssistant && isMobileViewport()) {
      wm.setAttribute("aria-controls", "sidebar");
      wm.setAttribute("aria-expanded", expanded);
    } else {
      wm.removeAttribute("aria-controls");
      wm.removeAttribute("aria-expanded");
    }
  }
}

/* Background inert (Task 3.5): while a phone overlay drawer is open for an
   authed visitor, EVERYTHING inside .app-main — the topbar (menu toggle +
   palette trigger), the view (dashboard, sandbox page, the assistant
   iframe), and the footer — is inert: keyboard focus and taps cannot leak
   behind the drawer or its backdrop. The backdrop itself sits OUTSIDE
   .app-main and stays clickable (tabindex="-1"). Guests never get the
   drawer, so they are never inert; the drawer/mode/viewport syncs all ride
   syncSidebarAccessibility(), which calls this first. */
function syncBackgroundInert() {
  const main = document.querySelector(".app-main");
  if (!main) return;
  // On desktop the assistant route's hover-expanded sidebar is fixed IN FLOW
  // (main shrinks beside it) — never an overlay, so the frame stays live and
  // never goes inert. On phones both the panel drawer and the assistant
  // sidebar drawer overlay their content and inert it behind the backdrop.
  const overlayOpen = drawerOpen && modeAuthed && (!modeAssistant || isMobileViewport());
  if (overlayOpen) main.setAttribute("inert", "");
  else main.removeAttribute("inert");
}

function syncSidebarAccessibility() {
  syncBackgroundInert();
  const sidebar = byId("sidebar");
  if (!sidebar) return;
  if (sidebarEffectivelyVisible()) {
    sidebar.removeAttribute("inert");
    sidebar.removeAttribute("aria-hidden");
  } else {
    sidebar.setAttribute("inert", "");
    sidebar.setAttribute("aria-hidden", "true");
  }
}

/* Never leave keyboard focus inside hidden or inert chrome: move it to the
   visible drawer toggle when there is one, else release it to the body. */
function evacuateFocus() {
  const sidebar = byId("sidebar");
  if (!sidebar || sidebarEffectivelyVisible()) return;
  const active = document.activeElement;
  if (!active || !sidebar.contains(active)) return;
  const toggle = byId("sidebar-toggle");
  if (toggle && toggle.offsetParent !== null) {
    toggle.focus();
    return;
  }
  if (typeof active.blur === "function") active.blur();
}

/* ------------------------------- drawer --------------------------------- */
/* setDrawerOpen is the single state transition. It refuses opening for
   guests (no fake affordances), toggles .drawer-open on BOTH #app (drives
   the backdrop and, on phones, the sidebar slide) and #sidebar (drives the
   sidebar's own overlay state), shows/hides the backdrop, syncs inert /
   aria-hidden / aria-expanded, and manages focus: into the drawer's first
   focusable control on open, back to the opener on close (the opener must
   still be connected and visible — a 401 swap may have removed it). */
export function setDrawerOpen(open) {
  const app = byId("app");
  const sidebar = byId("sidebar");
  const backdrop = byId("home-drawer-backdrop");
  if (!app || !sidebar) return;
  open = Boolean(open);
  if (open && !modeAuthed) return; // guests never get the drawer
  if (open && open !== drawerOpen) {
    // Capture the opener BEFORE any inert mutation: the sync below makes
    // .app-main inert, and a focused control inside an inert subtree is no
    // longer readable as document.activeElement — the opener close returns
    // focus to must be remembered while it can still be read. (Resyncs and
    // closes never touch drawerOpener here: on close it still holds the
    // opener captured when the drawer opened.)
    const active = document.activeElement;
    drawerOpener =
      active && active !== document.body && typeof active.focus === "function" ? active : null;
  }
  if (open === drawerOpen) {
    // Still resync: the viewport or mode may have changed underneath us.
    syncSidebarAccessibility();
    syncToggleStates();
    return;
  }
  drawerOpen = open;
  app.classList.toggle("drawer-open", open);
  sidebar.classList.toggle("drawer-open", open);
  if (backdrop) {
    // The backdrop exists where the drawer overlays content: a phone viewport
    // in the panel shell OR the assistant route's mobile sidebar drawer.
    // Desktop assistant expands in flow (never an overlay), and desktop panel
    // is static chrome, so neither dims or blocks the content behind.
    const overlayDrawer = isMobileViewport();
    if (open && overlayDrawer) backdrop.removeAttribute("hidden");
    else backdrop.setAttribute("hidden", "");
  }
  syncSidebarAccessibility();
  syncToggleStates();
  if (open) {
    const first = focusablesInSidebar()[0];
    if (first) first.focus();
    return;
  }
  evacuateFocus();
  const opener = drawerOpener;
  drawerOpener = null;
  // Fixed-safe restore: a fixed-position opener reports an offset-parent of
  // null, so gating on it would treat the opener as hidden and strand focus
  // on <body>. The .drawer-open class and any background inert are already
  // gone by this point (the sync above), so the opener is visible and
  // focusable again.
  if (isVisibleFocusTarget(opener)) {
    opener.focus();
  }
}

export function isDrawerOpen() {
  return drawerOpen;
}

export function toggleDrawer() {
  setDrawerOpen(!drawerOpen);
}

export function closeDrawer() {
  setDrawerOpen(false);
}

/* ---------------------------- shell mode -------------------------------- */
/* setShellMode is the auth/assistant switch the router calls at every chrome
   update point. data-authed="false" collapses the chrome to the guest
   minimum (CSS); a mode transition always dismisses an open drawer first —
   a 401 swap or an assistant entry must never leave drawer chrome floating
   over the new mode. */
export function setShellMode({ authed, assistant } = {}) {
  const app = byId("app");
  if (!app) return;
  const nextAuthed = Boolean(authed);
  const nextAssistant = Boolean(assistant);
  const modeChanged = nextAuthed !== modeAuthed || nextAssistant !== modeAssistant;
  modeAuthed = nextAuthed;
  modeAssistant = nextAssistant;
  app.dataset.shell = modeAssistant ? "assistant" : "panel";
  app.dataset.authed = modeAuthed ? "true" : "false";
  if (modeChanged && drawerOpen) setDrawerOpen(false);
  if (!modeAssistant || !modeAuthed) cancelAssistantRailHover();
  syncSidebarAccessibility();
  syncToggleStates();
  evacuateFocus();
}

/* ------------------------------ init ------------------------------------ */
/* initShell wires the one-time listeners. Idempotent: a second call updates
   the palette handler but never double-wires. No external fetches; DOM via
   the existing elements only. */
export function initShell({ onPalette } = {}) {
  if (typeof onPalette === "function") paletteHandler = onPalette;
  if (shellInitialized) return;

  const toggle = byId("sidebar-toggle");
  if (toggle) toggle.addEventListener("click", () => toggleDrawer());

  const backdrop = byId("home-drawer-backdrop");
  if (backdrop) backdrop.addEventListener("click", () => setDrawerOpen(false));

  // Final-review m10: the drawer's visible close button (the X in the drawer
  // head) — same transition as every other close path, so focus returns to
  // the opener. It only renders where the drawer overlays content (phones,
  // the assistant route); the wiring is harmless everywhere else.
  const closeBtn = byId("sidebar-close");
  if (closeBtn) closeBtn.addEventListener("click", () => setDrawerOpen(false));

  // Phones: the topbar joins the assistant strip's tap-anywhere language —
  // tapping the bar's title/background area opens the navigation sheet.
  // Buttons, links, inputs, and kbd chips belong to themselves (the same
  // origin-guard pattern as the strip handler): the hamburger toggles
  // itself, the palette and New sandbox keep their own doors. The topbar
  // is display:none on the assistant route and for guests, so this
  // handler is inert exactly where a drawer must never open.
  const topbar = byId("topbar");
  if (topbar) {
    topbar.addEventListener("click", (event) => {
      if (!modeAuthed || !isMobileViewport() || drawerOpen) return;
      const origin = event.target;
      if (origin && typeof origin.closest === "function" && origin.closest("button, a, input, kbd")) {
        return;
      }
      setDrawerOpen(true);
    });
  }

  const trigger = byId("command-trigger");
  if (trigger) {
    trigger.addEventListener("click", () => {
      // Guests have no palette (and no trigger visible); Task 3.4 wires the
      // real palette — until then this is the documented no-op seam.
      if (modeAuthed && typeof paletteHandler === "function") paletteHandler();
    });
    // The keyboard hint is platform truth: Macs get the command glyph,
    // everyone else gets Ctrl. The label text itself is a copy contract.
    const kbd = trigger.querySelector("kbd");
    if (kbd) {
      const nav = typeof navigator !== "undefined" ? navigator : null;
      const platform = (nav && (nav.platform || nav.userAgent)) || "";
      const isMac = /Mac|iP(hone|ad|od)/.test(platform);
      kbd.textContent = isMac ? "\u2318K" : "Ctrl K";
    }
  }

  // Escape closes an open drawer (focus returns to the opener) — unless
  // another surface already handled this Escape: the palette's capture-
  // phase handler preventDefaults the Escape it consumed (Task 3.5), so
  // one key closes exactly one overlay.
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && drawerOpen && !event.defaultPrevented) setDrawerOpen(false);
  });

  // Clicking any link inside the sidebar (nav, sandbox rows, wordmark)
  // closes the drawer so the route change restores the shell.
  const sidebar = byId("sidebar");
  if (sidebar) {
    sidebar.addEventListener("click", (event) => {
      // Phones have no hover, and in the assistant route the sidebar IS a
      // slim top strip: tapping ANYWHERE on it — the wordmark included, but
      // also its empty area — opens the navigation as a top-sheet drawer.
      // The wordmark alone was too small a door. Desktop keeps the wordmark
      // a normal home link, and an OPEN sheet's links/gear behave as usual
      // (the branch below).
      if (!drawerOpen && modeAssistant && isMobileViewport()) {
        // A click that ORIGINATED on an in-sidebar button (the settings gear,
        // which closes the sheet before opening its panel) belongs to that
        // button: re-opening here would drop the sheet over the panel the
        // same click just raised. Folded, the strip's only buttons are
        // hidden, so the wordmark and every empty pixel remain openers.
        const origin = event.target;
        if (origin && typeof origin.closest === "function" && origin.closest("button")) {
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        setDrawerOpen(true);
        return;
      }
      if (!drawerOpen) return;
      const target = event.target;
      if (target && typeof target.closest === "function" && target.closest("a[href]")) {
        setDrawerOpen(false);
      }
    });
    // Desktop assistant rail hover-intent: rest the pointer on the folded
    // rail for ASSISTANT_HOVER_DELAY_MS before .rail-open expands it (a
    // pointer merely passing over the rail leaves it folded). Keyboard focus
    // is CSS-only and stays immediate; phones never hover-expand.
    sidebar.addEventListener("mouseenter", () => {
      if (!modeAuthed || !modeAssistant || isMobileViewport()) return;
      if (assistantRailTimer !== null || sidebar.classList.contains("rail-open")) return;
      assistantRailTimer = setTimeout(() => {
        assistantRailTimer = null;
        if (!modeAuthed || !modeAssistant || isMobileViewport()) return;
        sidebar.classList.add("rail-open");
      }, ASSISTANT_HOVER_DELAY_MS);
    });
    sidebar.addEventListener("mouseleave", cancelAssistantRailHover);
  }

  // Viewport changes resync the sidebar's effective visibility: below 900px
  // it is a closed drawer (or, in the assistant route, the top strip); at or
  // above it the sidebar is static chrome. A drawer that was open on a phone
  // does not survive a resize to desktop. The resync rides BOTH the
  // matchMedia change event and window resize (idempotent either way): the
  // mq event is the contract, the resize event the belt-and-braces for
  // emulated/embedded viewports where the mq event can lag a frame behind
  // the applied metrics — the strip's aria opener must not lag the geometry.
  const onViewportChange = () => {
    if (!modeAssistant && !isMobileViewport() && drawerOpen) setDrawerOpen(false);
    if (isMobileViewport()) cancelAssistantRailHover();
    syncSidebarAccessibility();
    syncToggleStates();
    evacuateFocus();
  };
  if (typeof window.matchMedia === "function") {
    const mq = window.matchMedia(MOBILE_MQ);
    onViewportChange();
    if (typeof mq.addEventListener === "function") mq.addEventListener("change", onViewportChange);
    else if (typeof mq.addListener === "function") mq.addListener(onViewportChange);
  }
  window.addEventListener("resize", onViewportChange);

  shellInitialized = true;
}

/* ------------------------------ nav state ------------------------------- */
/* Mark the nav link for the current destination. Sandbox pages (#/s/…)
   belong to "Sandboxes"; #/server is "System Settings". (Create is not a
   route — it is the overlay over the current page — so it lights no nav
   link.) The sandbox row for #/s/<id>(/…)? lights up too (design §2.1): any
   subroute of a sandbox marks that sandbox's row. */
export function setActiveNav(hash) {
  const h = hash || (typeof location !== "undefined" && location.hash) || "#/";
  const nav = byId("sidebar-nav");
  if (nav) {
    for (const link of nav.querySelectorAll(".nav-link")) {
      const href = link.getAttribute("href");
      let active = false;
      if (href === "#/") active = h === "#/" || h.indexOf("#/s/") === 0;
      else if (href === "#/monitoring") active = h === "#/monitoring";
      else if (href === "#/server") active = h === "#/server";
      link.classList.toggle("is-active", active);
      if (active) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    }
  }
  const match = /^#\/s\/([^/]+)(?:\/.+)?$/.exec(h);
  let activeId = null;
  if (match) {
    try {
      activeId = decodeURIComponent(match[1]);
    } catch {
      // A malformed percent-escape in the id marks no row.
    }
  }
  for (const [id, row] of sidebarRows) {
    const active = id === activeId;
    row.node.classList.toggle("is-active", active);
    row.item.classList.toggle("is-active", active);
    if (active) row.node.setAttribute("aria-current", "page");
    else row.node.removeAttribute("aria-current");
    row.active = active; // keep the cache honest for the next keyed render
  }
}

/* ---------------------------- status digest ----------------------------- */
/* "● ready — N sandboxes" once the system image exists; "● setting up — N
   sandboxes" (hollow dot) until it does (final-review m3: "ready" overstated
   readiness on an unconfigured server). The dot and count only show once a
   session made GET /api/state readable; null clears. aria-live="polite"
   lives on the element itself (index.html). */
export function setStatus(state) {
  const span = byId("server-status");
  if (!span) return;
  clear(span);
  if (!state) return;
  // Final-review m3: "ready" overstated readiness on a server that cannot
  // run a sandbox yet (shot 04-c03: "ready — 0 sandboxes" beside a checklist
  // of Not built / Not set / Idle). The digest only claims "ready" once the
  // system image exists — the one setup fact GET /api/state carries — with a
  // filled dot; until then it says "setting up" with a hollow one. The count
  // stays honest either way.
  const golden = !!(state.golden && state.golden.present);
  const dot = el("span", "status-dot " + (golden ? "is-live" : "is-stopped"));
  const count = state.sandboxes ? state.sandboxes.length : 0;
  span.appendChild(dot);
  span.appendChild(document.createTextNode(
    (golden ? " ready " : " setting up ") + "\u2014 " + count + (count === 1 ? " sandbox" : " sandboxes")));
}

/* --------------------------- context title ------------------------------ */
/* The topbar's contextual heading: "Sandboxes", "System Settings", or the
   current sandbox's name. Empty input falls back to the brand. */
export function setContextTitle(title) {
  const node = byId("context-title");
  if (!node) return;
  const text = title == null ? "" : String(title).trim();
  node.textContent = text || "Homebase";
}

/* --------------------------- sidebar sandboxes -------------------------- */
/* The live row cache keyed by sandbox id: { item, node, dot, name, active }.
   Rows are updated in place so a state refresh never destroys a row that
   holds keyboard focus; only changed ids/names/dots/active states mutate. */
const sidebarRows = new Map();

/* Every sandbox under the Sandboxes destination (live GET /api/state rows):
   each row is a same-tab link to that sandbox's assistant, with a small
   running/stopped dot. The list hides when there are none. Built with
   el()/textContent only — names are server strings and never reach markup. */
export function setSidebarSandboxes(sandboxes, activeId) {
  const list = byId("sidebar-sandboxes");
  if (!list) return;
  const items = (Array.isArray(sandboxes) ? sandboxes : []).filter((sandbox) => sandbox && sandbox.id);
  const active = activeId == null ? null : String(activeId);
  const wanted = new Set(items.map((sandbox) => String(sandbox.id)));
  for (const [id, row] of sidebarRows) {
    if (!wanted.has(id)) {
      row.item.remove();
      sidebarRows.delete(id);
    }
  }
  let cursor = list.firstChild;
  for (const sandbox of items) {
    const id = String(sandbox.id);
    let row = sidebarRows.get(id);
    if (!row) {
      const item = el("li", "sidebar-sandbox-item");
      const node = el("a", "sidebar-sandbox-link");
      node.setAttribute("href", "#/s/" + encodeURIComponent(sandbox.id) + "/assistant");
      node.dataset.sandboxId = id;
      const dot = el("span", "status-dot is-stopped");
      dot.setAttribute("aria-hidden", "true");
      const name = el("span", "sidebar-sandbox-name");
      node.appendChild(dot);
      node.appendChild(name);
      item.appendChild(node);
      // The route-specific action slot (the assistant route mounts the
      // sandbox settings gear here, inside the row's box at the far right).
      const action = el("span", "sidebar-sandbox-action");
      item.appendChild(action);
      row = { item, node, dot, name, active: false };
      sidebarRows.set(id, row);
    }
    const dotClass = "status-dot " + (sandbox.status === "on" ? "is-live" : "is-stopped");
    if (row.dot.className !== dotClass) row.dot.className = dotClass;
    const nameText = sandbox.name || "Sandbox";
    if (row.name.textContent !== nameText) row.name.textContent = nameText;
    const isActive = active === id;
    if (row.active !== isActive) {
      row.active = isActive;
      row.node.classList.toggle("is-active", isActive);
      row.item.classList.toggle("is-active", isActive);
      if (isActive) row.node.setAttribute("aria-current", "page");
      else row.node.removeAttribute("aria-current");
    }
    if (cursor === row.item) {
      cursor = cursor.nextSibling;
    } else {
      list.insertBefore(row.item, cursor);
    }
  }
  list.hidden = items.length === 0;
}
