package webui

// Task 3.5 accessibility / motion / phone-polish pins (plan §1.8 + the
// task-3.5 brief): the keyboard + inert hardening of the drawer (shell.js),
// of the command palette (command.js: capture-phase Escape/Tab, the #app
// inert barrier, one-overlay-at-a-time, no stranded focus on dialog
// padding), of the assistant pill's tab order (views/assistant.js), and the
// CSS half — the focus-visible rings (base + graphite-scoped bright cobalt),
// reduced motion, the phone drawer width, the trigger-only kbd hide (the
// palette's Esc chip stays), the pill's safe-area max-width, and the
// text-overflow guards that keep 390px scroll-free.
//
// STATIC pins over the embedded sources, per the task brief; the runtime
// behaviour (real Tab walks, inert barriers, phone rendering) lands in
// tests/browser with Tasks 4.2/4.3. Rules honoured: no new color tokens, no
// raw hex, no external URLs; every existing contract test stays green.

import (
	"regexp"
	"strings"
	"testing"
)

// TestKeyboardInertFocusHardening pins the Task 3.5 focus/inert contract
// across the three modules that own interactive chrome:
//
//   - shell.js: the drawer makes the background column (.app-main) inert
//     while it is open for an authed visitor (guests never get the drawer,
//     so they are never inert); the opener is captured BEFORE the inert
//     mutation (a focused control inside an inert subtree stops being
//     readable as document.activeElement); the opener restore is
//     FIXED-SAFE (the assistant route's opener is the position:fixed pill,
//     which must get focus back on close, not be stranded on <body>); and
//     Escape respects defaultPrevented so a palette-handled Escape never
//     closes the drawer too (one key, one overlay).
//   - command.js: the open palette makes #app inert (removed BEFORE focus
//     is restored), traps Escape and Tab on a capture-phase document
//     handler (they work wherever focus sits — the input, the dialog
//     padding, or <body>), closes an open drawer before opening (one
//     overlay at a time), refuses to stack over another modal/overlay on
//     the trigger path too, and keeps clicks inside the dialog from
//     blurring the search.
//   - views/assistant.js: the gear is mounted into the fixed left sidebar's
//     active sandbox row (which precedes .app-main in DOM order), so Tab
//     reaches it before entering the iframe (a focused iframe traps Tab
//     inside its own document); the view itself renders no floating dock or
//     quick rail before the stage.
func TestKeyboardInertFocusHardening(t *testing.T) {
	shell := readWebFile(t, "js/shell.js")
	cmd := readWebFile(t, "js/command.js")
	asb := readWebFile(t, "js/views/assistant.js")

	/* ------------------------- shell.js: drawer -------------------------- */

	// The background-inert helper exists, looks the column up by class, and
	// carries BOTH branches gated on overlay state: the guest strip is never
	// inert; on desktop the assistant route's hover-expanded left sidebar is
	// fixed IN FLOW (never an overlay), so the framed agent stays live beside
	// it; on phones both the panel drawer and the assistant sidebar drawer
	// overlay their content and inert it behind the backdrop.
	if !strings.Contains(shell, "function syncBackgroundInert() {") {
		t.Errorf("js/shell.js has no syncBackgroundInert() helper — while the drawer is open the background must go inert, or focus leaks behind the drawer/backdrop")
	} else {
		sync := jsSlice(t, shell, "function syncBackgroundInert() {", "\n}")
		for _, want := range []string{
			`const main = document.querySelector(".app-main");`,
			`const overlayOpen = drawerOpen && modeAuthed && (!modeAssistant || isMobileViewport());`,
			`if (overlayOpen) main.setAttribute("inert", "");`,
			`else main.removeAttribute("inert");`,
		} {
			if !strings.Contains(sync, want) {
				t.Errorf("js/shell.js syncBackgroundInert is missing %q", want)
			}
		}
	}

	// The helper rides the one sync point every drawer/mode/viewport change
	// already calls, so the background can never drift out of step.
	if !strings.Contains(shell, "function syncSidebarAccessibility() {") {
		t.Errorf("js/shell.js lost syncSidebarAccessibility() (the pin anchor for the background sync)")
	} else {
		syncA11y := jsSlice(t, shell, "function syncSidebarAccessibility() {", "\n}")
		if !strings.Contains(syncA11y, "syncBackgroundInert();") {
			t.Errorf("js/shell.js syncSidebarAccessibility does not call syncBackgroundInert() — the background inert would drift out of step with the drawer state (setShellMode, the viewport resync, and every close ride this sync)")
		}
	}

	// setDrawerOpen captures the opener BEFORE any inert mutation: once
	// .app-main is inert, a focused opener is no longer readable as
	// document.activeElement, and close would have nothing to return focus
	// to.
	if !strings.Contains(shell, "export function setDrawerOpen(open) {") {
		t.Errorf("js/shell.js lost setDrawerOpen() (the pin anchor for the opener capture order)")
	} else {
		set := jsSlice(t, shell, "export function setDrawerOpen(open) {", "\n}")
		if !strings.Contains(set, "document.activeElement") || !strings.Contains(set, "drawerOpener =") {
			t.Errorf("js/shell.js setDrawerOpen does not capture document.activeElement into drawerOpener")
		}
		iCapture := strings.Index(set, "drawerOpener =")
		iSync := strings.Index(set, "syncSidebarAccessibility();")
		if iCapture < 0 || iSync < 0 {
			t.Errorf("js/shell.js setDrawerOpen lost the opener capture or the accessibility sync")
		} else if iCapture > iSync {
			t.Errorf("js/shell.js setDrawerOpen captures the opener AFTER syncSidebarAccessibility() — the capture must come first, while the opener is still focused and readable")
		}
		// The close-path restore goes through the fixed-safe helper and the
		// order stays class-toggle -> sync (inert off, opener visible again)
		// -> restore: focus() into inert or display:none chrome is
		// swallowed, and a plain offset-parent gate reports position:fixed
		// openers hidden, stranding focus on <body>.
		if !strings.Contains(set, "isVisibleFocusTarget(opener)") {
			t.Errorf("js/shell.js setDrawerOpen does not restore focus through isVisibleFocusTarget(opener) — a fixed-position opener would be refused by an offset-parent gate, stranding focus on <body> instead of Task 3.5's focus restore")
		}
		if strings.Contains(set, "offsetParent") {
			t.Errorf("js/shell.js setDrawerOpen still mentions offsetParent in the close path — offsetParent is null for position:fixed elements, so gating the opener restore on it strands focus on <body>")
		}
		iToggle := strings.Index(set, `app.classList.toggle("drawer-open", open)`)
		iSyncClose := strings.LastIndex(set, "syncSidebarAccessibility();")
		iRestore := strings.Index(set, "isVisibleFocusTarget(opener)")
		if !(iToggle >= 0 && iSyncClose > iToggle && iRestore > iSyncClose) {
			t.Errorf("js/shell.js setDrawerOpen close order must be .drawer-open toggle -> accessibility sync (inert off) -> focus restore (offsets %d/%d/%d) — restoring into still-inert or still-hidden chrome is swallowed", iToggle, iSyncClose, iRestore)
		}
	}

	// The phone topbar opener: the bar's title/background area joins the
	// assistant strip's tap-anywhere language — one click listener gated on
	// auth + phone + closed drawer, with the button/link/input/kbd
	// origin-guard so the hamburger, palette, and New sandbox keep their own
	// doors. The topbar is display:none on the assistant route and for
	// guests, so the handler is inert exactly where a drawer must not open.
	for _, want := range []string{
		`byId("topbar")`,
		`topbar.addEventListener("click"`,
		`if (!modeAuthed || !isMobileViewport() || drawerOpen) return;`,
		`origin.closest("button, a, input, kbd")`,
		`setDrawerOpen(true)`,
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("js/shell.js is missing the phone topbar opener (%q) — the bar's title area must open the nav sheet on phones, gated on auth+phone+closed with the button origin-guard", want)
		}
	}

	// The fixed-safe visibility helper itself: connected, focusable, not
	// inside an inert subtree, computed style not hidden, and still owning
	// client rects (display:none leaves none; visibility:hidden keeps them,
	// so the computed-style term is required). No offset-parent gate: it is
	// null for position:fixed elements like the pill.
	if !strings.Contains(shell, "function isVisibleFocusTarget(node) {") {
		t.Errorf("js/shell.js has no isVisibleFocusTarget() helper — the drawer opener restore needs a fixed-safe visibility check (offsetParent is null for position:fixed elements like the assistant pill)")
	} else {
		vis := jsSlice(t, shell, "function isVisibleFocusTarget(node) {", "\n}")
		for _, want := range []string{
			"isConnected",
			`closest("[inert]")`,
			"getComputedStyle",
			"display",
			"visibility",
			"getClientRects",
		} {
			if !strings.Contains(vis, want) {
				t.Errorf("js/shell.js isVisibleFocusTarget is missing %q — the helper must check connected, inert, computed style, and client rects (fixed-safe)", want)
			}
		}
		if strings.Contains(vis, "offsetParent") {
			t.Errorf("js/shell.js isVisibleFocusTarget still gates on offsetParent — it is null for position:fixed elements, which is the whole point of the helper")
		}
	}

	// Escape respects defaultPrevented: the palette's capture-phase handler
	// owns an Escape it consumed, so one key closes exactly one overlay.
	if !strings.Contains(shell, `event.key === "Escape" && drawerOpen && !event.defaultPrevented`) {
		t.Errorf("js/shell.js Escape handler does not check !event.defaultPrevented — a palette-handled Escape would close the drawer too")
	}

	// The XSS house rule, re-pinned for this file (the tree-wide hygiene
	// scan in internal/build carries the same list).
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`innerHTML\s*[+]?:?=`),
		regexp.MustCompile(`insertAdjacentHTML\s*\(`),
		regexp.MustCompile(`outerHTML\s*[+]?:?=`),
		regexp.MustCompile(`document\.write\s*\(`),
	} {
		if re.MatchString(shell) {
			t.Errorf("js/shell.js contains banned DOM-injection pattern %q — build DOM with el()/textContent only", re.String())
		}
	}

	/* ------------------------ command.js: palette ------------------------- */

	// The shell seam: the palette closes the drawer itself (one overlay at
	// a time) instead of letting two backdrops and two focus regimes fight.
	// The ui import line stays byte-identical (command_contract pins it).
	if !strings.Contains(cmd, `import { closeDrawer } from "/js/shell.js";`) {
		t.Errorf("js/command.js does not import closeDrawer from /js/shell.js — opening the palette could not dismiss an open drawer first")
	}
	if !strings.Contains(cmd, `import { el, clear, svgIcon } from "/js/ui.js";`) {
		t.Errorf("js/command.js lost the exact ui.js import line")
	}

	// The #app inert barrier helper.
	if !strings.Contains(cmd, "function setBackgroundInert(on) {") {
		t.Errorf("js/command.js has no setBackgroundInert(on) helper — the open palette must make #app inert, or focus and assistive tech can leak behind the backdrop")
	} else {
		bg := jsSlice(t, cmd, "function setBackgroundInert(on) {", "\n}")
		for _, want := range []string{
			`document.getElementById("app")`,
			`app.setAttribute("inert", "")`,
			`app.removeAttribute("inert")`,
		} {
			if !strings.Contains(bg, want) {
				t.Errorf("js/command.js setBackgroundInert is missing %q", want)
			}
		}
	}

	// The capture-phase document keydown: registered exactly once WITH the
	// capture flag (it must run before the shell's bubble-phase drawer
	// Escape), acting only while the palette is open, and stopping
	// propagation on both keys it owns.
	if !strings.Contains(cmd, `document.addEventListener("keydown", onPaletteKeydown, true)`) {
		t.Errorf(`js/command.js does not register the capture-phase palette keydown — document.addEventListener("keydown", onPaletteKeydown, true)`)
	}
	if n := strings.Count(cmd, "event.stopPropagation();"); n < 2 {
		t.Errorf("js/command.js has %d event.stopPropagation() calls, want >= 2 (the Escape + Tab branches of onPaletteKeydown)", n)
	}
	if !strings.Contains(cmd, "function onPaletteKeydown(event) {") {
		t.Errorf("js/command.js has no onPaletteKeydown(event) capture-phase handler")
	} else {
		key := jsSlice(t, cmd, "function onPaletteKeydown(event) {", "\n}")
		for _, want := range []string{
			`if (!paletteOpen || !palette) return;`,
			`if (event.key === "Escape") {`,
			`event.preventDefault();`,
			`event.stopPropagation();`,
			`closePalette();`,
			`if (event.key === "Tab") {`,
			`palette.input.focus();`,
		} {
			if !strings.Contains(key, want) {
				t.Errorf("js/command.js onPaletteKeydown is missing %q", want)
			}
		}
		// Escape branch order: mark handled, stop the shell (and anything
		// else) from seeing it, then close.
		iPD := strings.Index(key, "event.preventDefault();")
		iSP := strings.Index(key, "event.stopPropagation();")
		iCP := strings.Index(key, "closePalette();")
		if !(iPD >= 0 && iSP >= 0 && iCP >= 0 && iPD < iSP && iSP < iCP) {
			t.Errorf("js/command.js onPaletteKeydown Escape branch must run preventDefault -> stopPropagation -> closePalette (offsets %d/%d/%d)", iPD, iSP, iCP)
		}
	}

	// The input's own handler no longer owns Escape/Tab (the Task 3.4 dead
	// zone: those keys died when focus left the input); arrows/Enter stay.
	if !strings.Contains(cmd, "function onInputKeydown(event) {") {
		t.Errorf("js/command.js lost onInputKeydown() (the pin anchor for the Escape/Tab removal)")
	} else {
		inKey := jsSlice(t, cmd, "function onInputKeydown(event) {", "\n}")
		for _, gone := range []string{`"Escape"`, `"Tab"`} {
			if strings.Contains(inKey, gone) {
				t.Errorf("js/command.js onInputKeydown still handles %s — Escape/Tab belong to the capture-phase handler so they work wherever focus sits", gone)
			}
		}
		for _, want := range []string{`"ArrowDown"`, `"ArrowUp"`, `"Enter"`} {
			if !strings.Contains(inKey, want) {
				t.Errorf("js/command.js onInputKeydown lost %q", want)
			}
		}
	}

	// openPalette: the auth gate stays first; then the overlay guard (the
	// trigger click path gets the same one-dialog-at-a-time rule the global
	// shortcut already had), then closeDrawer BEFORE the previousFocus
	// capture, then the #app inert.
	if !strings.Contains(cmd, "export function openPalette(initialQuery) {") {
		t.Errorf("js/command.js lost openPalette() (the pin anchor for the overlay guard + open ordering)")
	} else {
		open := jsSlice(t, cmd, "export function openPalette(initialQuery) {", "\n}")
		for _, want := range []string{
			"if (!canOpen()) return;",
			`".modal-backdrop, .overlay-backdrop"`,
			"closeDrawer();",
			"previousFocus = document.activeElement",
			"setBackgroundInert(true)",
		} {
			if !strings.Contains(open, want) {
				t.Errorf("js/command.js openPalette is missing %q", want)
			}
		}
		iGuard := strings.Index(open, `".modal-backdrop, .overlay-backdrop"`)
		iClose := strings.Index(open, "closeDrawer();")
		iPrev := strings.Index(open, "previousFocus = document.activeElement")
		iInert := strings.Index(open, "setBackgroundInert(true)")
		if !(iGuard >= 0 && iClose > iGuard && iPrev > iClose && iInert > iPrev) {
			t.Errorf("js/command.js openPalette order must be overlay guard -> closeDrawer() -> previousFocus capture -> inert (offsets %d/%d/%d/%d) — the remembered opener is the drawer opener, captured after the close and before the blur", iGuard, iClose, iPrev, iInert)
		}
	}

	// closePalette: the #app inert comes OFF before focus is restored —
	// focus() into an inert subtree is swallowed, and the remembered opener
	// usually lives inside #app.
	if !strings.Contains(cmd, "export function closePalette() {") {
		t.Errorf("js/command.js lost closePalette() (the pin anchor for the inert-off order)")
	} else {
		close := jsSlice(t, cmd, "export function closePalette() {", "\n}")
		iUn := strings.Index(close, "setBackgroundInert(false)")
		iFocus := strings.Index(close, "trigger.focus()")
		if iUn < 0 || iFocus < 0 || iUn > iFocus {
			t.Errorf("js/command.js closePalette must remove the #app inert BEFORE restoring focus (offsets %d/%d)", iUn, iFocus)
		}
	}

	// The restore guard itself: connected, focusable, not inside an inert
	// subtree, and FIXED-SAFE visible — offsetParent is null for
	// position:fixed elements (the assistant-route pill, the usual
	// previousFocus), so the guard uses computed style + client rects
	// instead: focus() into inert/hidden/dead targets is a silent no-op
	// that would strand the user on <body>.
	if !strings.Contains(cmd, "function canRestoreFocus(node) {") {
		t.Errorf("js/command.js has no canRestoreFocus() restore guard")
	} else {
		guard := jsSlice(t, cmd, "function canRestoreFocus(node) {", "\n}")
		for _, want := range []string{
			"isConnected",
			`closest("[inert]")`,
			"getComputedStyle",
			"visibility",
			"getClientRects",
		} {
			if !strings.Contains(guard, want) {
				t.Errorf("js/command.js canRestoreFocus is missing %q — focus restore must skip dead/inert/hidden targets and stay fixed-safe (offsetParent is null for position:fixed elements like the pill)", want)
			}
		}
		if strings.Contains(guard, "offsetParent") {
			t.Errorf("js/command.js canRestoreFocus still gates on offsetParent — it is null for position:fixed elements, so closing the palette on the assistant route would strand focus on <body> instead of the pill")
		}
	}

	// ensurePalette: the dialog-level mousedown hold — clicking dialog
	// padding, group labels, or option rows must not blur the search (the
	// mousedown default is only the focus transfer; the click still fires).
	// The backdrop click stays a strict target===backdrop close.
	if !strings.Contains(cmd, "function ensurePalette() {") {
		t.Errorf("js/command.js lost ensurePalette() (the pin anchor for the dialog mousedown hold)")
	} else {
		ensure := jsSlice(t, cmd, "function ensurePalette() {", "\n}")
		for _, want := range []string{
			`dialog.addEventListener("mousedown"`,
			`if (event.target === input) return;`,
			`event.preventDefault();`,
		} {
			if !strings.Contains(ensure, want) {
				t.Errorf("js/command.js ensurePalette is missing the dialog focus-hold pin %q — clicking dialog padding would strand focus outside the input", want)
			}
		}
		if !strings.Contains(cmd, `if (event.target === backdrop) closePalette();`) {
			t.Errorf("js/command.js backdrop click no longer closes strictly on target === backdrop")
		}
	}

	/* ---------------------- assistant.js: rail gear ----------------------- */

	// The gear now lives inside the shared left sidebar's active sandbox
	// row (which precedes .app-main in index.html's DOM order), so no
	// floating dock or quick rail is rendered after/before the frame stage.
	// renderAll still refreshes the row gear BEFORE appending the stage, and
	// the source keeps the iframe Tab-trap explanation.
	if strings.Contains(asb, "renderDock") || strings.Contains(asb, "assistant-dock") || strings.Contains(asb, "homebase-pill") ||
		strings.Contains(asb, "renderRailActions") || strings.Contains(asb, "assistant-rail-actions") {
		t.Errorf("js/views/assistant.js still references the removed floating dock/quick rail — the assistant navigation is the shared left sidebar")
	}
	if !strings.Contains(asb, "traps Tab inside its own document") {
		t.Errorf("js/views/assistant.js lost the comment explaining the iframe Tab trap (why the sidebar precedes the frame stage)")
	}
	if !strings.Contains(asb, "function renderAll() {") {
		t.Errorf("js/views/assistant.js lost renderAll() (the pin anchor for the rail/frame order)")
	} else {
		all := jsSlice(t, asb, "function renderAll() {", "\n  }")
		iRail := strings.Index(all, "renderGear();")
		iFrame := strings.Index(all, "view.appendChild(frameStage(")
		if iRail < 0 || iFrame < 0 {
			t.Errorf("js/views/assistant.js renderAll lost the gear render or the frame-stage append")
		} else if iRail > iFrame {
			t.Errorf("js/views/assistant.js renderAll appends the frame stage BEFORE refreshing the gear — the sidebar row must stay live before the iframe traps Tab inside its own document")
		}
	}
}

