/* command.js — the keyboard-first command palette (Task 3.4, plan §1.8).

   Opened by the topbar's #command-trigger (the shell gates it on auth and
   forwards through app.js) or by Ctrl/⌘+K anywhere on an authenticated
   Homebase page. What it is: a modal dialog with a search input and a
   grouped list of the panel's real actions — Go to Sandboxes, Go to
   System Settings, the create wizard, the theme cycle, and one entry per sandbox
   (Open <name>; plus Open assistant for <name> only while that sandbox is
   running and has an agent web port). Filtering is a case-insensitive
   substring match on the label — no fuzzy matching, no external assets.

   Contract with app.js (the only consumer):
   - initCommandPalette({ getState, navigate, openCreate, getTheme, cycleTheme })
     wires the dependencies at boot; init is idempotent.
   - openPalette(initialQuery) / closePalette() / isPaletteOpen().

   Auth gate (pinned statically here; the runtime guest Ctrl+K refusal is
   pinned in Task 4.3): the palette opens ONLY when getState() returns a
   session. The global shortcut additionally yields while the user is
   typing in a Homebase field (INPUT/TEXTAREA/SELECT/contenteditable) and
   while another modal/overlay is open — one dialog at a time. Focus
   inside the assistant iframe is a different origin and never reaches
   this document, so the shortcut cannot fire from inside the frame.

   Task 3.5 hardening (the focus/inert pass): the open palette makes #app
   inert so focus and assistive tech cannot leak behind the backdrop; a
   capture-phase document handler owns Escape and Tab wherever focus sits
   (the input, the dialog padding, or <body>); an open drawer is closed
   before opening (one overlay at a time), and the trigger path refuses to
   stack over another modal/overlay exactly like the global shortcut.

   XSS house rule: every node is built with el()/textContent/attribute
   setters; sandbox names are server strings and never reach markup; the
   hash-borne id is encodeURIComponent-bound in every navigate target.
   No fetches, no external URLs (air-gap rule). */

import { el, clear, svgIcon } from "/js/ui.js";
import { closeDrawer } from "/js/shell.js";

/* Dependencies injected at boot. The null defaults keep the module safe
   to load before wiring: canOpen() gates every open path on getState(). */
const deps = {
  getState: () => null,
  navigate: () => {},
  openCreate: () => {},
  getTheme: () => "auto",
  cycleTheme: () => {},
};

let palette = null; // { backdrop, dialog, input, list } — built once at init
let paletteOpen = false;
let activeIndex = -1;
let visibleActions = []; // the filtered actions currently rendered
let optionNodes = []; // the rendered option nodes, index-aligned with visibleActions
let previousFocus = null; // the focus target to restore on close
let wired = false; // the document listeners are added exactly once
let groupSeq = 0; // group-label ids stay unique across renders

/* The auth gate: only a live session (the GET /api/state DTO object) may
   open the palette. null (not fetched yet) and false (no session) both
   refuse — guests, the 401 swap, and the unreachable screen never get it. */
function canOpen() {
  return Boolean(deps.getState());
}

/* Ctrl/⌘+K yields while the user is typing in a Homebase field — the
   shortcut is a navigation affordance, never a hijack of the keyboard in
   the middle of a form. (The palette's own input is covered by the
   already-open branch in onGlobalKeydown, which runs before this check.) */
function isEditableTarget(target) {
  if (!target) return false;
  const tag = typeof target.tagName === "string" ? target.tagName.toUpperCase() : "";
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
  return Boolean(target.isContentEditable);
}

/* ------------------------------- the DOM ---------------------------------- */
/* Built ONCE at init and appended hidden to <body>: #command-palette
   exists from boot, so the first open is a hidden flip, not a build.
   The backdrop closes only on a click on the backdrop ITSELF — clicks
   inside the dialog (options, input) never leak into a close. */
