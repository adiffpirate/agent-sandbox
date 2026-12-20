/* sandboxpanel.js — the floating sandbox settings panel over the assistant
   route (Task 5).

   The gear on the assistant dock (js/views/assistant.js) opens the FULL
   sandbox settings page — the shared renderer from js/views/sandboxpage.js
   in embedded mode (no back arrow, no Open assistant: the panel has its own
   close control and the assistant is already the route behind it) — inside
   an openOverlay sheet (#sandbox-settings-panel, z-index 60, above the
   drawer chrome; modals opened from the page ride at 65).

   Ownership and lifecycle:
   - ONE panel at a time: a module-level guard makes a second open while one
     is open a no-op returning the existing handle.
   - While open, #app carries inert (set AFTER openOverlay captures the
     opener): the assistant frame, the dock, and the sidebar behind the
     sheet are unreachable by focus and clicks. The gear's aria-expanded is
     the panel's to sync ("true" on open, "false" on close).
   - onDismiss (which openOverlay runs BEFORE its focus restore) runs the
     page renderer's cleanup exactly once, removes #app inert, syncs the
     gear, and fires the optional onOpenChange(false) — so focus() back on
     the gear is never swallowed by the inert subtree.
   - Focus restore goes to the CURRENT gear, resolved at close time via
     restoreFocusTo (the dock re-renders on live state, so the opener
     captured at open may be stale; the opener is the fallback). Route
     teardown calls close(false) and suppresses the restore entirely.
   - The handle's close is idempotent (openOverlay owns the closed flag);
     isOpen() reports whether this handle is the open one.

   XSS house rule: every node here is built with el()/textContent/attribute
   setters; the page content (server strings) enters through the shared
   renderer, which carries its own pins. No fetches and no URLs live in
   this module — the network flow is sandboxpage.js's.
 */

import { el, svgIcon, openOverlay } from "/js/ui.js";
import { renderSandboxPage } from "/js/views/sandboxpage.js";

/* The open panel's handle (the one-panel-at-a-time guard). Null whenever
   no panel is open — set only after the sheet is fully built, cleared in
   onDismiss so every close path (close button, Escape, backdrop, route
   teardown) releases it exactly once. */
let active = null;

export function openSandboxSettingsPanel(ctx, id, { opener, onOpenChange } = {}) {
  if (active) return active; // already open: no-op, the caller gets the handle

  const app = document.getElementById("app");
  let cleanupPage = null; // the shared renderer's sync cleanup

  /* The gear focus can land on: the CURRENT #sandbox-settings-button (the
     dock re-renders on live state, so the opener node may be gone), falling
     back to the opener captured at open while it is still connected. */
  function currentGear() {
    const byId = document.getElementById("sandbox-settings-button");
    if (byId && byId.isConnected) return byId;
    if (opener && opener.isConnected) return opener;
    return null;
  }

  /* Runs inside openOverlay's close, BEFORE its focus restore: the page
     renderer dies exactly once, #app goes back to reachable, the gear says
     "false" again, and only THEN may focus() land on it. */
  function onDismiss() {
    if (cleanupPage) {
      cleanupPage();
      cleanupPage = null;
    }
    if (app) app.removeAttribute("inert");
    const gear = currentGear();
    if (gear) gear.setAttribute("aria-expanded", "false");
    active = null;
    if (typeof onOpenChange === "function") onOpenChange(false);
  }

  const overlay = openOverlay({
    label: "Sandbox settings",
    className: "sandbox-panel-sheet",
    onDismiss,
    // Resolve at close time: the built-in restore must never land on a
    // stale gear node (or the pill behind it).
    restoreFocusTo: () => currentGear(),
  });

  /* The caller's handle. close() delegates to openOverlay's idempotent
     close (Escape, backdrop, and close-button paths all funnel through
     it); restoreFocus=false suppresses the gear restore (route teardown,
     reconcile-missing). isOpen() reports whether THIS handle is the open
     one — after any close the guard is released and a fresh open makes a
     new handle. */
  const handle = {
    close(restoreFocus = true) {
      overlay.close(restoreFocus);
    },
    isOpen() {
      return active === handle;
    },
  };

  const sheet = overlay.sheet;
  sheet.id = "sandbox-settings-panel"; // the gear's aria-controls target

  /* The bar: title + close. The sheet is a flex column and only
     .sandbox-panel-body scrolls internally (flex:1 + overflow-y:auto),
     so the close control cannot scroll away from under the user. */
  const bar = el("div", "sandbox-panel-bar");
  bar.appendChild(el("h2", "sandbox-panel-title", "Sandbox settings"));
  const closeButton = el("button", "icon-btn sandbox-panel-close");
  closeButton.type = "button";
  closeButton.setAttribute("aria-label", "Close sandbox settings");
  closeButton.appendChild(svgIcon("x"));
  closeButton.addEventListener("click", () => handle.close());
  bar.appendChild(closeButton);

  const body = el("div", "sandbox-panel-body");

  sheet.appendChild(bar);
  sheet.appendChild(body);

  // The FULL page in embedded mode: identical cards, job strips, and modals
  // as #/s/<id>, minus the back arrow and the Open assistant button. The
  // renderer's first paint is synchronous; its refresh() follows.
  cleanupPage = renderSandboxPage(ctx, id, body, { embedded: true });

  /* #app inert AFTER openOverlay captured the opener: focus() into an inert
     subtree is swallowed, and a focused control inside one is no longer
     readable as document.activeElement. The gear is inside #app, so its
     aria-expanded sync still works (attribute writes are not focus). */
  if (app) app.setAttribute("inert", "");
  const gear = currentGear();
  if (gear) gear.setAttribute("aria-expanded", "true");

  /* Focus lands INSIDE the sheet (the create wizard's pattern): the first
     control — the close button — else the sheet itself. #app is inert by
     now, so nothing behind the backdrop can take focus back, and the gear
     click's own focus (blurred by the inert mutation) is replaced by a
     dialog-scoped focus. */
  const first = sheet.querySelector("button, input, select, a[href]");
  if (first) first.focus();
  else sheet.focus();

  active = handle;
  if (typeof onOpenChange === "function") onOpenChange(true);
  return handle;
}