// mediaBlock returns the @media block starting at opener, up to the next
// "@media" (the blocks in app.css do not nest).
func mediaBlock(t *testing.T, css, opener string) string {
	t.Helper()
	at := strings.Index(css, opener)
	if at < 0 {
		t.Fatalf("app.css lost the block opening %q", opener)
	}
	rest := css[at+len(opener):]
	next := strings.Index(rest, "@media")
	if next < 0 {
		t.Fatalf("app.css has no @media block after %q", opener)
	}
	return css[at : at+len(opener)+next]
}

// TestFocusVisibleReducedMotionPhoneCSS pins the Task 3.5 CSS half: the
// base focus ring stays visible and tokenized; graphite chrome (the
// sidebar in every theme and its in-row sandbox settings gear) gets the
// bright cobalt ring because the light ramp's focus-ring measures only
// 2.62:1 on graphite (under the 3:1 non-text minimum) while --accent-bright
// is tuned for those surfaces; the reduced-motion collapse stays verbatim;
// the phone drawer is min(320px, 86vw); only the trigger's kbd chip hides on
// phones (the palette's Esc chip shares the .command-kbd class and must stay
// visible); the assistant route's sidebar is the shared homepage sidebar
// fixed LEFT as a narrow hover/focus-expanding rail (shrinking app-main),
// and the settings panel goes near-fullscreen on phones; the assistant stage
// fills 100dvh; and the long-name surfaces (dashboard card, sandbox hero)
// wrap instead of forcing horizontal scroll. No new color tokens, no raw hex
// in the new rules.
func TestFocusVisibleReducedMotionPhoneCSS(t *testing.T) {
	css := mustReadCSS(t)

	// The base ring: visible, tokenized, never removed.
	base := cssBlock(t, css, ":focus-visible {")
	for _, want := range []string{
		"outline: 2px solid var(--focus-ring)",
		"outline-offset: var(--focus-offset)",
	} {
		if !strings.Contains(base, want) {
			t.Errorf("the base :focus-visible rule is missing %q — keyboard focus must stay visible everywhere", want)
		}
	}
	if strings.Contains(base, "outline: none") {
		t.Errorf("the base :focus-visible rule suppresses the outline — the focus ring is never removed")
	}

	// The graphite-scoped ring: same ring geometry, recolored on the
	// surfaces where the light ramp's ring fails contrast. The shared
	// sidebar and its in-row sandbox settings gear ride it — both are
	// graphite in every theme.
	if !strings.Contains(css, ".sidebar :focus-visible") {
		t.Errorf("app.css has no scoped .sidebar :focus-visible ring — graphite chrome needs the bright cobalt ring (the light ramp's ring is 2.62:1 on graphite, under 3:1)")
	}
	if !strings.Contains(css, ".homebase-gear:focus-visible { outline-color: var(--accent-bright); }") {
		t.Errorf("app.css lost the .homebase-gear:focus-visible bright ring rule — the gear is graphite chrome")
	}

	// Reduced motion: the universal collapse + the explicit palette disable
	// stay verbatim (the existing pins keep their meaning).
	rmAt := strings.Index(css, "@media (prefers-reduced-motion: reduce)")
	if rmAt < 0 {
		t.Fatalf("app.css has no @media (prefers-reduced-motion: reduce) block")
	}
	section := css[rmAt:]
	for _, want := range []string{
		"transition: none !important; animation: none !important; scroll-behavior: auto !important;",
		".command-palette { animation: none !important; }",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("prefers-reduced-motion block lost %q — every motion affordance must collapse for reduced-motion users", want)
		}
	}

	// The 899px phone block: the closed drawer parks ABOVE the viewport with
	// no transition (the morph-proof contract both shells share), and the
	// trigger-only kbd hide.
	m899 := mediaBlock(t, css, "@media (max-width: 899px)")
	closed := cssBlock(t, m899, ".sidebar {")
	for _, want := range []string{
		"transform: translateY(-100%)",
		"visibility: hidden",
		"transition: none",
	} {
		if !strings.Contains(closed, want) {
			t.Errorf("the 899px closed .sidebar rule lost %q — the phone drawer parks above the viewport with no transform/visibility transition: one drawer geometry must never morph into another (the strip bug class)", want)
		}
	}
	if !strings.Contains(m899, ".command-trigger-label, .command-trigger .command-kbd { display: none; }") {
		t.Errorf("the 899px block lost the trigger-scoped kbd hide — the palette's Esc chip (same .command-kbd class) must stay visible on phones")
	}
	if re := regexp.MustCompile(`(?m)^\s*\.command-kbd\s*\{[^}]*display\s*:\s*none`); re.MatchString(m899) {
		t.Errorf("the 899px block hides ALL .command-kbd chips — an unscoped rule kills the palette's visible Escape hint on phones; scope it to .command-trigger .command-kbd")
	}
	// Phone assistant sidebar: hover expansion stays disabled (a lingering
	// .rail-open through a resize must not widen the CLOSED strip), the
	// strip-geometry guards yield to an OPEN sheet (:not(.drawer-open)),
	// tapping the strip opens the full-width top sheet, and the drawer's X
	// (the touch Escape) becomes visible. The sheet geometry itself is
	// pinned in assistant_contract_test.go's TestAssistantPhoneTopBarCSS.
	if !strings.Contains(m899, `.app-shell[data-shell="assistant"] .sidebar.rail-open:not(.drawer-open),
  .app-shell[data-shell="assistant"] .sidebar:has(:focus-visible):not(.drawer-open) {
    width: auto;
    height: var(--assistant-top-h);
    padding: 0 10px;
  }`) {
		t.Errorf("the 899px block does not pin the assistant sidebar to the strip geometry against a lingering .rail-open / sheet-internal focus — the guards must carry :not(.drawer-open) so they yield to the OPEN sheet (a lingering rail-open or keyboard focus inside the sheet must not collapse it to 48px)")
	}
	if !strings.Contains(m899, `.app-shell[data-shell="assistant"] .sidebar.drawer-open .sidebar-close {
    display: inline-flex;
  }`) {
		t.Errorf("the 899px block does not show the X close button in the expanded assistant mobile drawer")
	}

	// The assistant sidebar is the shared homepage sidebar fixed LEFT: a
	// 56px folded rail whose hover/focus expansion returns to the exact base
	// sidebar geometry, with app-main reserving the matching width so the
	// framed agent shrinks beside it (never covered, no toggle arrow).
	railVar := cssBlock(t, css, `.app-shell[data-shell="assistant"] {`)
	if !strings.Contains(railVar, "--assistant-rail-w: 56px") {
		t.Errorf("assistant rail width token = missing 56px — the folded rail must be smaller")
	}
	railSidebar := cssBlock(t, css, `.app-shell[data-shell="assistant"] .sidebar {`)
	for _, want := range []string{
		"left: 0",
		"right: auto",
		"width: var(--assistant-rail-w)",
		"border-right: 1px solid var(--sidebar-line)",
		"transform: none",
		"visibility: visible",
	} {
		if !strings.Contains(railSidebar, want) {
			t.Errorf(".app-shell[data-shell='assistant'] .sidebar is missing %q — the assistant sidebar must be a fixed left rail", want)
		}
	}
	// The desktop rail-EXPANSION guard (hover/focus widening the folded
	// rail) is NOT phone-gated, so on phones it outranks the shared
	// top-sheet open rule (0,4,0 > 0,3,0): an open sheet whose focus lands
	// inside would be squeezed back to the 260px rail width (the bug the
	// phone assistant sheet-geometry pin caught). The guard describes the
	// CLOSED folded rail, so it must yield to the open sheet — the same
	// :not(.drawer-open) contract as the 899px strip guards above.
	if !strings.Contains(css, `.app-shell[data-shell="assistant"] .sidebar.rail-open:not(.drawer-open),
.app-shell[data-shell="assistant"] .sidebar:has(:focus-visible):not(.drawer-open) {
  width: var(--sidebar-w);
  padding: 16px 14px 14px;
}`) {
		t.Errorf("the desktop rail-expansion guard does not yield to an open drawer (:not(.drawer-open) on both branches) — on phones it outranks the shared top-sheet open rule and squeezes the open sheet back to the 260px rail width")
	}
	openSidebar := cssBlock(t, css, `.app-shell[data-shell="assistant"] .sidebar.rail-open:not(.drawer-open),
.app-shell[data-shell="assistant"] .sidebar:has(:focus-visible):not(.drawer-open) {`)
	for _, want := range []string{"width: var(--sidebar-w)", "padding: 16px 14px 14px"} {
		if !strings.Contains(openSidebar, want) {
			t.Errorf("hover/focus-expanded assistant sidebar is missing %q — expansion must use the exact homepage sidebar geometry", want)
		}
	}
	railMain := cssBlock(t, css, `.app-shell[data-shell="assistant"] .app-main {`)
	if !strings.Contains(railMain, "margin-left: var(--assistant-rail-w)") {
		t.Errorf(".app-shell[data-shell='assistant'] .app-main is missing margin-left: var(--assistant-rail-w) — the stage must reserve the folded rail width beside it")
	}
	openMain := cssBlock(t, css, `.app-shell[data-shell="assistant"]:has(.sidebar.rail-open) .app-main,
.app-shell[data-shell="assistant"]:has(.sidebar :focus-visible) .app-main {`)
	if !strings.Contains(openMain, "margin-left: var(--sidebar-w)") {
		t.Errorf("hover/focus-expanded assistant app-main lost margin-left: var(--sidebar-w) — the framed agent must shrink beside the expanded sidebar")
	}

	// Desktop folded rail: only the home icon remains (the full nav,
	// including the active row's gear, returns when hovered/focused). The
	// rules stay desktop-only — phones use the top strip (its own geometry
	// shows the wordmark WITH text), pinned in TestAssistantPhoneTopBarCSS.
	if !strings.Contains(css, `.app-shell[data-shell="assistant"] .sidebar:not(.drawer-open):not(.rail-open):not(:has(:focus-visible)) .wordmark-text {
    display: none;
  }`) {
		t.Errorf("the folded assistant sidebar does not hide the wordmark text — folded must show just the home icon")
	}
	if !strings.Contains(css, `.app-shell[data-shell="assistant"] .sidebar:not(.drawer-open):not(.rail-open):not(:has(:focus-visible)) #sidebar-nav,
  .app-shell[data-shell="assistant"] .sidebar:not(.drawer-open):not(.rail-open):not(:has(:focus-visible)) .sidebar-footer {
    display: none;
  }`) {
		t.Errorf("the folded assistant sidebar does not hide the navigation/footer — folded shows only the home icon (no gear icon)")
	}

	// The in-row gear: a compact graphite icon button aligned far right in
	// the active sandbox row box.
	gear := cssBlock(t, css, ".homebase-gear {")
	for _, want := range []string{"flex: none", "border-radius: 8px"} {
		if !strings.Contains(gear, want) {
			t.Errorf(".homebase-gear is missing %q", want)
		}
	}

	// The phone block carries the settings panel's near-fullscreen rule and
	// the 44px touch targets for the in-row/folded gear and home icon.
	m640 := mediaBlock(t, css, "@media (max-width: 640px)")
	if !strings.Contains(m640, ".sandbox-panel-sheet {") {
		t.Errorf("the 640px block has no .sandbox-panel-sheet rule — the settings panel must go near-fullscreen on phones like the wizard sheet")
	}
	if !strings.Contains(m640, ".homebase-gear {") {
		t.Errorf("the 640px block has no .homebase-gear rule — the gear must reach the 44px touch target on phones")
	}
	if strings.Contains(m640, `.app-shell[data-shell="assistant"] .sidebar:not(.drawer-open):not(.rail-open):not(:has(:focus-visible)) .wordmark {`) {
		t.Errorf("the 640px block still resizes a folded rail's home icon — phones use the 48px full-width strip now and the WHOLE strip is the tap target")
	}

	// The assistant stage fills a DEFINITE, non-scrolling viewport box: the
	// shell carries the vh -> dvh -> svh stack with overflow:hidden (the
	// send-button-behind-the-browser-chrome fix) and main flexes into it.
	stageMain := cssBlock(t, css, `.app-shell[data-shell="assistant"] main {`)
	if !strings.Contains(stageMain, "flex: 1 1 auto") || !strings.Contains(stageMain, "min-height: 0") {
		t.Errorf("the assistant stage main must flex into the definite shell (flex: 1 1 auto; min-height: 0) — percentage heights cannot resolve against a flex item")
	}
	stageShell := cssBlock(t, css, `.app-shell[data-shell="assistant"] {`)
	if !strings.Contains(stageShell, "height: 100svh") || !strings.Contains(stageShell, "overflow: hidden") {
		t.Errorf("the assistant shell must be a definite non-scrolling viewport box (100vh/100dvh/100svh stack + overflow:hidden)")
	}

	// Text-overflow guards: long sandbox names wrap instead of forcing
	// horizontal scroll on phones (the flex/grid min-content floors).
	for _, pin := range []struct {
		opener string
		wants  []string
	}{
		{".card-dash {", []string{"min-width: 0"}},
		{".dash-name {", []string{"min-width: 0", "overflow-wrap: anywhere"}},
		{".sb-head {", []string{"min-width: 0"}},
		{".sb-name {", []string{"min-width: 0", "overflow-wrap: anywhere"}},
	} {
		block := cssBlock(t, css, pin.opener)
		for _, want := range pin.wants {
			if !strings.Contains(block, want) {
				t.Errorf("%s is missing %q — long sandbox names must wrap instead of forcing horizontal scroll on phones", pin.opener, want)
			}
		}
	}

	// The new rules stay on the token ramp: no raw hex in any of them (the
	// scoped ring reuses the existing --accent-bright; no new tokens).
	for name, block := range map[string]string{
		".wordmark-home":                  cssBlock(t, css, ".wordmark-home {"),
		".homebase-gear":                  gear,
		".sidebar-sandbox-item":           cssBlock(t, css, ".sidebar-sandbox-item {"),
		".sidebar-sandbox-item.is-active": cssBlock(t, css, ".sidebar-sandbox-item.is-active {"),
		".sidebar-sandbox-action":         cssBlock(t, css, ".sidebar-sandbox-action {"),
		".sandbox-panel-sheet":            cssBlock(t, css, ".sandbox-panel-sheet {"),
		".sandbox-panel-bar":              cssBlock(t, css, ".sandbox-panel-bar {"),
		".sandbox-panel-body":             cssBlock(t, css, ".sandbox-panel-body {"),
		".card-dash":                      cssBlock(t, css, ".card-dash {"),
		".dash-name":                      cssBlock(t, css, ".dash-name {"),
		".sb-head":                        cssBlock(t, css, ".sb-head {"),
		".sb-name":                        cssBlock(t, css, ".sb-name {"),
		// Interim MIN-1: the stopped state card's door row (layout-only rule
		// — the sweep covers every new block, hex or not).
		".assistant-state-actions": cssBlock(t, css, ".assistant-state-actions {"),
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 3.5 polish rules stay on the token ramp (no new color tokens)", name)
		}
	}
}