function ensurePalette() {
  if (palette) return palette;

  const backdrop = el("div", "palette-backdrop");
  backdrop.id = "command-palette-backdrop";
  backdrop.hidden = true;
  backdrop.addEventListener("click", (event) => {
    if (event.target === backdrop) closePalette();
  });

  const dialog = el("div", "command-palette");
  dialog.id = "command-palette";
  dialog.setAttribute("role", "dialog");
  dialog.setAttribute("aria-modal", "true");
  dialog.setAttribute("aria-label", "Command palette");

  const search = el("div", "palette-search");
  const icon = svgIcon("search");
  icon.classList.add("palette-search-icon");
  search.appendChild(icon);

  const input = el("input", "palette-input");
  input.id = "command-palette-input";
  input.type = "text";
  input.setAttribute("role", "combobox");
  input.setAttribute("aria-controls", "command-palette-list");
  input.setAttribute("aria-expanded", "false");
  input.setAttribute("aria-autocomplete", "list");
  input.setAttribute("aria-label", "Search or jump to");
  input.placeholder = "Search or jump to…";
  input.autocomplete = "off";
  input.spellcheck = false;
  input.addEventListener("input", () => renderList());
  input.addEventListener("keydown", onInputKeydown);
  // Clicking anywhere in the dialog that is NOT the input (dialog padding,
  // group labels, option rows) must not blur the search: the mousedown's
  // only default here is the focus transfer, so preventing it keeps focus
  // on the input wherever the user clicks — clicks still fire (the option
  // rows' click handlers are untouched). Input clicks keep their caret
  // positioning. (Task 3.5: no stranded focus.)
  dialog.addEventListener("mousedown", (event) => {
    if (event.target === input) return;
    event.preventDefault();
  });
  search.appendChild(input);
  search.appendChild(el("kbd", "command-kbd", "Esc"));

  const list = el("div", "palette-list");
  list.id = "command-palette-list";
  list.setAttribute("role", "listbox");
  list.setAttribute("aria-label", "Actions");

  dialog.appendChild(search);
  dialog.appendChild(list);
  backdrop.appendChild(dialog);
  document.body.appendChild(backdrop);

  palette = { backdrop, dialog, input, list };
  return palette;
}

/* ------------------------------- actions ---------------------------------- */
/* Rebuilt fresh on every render from live state, in group order:
   Navigation, Actions, Sandboxes. The assistant entry is gated on truth —
   it exists only while the sandbox runs and has an agent web port (the
   same gate the dashboard CTA uses). The hash-borne id is
   encodeURIComponent-bound; the name only ever reaches textContent. */
function buildActions() {
  const state = deps.getState();
  const actions = [
    { group: "Navigation", label: "Go to Sandboxes", run: () => deps.navigate("#/") },
    { group: "Navigation", label: "Go to Monitoring", run: () => deps.navigate("#/monitoring") },
    { group: "Navigation", label: "Go to System Settings", run: () => deps.navigate("#/server") },
    { group: "Actions", label: "New sandbox", run: () => deps.openCreate() },
    { group: "Actions", label: "Theme: " + deps.getTheme(), run: () => deps.cycleTheme() },
  ];
  const sandboxes = state && Array.isArray(state.sandboxes) ? state.sandboxes : [];
  for (const sb of sandboxes) {
    if (!sb || !sb.id) continue;
    const name = sb.name || sb.id;
    actions.push({
      group: "Sandboxes",
      label: "Open " + name,
      run: () => deps.navigate("#/s/" + encodeURIComponent(sb.id)),
    });
    if (sb.status === "on" && sb.agentWebPort) {
      actions.push({
        group: "Sandboxes",
        label: "Open assistant for " + name,
        run: () => deps.navigate("#/s/" + encodeURIComponent(sb.id) + "/assistant"),
      });
    }
  }
  return actions;
}

/* ------------------------------- rendering -------------------------------- */
/* Filter (trim + lowercase substring on the label; empty query = all),
   then rebuild the grouped list. With matches, the first option is active
   and announced through aria-activedescendant; without, the honest empty
   sentence and no active descendant. */
function renderList() {
  if (!palette) return;
  const { input, list } = palette;
  const query = input.value.trim().toLowerCase();
  visibleActions = buildActions().filter((action) => !query || action.label.toLowerCase().includes(query));
  clear(list);
  optionNodes = [];
  activeIndex = -1;

  if (!visibleActions.length) {
    const empty = el("p", "palette-empty", "No matches.");
    empty.setAttribute("role", "status");
    list.appendChild(empty);
    input.removeAttribute("aria-activedescendant");
    return;
  }

  let currentGroup = null;
  let groupBox = null;
  for (const action of visibleActions) {
    if (action.group !== currentGroup) {
      currentGroup = action.group;
      groupBox = el("div", "palette-group");
      groupBox.setAttribute("role", "group");
      const labelId = "command-palette-group-" + ++groupSeq;
      const label = el("div", "palette-group-label", currentGroup);
      label.id = labelId;
      groupBox.setAttribute("aria-labelledby", labelId);
      groupBox.appendChild(label);
      list.appendChild(groupBox);
    }
    const option = el("div", "palette-option");
    option.id = "command-palette-option-" + optionNodes.length;
    option.setAttribute("role", "option");
    option.setAttribute("aria-selected", "false");
    option.textContent = action.label;
    const index = optionNodes.length;
    option.addEventListener("click", () => executeAction(index));
    option.addEventListener("mouseenter", () => setActive(index));
    // The mousedown default is prevented so the click never pulls focus
    // off the input (the combobox keeps focus on the input at all times).
    option.addEventListener("mousedown", (event) => event.preventDefault());
    groupBox.appendChild(option);
    optionNodes.push(option);
  }

  input.setAttribute("aria-expanded", "true");
  setActive(0);
}

/* Move the active option (wraps in both directions), keep aria-selected
   and the input's aria-activedescendant in step, and scroll the option
   into view when it is off-list. */
function setActive(index) {
  if (!palette || !optionNodes.length) return;
  const count = optionNodes.length;
  const next = ((index % count) + count) % count;
  const previous = optionNodes[activeIndex];
  if (previous) {
    previous.classList.remove("is-active");
    previous.setAttribute("aria-selected", "false");
  }
  activeIndex = next;
  const option = optionNodes[next];
  option.classList.add("is-active");
  option.setAttribute("aria-selected", "true");
  palette.input.setAttribute("aria-activedescendant", option.id);
  if (typeof option.scrollIntoView === "function") {
    option.scrollIntoView({ block: "nearest" });
  }
}

/* Execute AFTER closing: the palette is gone and focus is back on the
   trigger before the action runs, so the create wizard focuses its first
   field over a closed palette, and a navigation never double-renders
   through an open dialog (the hashchange → renderRoute → closePalette
   round-trip is idempotent). */
function executeAction(index) {
  const action = visibleActions[index];
  closePalette();
  if (action && typeof action.run === "function") action.run();
}

/* ------------------------------ key handling ------------------------------ */
/* The input's own keyboard handling: arrows wrap the active option, Enter
   executes it. Escape and Tab deliberately do NOT live here — they are
   owned by the capture-phase onPaletteKeydown below, so they work wherever
   focus sits (the input, the dialog padding, or <body> after a stray
   click): the Task 3.4 dead zone is gone. */
function onInputKeydown(event) {
  if (!paletteOpen) return;
  if (!optionNodes.length) return;
  if (event.key === "ArrowDown") {
    event.preventDefault();
    setActive(activeIndex < 0 ? 0 : activeIndex + 1);
    return;
  }
  if (event.key === "ArrowUp") {
    event.preventDefault();
    setActive(activeIndex < 0 ? optionNodes.length - 1 : activeIndex - 1);
    return;
  }
  if (event.key === "Enter") {
    event.preventDefault();
    if (activeIndex >= 0 && activeIndex < optionNodes.length) executeAction(activeIndex);
  }
}

/* The palette's document-level key handling, registered in the CAPTURE
   phase (initCommandPalette): capture runs before every bubble-phase
   handler on this document — including the shell's drawer Escape — so
   Escape and Tab belong to the OPEN palette wherever focus sits. Escape
   closes ONLY the palette: preventDefault marks the event handled (the
   shell's drawer handler checks defaultPrevented) and stopPropagation
   keeps it from bubbling to anything else. Tab is held on the search
   input — the background is inert, so there is nowhere else to go. */
function onPaletteKeydown(event) {
  if (!paletteOpen || !palette) return;
  if (event.key === "Escape") {
    event.preventDefault();
    event.stopPropagation();
    closePalette();
    return;
  }
  if (event.key === "Tab") {
    event.preventDefault();
    event.stopPropagation();
    palette.input.focus();
  }
}

/* The global Ctrl/⌘+K. Order matters:
   1. not a K chord → ignore;
   2. palette already open → just return focus to the search;
   3. typing in a Homebase field → the shortcut yields to the user;
   4. another modal/overlay open → one dialog at a time;
   5. no session → the palette never opens (the same gate openPalette
      checks; the shell hides the trigger for guests anyway). */
function onGlobalKeydown(event) {
  if (!event.metaKey && !event.ctrlKey) return;
  if (typeof event.key !== "string" || event.key.toLowerCase() !== "k") return;
  if (paletteOpen) {
    event.preventDefault();
    palette.input.focus();
    return;
  }
  if (isEditableTarget(event.target)) return;
  if (document.querySelector(".modal-backdrop, .overlay-backdrop")) return;
  if (!canOpen()) return;
  event.preventDefault();
  openPalette();
}

/* ------------------------- background + focus ----------------------------- */
/* The #app inert barrier (Task 3.5): while the palette is open, the whole
   app behind it — shell chrome, the sidebar, the view (with the assistant
   iframe) — is inert, so keyboard focus and assistive tech cannot leak
   behind the backdrop. The palette's own backdrop lives on <body>,
   OUTSIDE #app, and stays live. Safe when #app is missing, and removing
   an attribute that was never set is a no-op. */
function setBackgroundInert(on) {
  const app = document.getElementById("app");
  if (!app) return;
  if (on) app.setAttribute("inert", "");
  else app.removeAttribute("inert");
}

/* The focus-restore guard: the target must be connected, focusable, not
   inside an inert subtree, and FIXED-SAFE visible — offsetParent is null
   for position:fixed elements (the assistant-route pill, the usual
   previousFocus), so the guard uses computed style + client rects:
   display not none, visibility not hidden/collapse, and at least one
   client rect (display:none leaves none; visibility:hidden keeps them,
   so the style term is required). focus() into inert/hidden/dead targets
   is a silent no-op that would strand the user on <body>. */
function canRestoreFocus(node) {
  if (!node || !node.isConnected || typeof node.focus !== "function") return false;
  if (typeof node.closest === "function" && node.closest("[inert]")) return false;
  if (typeof window.getComputedStyle === "function") {
    const style = window.getComputedStyle(node);
    if (style.display === "none") return false;
    if (style.visibility === "hidden" || style.visibility === "collapse") return false;
  }
  return typeof node.getClientRects === "function" && node.getClientRects().length > 0;
}

/* ------------------------------ open / close ------------------------------ */
export function openPalette(initialQuery) {
  if (!canOpen()) return;
  ensurePalette();
  if (paletteOpen) {
    palette.input.focus();
    return; // idempotent: Ctrl/⌘+K again just returns to the search
  }
  // One dialog at a time, on BOTH open paths: the global shortcut yielded
  // while a modal/overlay was open; the trigger click refuses too now, so
  // the palette can never stack over the create wizard or a modal.
  if (document.querySelector(".modal-backdrop, .overlay-backdrop")) return;
  // …and the drawer included (Task 3.5): two backdrops and two focus
  // regimes cannot share the screen. closeDrawer() returns focus to the
  // drawer opener synchronously, so the remembered previousFocus below is
  // that real opener — captured AFTER the close, BEFORE #app goes inert
  // (inert blurs a focused control inside it).
  closeDrawer();
  previousFocus = document.activeElement;
  paletteOpen = true;
  palette.backdrop.hidden = false;
  setBackgroundInert(true);
  palette.input.value = initialQuery == null ? "" : String(initialQuery);
  palette.input.setAttribute("aria-expanded", "true");
  renderList();
  palette.input.focus();
  const end = palette.input.value.length;
  if (typeof palette.input.setSelectionRange === "function") {
    palette.input.setSelectionRange(end, end);
  }
}

export function closePalette() {
  if (!paletteOpen) return; // idempotent: renderRoute and executeAction may race here
  paletteOpen = false;
  palette.backdrop.hidden = true;
  palette.input.setAttribute("aria-expanded", "false");
  palette.input.removeAttribute("aria-activedescendant");
  palette.input.value = "";
  activeIndex = -1;
  visibleActions = [];
  optionNodes = [];
  clear(palette.list);
  // The background inert comes OFF BEFORE focus is restored: focus() into
  // an inert subtree is swallowed, and the remembered opener usually lives
  // inside #app.
  setBackgroundInert(false);
  // Focus returns to the trigger when it is really there (connected,
  // visible, not inert — the assistant route hides the topbar), else to
  // whatever held focus before the open.
  const trigger = document.getElementById("command-trigger");
  if (canRestoreFocus(trigger)) {
    trigger.focus();
  } else if (canRestoreFocus(previousFocus)) {
    previousFocus.focus();
  }
  previousFocus = null;
}

export function isPaletteOpen() {
  return paletteOpen;
}

/* --------------------------------- init ----------------------------------- */
/* Wires the callbacks (repeated calls update them) and builds the palette
   DOM hidden, so #command-palette exists from boot. The document-level
   keydown listeners are added exactly once: the bubble-phase Ctrl/⌘+K
   shortcut, and the CAPTURE-phase palette handler (Escape/Tab belong to
   the open palette wherever focus sits — Task 3.5). */
export function initCommandPalette({ getState, navigate, openCreate, getTheme, cycleTheme } = {}) {
  if (typeof getState === "function") deps.getState = getState;
  if (typeof navigate === "function") deps.navigate = navigate;
  if (typeof openCreate === "function") deps.openCreate = openCreate;
  if (typeof getTheme === "function") deps.getTheme = getTheme;
  if (typeof cycleTheme === "function") deps.cycleTheme = cycleTheme;
  ensurePalette();
  if (wired) return;
  wired = true;
  document.addEventListener("keydown", onGlobalKeydown);
  document.addEventListener("keydown", onPaletteKeydown, true);
}
