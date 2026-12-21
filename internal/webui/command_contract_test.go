package webui

// Command palette contract (Task 3.4, plan §1.8): the keyboard-first
// palette module (js/command.js), its app.js wiring (auth gate, hash
// navigation, the shared theme cycle, close on route change / 401 /
// unreachable), and its CSS (elevated dialog, tokens only, phone fit,
// reduced motion). These are STATIC pins over the embedded sources — they
// fail at commit time when the palette drifts. Runtime behaviour (open,
// filter, arrow keys, Enter, Escape, guest Ctrl+K refusal, the trigger)
// is pinned in tests/browser by Task 4.3.

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// jsSlice returns the source from the first occurrence of `from` up to
// (but not including) the first occurrence of `to` after it. It pins
// behaviour inside one named function/handler without depending on the
// whole file.
func jsSlice(t *testing.T, src, from, to string) string {
	t.Helper()
	i := strings.Index(src, from)
	if i < 0 {
		t.Fatalf("js source has no %q", from)
	}
	rest := src[i+len(from):]
	j := strings.Index(rest, to)
	if j < 0 {
		t.Fatalf("no %q after %q", to, from)
	}
	return src[i : i+len(from)+j]
}

// TestCommandPaletteModuleContract pins js/command.js: the exact module
// interface app.js consumes, the el()-only DOM rule, the air-gap rule as
// absence, the combobox/listbox ARIA contract, the copy contract, the
// Ctrl/⌘+K shortcut with its editable guard, the auth gate (canOpen on
// every open path), the theme integration, and the running+port gate on
// the assistant entry.
func TestCommandPaletteModuleContract(t *testing.T) {
	js := readWebFile(t, "js/command.js")

	// The module interface (the boot wiring and this file's tests consume
	// it; renaming or reshaping any export breaks app.js silently).
	for _, want := range []string{
		`import { el, clear, svgIcon } from "/js/ui.js";`,
		"export function initCommandPalette({ getState, navigate, openCreate, getTheme, cycleTheme } = {})",
		"export function openPalette(initialQuery)",
		"export function closePalette()",
		"export function isPaletteOpen()",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/command.js lost %q", want)
		}
	}

	// The XSS house rule: DOM only through el()/textContent/attribute
	// setters — the same regex list the shell and hygiene tests carry.
	if !strings.Contains(js, "el(") {
		t.Errorf("js/command.js does not build DOM via el() from ui.js")
	}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`innerHTML\s*[+]?:?=`),
		regexp.MustCompile(`insertAdjacentHTML\s*\(`),
		regexp.MustCompile(`outerHTML\s*[+]?:?=`),
		regexp.MustCompile(`document\.write\s*\(`),
	} {
		if re.MatchString(js) {
			t.Errorf("js/command.js contains banned DOM-injection pattern %q — build DOM with el()/textContent only", re.String())
		}
	}

	// The air-gap / no-network rule stated as absence: the palette
	// navigates only through the injected callbacks and hash routes.
	for _, banned := range []string{"http://", "https://", "fetch(", `"_blank"`, "target=", "eval("} {
		if strings.Contains(js, banned) {
			t.Errorf("js/command.js contains %q — the palette never fetches, opens tabs, or evaluates", banned)
		}
	}

	// The combobox/listbox ARIA contract: the dialog is modal and named,
	// the input is a combobox controlling the listbox, the options are
	// options with selection state, and the active option is announced
	// through aria-activedescendant. The visible Esc hint is part of the
	// affordance contract.
	for _, want := range []string{
		`"command-palette"`,
		`"command-palette-backdrop"`,
		`"command-palette-input"`,
		`"command-palette-list"`,
		`"role", "dialog"`,
		`"aria-modal", "true"`,
		`"role", "combobox"`,
		`"role", "listbox"`,
		`"role", "option"`,
		"aria-activedescendant",
		"aria-expanded",
		"aria-autocomplete",
		"aria-selected",
		"aria-controls",
		"Command palette",
		"Search or jump to",
		`el("kbd", "command-kbd", "Esc")`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/command.js lost the ARIA/affordance pin %q", want)
		}
	}

	// The copy + grouping contract: three groups in order, the exact
	// action labels, and the honest empty state.
	for _, want := range []string{
		`group: "Navigation"`,
		`group: "Actions"`,
		`group: "Sandboxes"`,
		"Go to Sandboxes",
		"Go to Monitoring",
		"Go to System Settings",
		"New sandbox",
		"Open ",
		"Open assistant for ",
		"Theme: ",
		"No matches.",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/command.js lost the copy/grouping pin %q", want)
		}
	}

	// Hash-borne sandbox ids are percent-encoded in every navigate target
	// (the id is server data; it must never reach the hash raw).
	if !strings.Contains(js, "encodeURIComponent(sb.id)") {
		t.Errorf("js/command.js does not encodeURIComponent the sandbox id in the navigate target")
	}

	// The global Ctrl/⌘+K shortcut and its editable guard: the shortcut
	// never hijacks the keyboard while the user is typing in a Homebase
	// field, and it yields while another modal/overlay is open.
	for _, want := range []string{
		"metaKey",
		"ctrlKey",
		`toLowerCase() !== "k"`,
		"event.preventDefault()",
		`document.addEventListener("keydown"`,
		`"INPUT"`,
		`"TEXTAREA"`,
		`"SELECT"`,
		"isContentEditable",
		`".modal-backdrop, .overlay-backdrop"`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/command.js lost the shortcut/guard pin %q", want)
		}
	}

	// The auth gate: the palette opens only when getState() returns a
	// session, and BOTH open paths (openPalette and the global keydown)
	// check it. Runtime guest refusal is pinned in Task 4.3.
	if !strings.Contains(js, "function canOpen()") {
		t.Errorf("js/command.js has no canOpen() auth gate")
	}
	if !strings.Contains(js, "return Boolean(deps.getState())") {
		t.Errorf("js/command.js canOpen() does not gate on deps.getState()")
	}
	if n := strings.Count(js, "if (!canOpen()) return;"); n < 2 {
		t.Errorf("js/command.js has %d `if (!canOpen()) return;` guards, want >= 2 (openPalette + the global keydown path)", n)
	}

	// Theme integration (the shared app.js cycle) and the assistant
	// entry's running+port gate (same gate the dashboard CTA uses).
	for _, want := range []string{
		"deps.getTheme()",
		"deps.cycleTheme()",
		`sb.status === "on"`,
		"sb.agentWebPort",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/command.js lost %q", want)
		}
	}
}

// TestCommandPaletteAppWiring pins app.js: the command.js import, the
// shell onPalette seam opening the real palette, the boot wiring (auth
// accessor, hash navigator, the existing wizard opener, the shared theme
// cycle), closePalette on every path that leaves an authenticated view
// (route change, 401 swap, unreachable screen), the shared theme-cycle
// refactor with the stored contract unchanged, and the untouched
// #new-sandbox wiring.
func TestCommandPaletteAppWiring(t *testing.T) {
	app := readWebFile(t, "js/app.js")

	// The import line brings in all three palette exports.
	importLine := ""
	for _, line := range strings.Split(app, "\n") {
		if strings.Contains(line, `"/js/command.js"`) {
			importLine = line
			break
		}
	}
	if importLine == "" {
		t.Fatalf("js/app.js does not import from /js/command.js")
	}
	for _, name := range []string{"initCommandPalette", "openPalette", "closePalette"} {
		if !strings.Contains(importLine, name) {
			t.Errorf("js/app.js command.js import line is missing %s: %s", name, strings.TrimSpace(importLine))
		}
	}

	// The shell's onPalette seam now opens the real palette (the trigger
	// stays gated on auth by the shell).
	if !strings.Contains(app, "initShell({ onPalette: () => openPalette() })") {
		t.Errorf("js/app.js does not wire initShell({ onPalette: () => openPalette() }) — the topbar trigger would stay a no-op")
	}

	// The boot wiring: getState is the auth gate (guest false and cold-boot
	// null both read as null), navigate rides the hash router, openCreate
	// is the existing wizard opener, and the theme actions reuse the
	// shared cycle.
	wiring := jsSlice(t, app, "initCommandPalette({", "});")
	for _, want := range []string{
		`getState: () => (session && typeof session === "object" ? session : null)`,
		"navigate:",
		"location.hash = hash;",
		"openCreate: openCreateOverlay",
		"getTheme,",
		"cycleTheme,",
	} {
		if !strings.Contains(wiring, want) {
			t.Errorf("js/app.js initCommandPalette wiring lost %q", want)
		}
	}

	// Every path that leaves an authenticated view closes the palette.
	if n := strings.Count(app, "closePalette();"); n < 3 {
		t.Errorf("js/app.js has %d closePalette() call sites, want >= 3 (renderRoute, the 401 handler, renderUnreachable)", n)
	}
	route := jsSlice(t, app, "function renderRoute() {", "\n}")
	if !strings.Contains(route, "closePalette();") {
		t.Errorf("js/app.js renderRoute does not call closePalette() — a hashchange would leave the palette floating over the new route")
	}
	// The handler closes at the column-0 "});" — internal object literals
	// (setShellMode({...});) would end a naive "});" slice early.
	unauthorized := jsSlice(t, app, `window.addEventListener("asb:unauthorized"`, "\n});")
	if !strings.Contains(unauthorized, "closePalette();") {
		t.Errorf("js/app.js 401 handler does not call closePalette() — a session expiry would leave the palette open over the sign-in screen")
	}
	unreachable := jsSlice(t, app, "function renderUnreachable(err) {", "\n}")
	if !strings.Contains(unreachable, "closePalette();") {
		t.Errorf("js/app.js renderUnreachable does not call closePalette() — the honest offline screen must never carry the palette")
	}

	// The theme cycle is shared, not duplicated: the toggle button and the
	// palette action both run cycleTheme(), and the stored contract is
	// unchanged — key "asb-theme", order auto -> light -> dark, setItem for
	// light/dark, removeItem for auto, data-theme via applyTheme.
	for _, want := range []string{
		"function getTheme()",
		"function cycleTheme()",
		`const THEME_KEY = "asb-theme";`,
		`const THEME_ORDER = ["auto", "light", "dark"];`,
		`if (mode === "auto") localStorage.removeItem(THEME_KEY);`,
		`else localStorage.setItem(THEME_KEY, mode);`,
		`button.addEventListener("click", () => cycleTheme());`,
		"THEME_ORDER[(THEME_ORDER.indexOf(themeMode) + 1) % THEME_ORDER.length]",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("js/app.js lost the shared theme-cycle pin %q", want)
		}
	}

	// The one primary action stays wired exactly as before, and this task
	// does not touch the shell markup (the id stays unique).
	for _, want := range []string{
		`getElementById("new-sandbox")`,
		`button.addEventListener("click", openCreateOverlay)`,
	} {
		if !strings.Contains(app, want) {
			t.Errorf("js/app.js lost the #new-sandbox wiring %q", want)
		}
	}
	html := readWebFile(t, "index.html")
	if n := strings.Count(html, `id="new-sandbox"`); n != 1 {
		t.Errorf("index.html: id=\"new-sandbox\" occurs %d times, want exactly 1 (this task does not change the shell markup)", n)
	}
}

// TestCommandPaletteStyles pins the palette CSS: the fixed full-viewport
// backdrop above every other layer (and truly hidden when closed), the
// elevated dialog on the token ramp, the search row with a visible
// keyboard-focus indicator, the scrolling list, the AA-paired active
// option, the muted group labels and empty state, the phone fit rules,
// and the reduced-motion collapse (universal disables intact + an
// explicit palette entrance disable).
func TestCommandPaletteStyles(t *testing.T) {
	css := mustReadCSS(t)

	// Air-gap: no external URLs anywhere in the stylesheet.
	for _, banned := range []string{"http://", "https://"} {
		if strings.Contains(css, banned) {
			t.Errorf("app.css references %q — the panel loads zero third-party assets (air-gap rule)", banned)
		}
	}

	// Backdrop: fixed, full-viewport, above the modal backdrop (65), the
	// create/settings overlay (60) and the drawer sidebar (50), and
	// display:none when hidden (the display:flex rule would otherwise beat
	// the UA [hidden] style).
	backdrop := cssBlock(t, css, ".palette-backdrop {")
	for _, want := range []string{"position: fixed", "inset: 0", "display: flex"} {
		if !strings.Contains(backdrop, want) {
			t.Errorf(".palette-backdrop lost %q", want)
		}
	}
	zInt := func(opener string) int {
		v := cssToken(t, cssBlock(t, css, opener), "z-index")
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			t.Fatalf("%s: z-index is not an integer: %q", opener, v)
		}
		return n
	}
	paletteZ := zInt(".palette-backdrop {")
	modalZ := zInt(".modal-backdrop {")
	overlayZ := zInt(".overlay-backdrop {")
	sidebarZ := zInt(".sidebar {")
	if !(paletteZ > modalZ && modalZ > overlayZ && overlayZ > sidebarZ) {
		t.Errorf("z-order: the palette backdrop (%d) must sit above the modal backdrop (%d), the overlay (%d) and the drawer sidebar (%d)", paletteZ, modalZ, overlayZ, sidebarZ)
	}
	hiddenBlock := cssBlock(t, css, ".palette-backdrop[hidden] {")
	if !strings.Contains(hiddenBlock, "display: none") {
		t.Errorf(".palette-backdrop[hidden] does not set display: none — the hidden attribute is the source of truth")
	}

	// Dialog: elevated surface, hairline border, card radius, bounded box —
	// tokens only, no raw hex.
	dialog := cssBlock(t, css, ".command-palette {")
	for _, want := range []string{
		"background: var(--surface-raised)",
		"box-shadow: var(--shadow-lg)",
		"border: 1px solid var(--line)",
		"border-radius: var(--radius-card)",
		"max-width",
		"max-height",
		"overflow: hidden",
	} {
		if !strings.Contains(dialog, want) {
			t.Errorf(".command-palette lost %q — the palette is an elevated dialog", want)
		}
	}
	if strings.Contains(dialog, "#") {
		t.Errorf(".command-palette uses a raw hex color — the palette must stay on the token ramp")
	}

	// Search row: flex, muted icon, and the accent focus line that keeps
	// keyboard focus visible (the input's own outline is suppressed).
	search := cssBlock(t, css, ".palette-search {")
	if !strings.Contains(search, "display: flex") {
		t.Errorf(".palette-search is not a flex row")
	}
	icon := cssBlock(t, css, ".palette-search-icon {")
	if !strings.Contains(icon, "var(--muted)") {
		t.Errorf(".palette-search-icon does not use the muted token")
	}
	focusLine := cssBlock(t, css, ".palette-search:focus-within {")
	if !strings.Contains(focusLine, "var(--accent)") {
		t.Errorf(".palette-search:focus-within does not paint the accent focus line — keyboard focus must stay visible")
	}

	// Input + list: ink on the transparent field, muted placeholder,
	// internally scrolling list.
	input := cssBlock(t, css, ".palette-input {")
	if !strings.Contains(input, "var(--ink)") {
		t.Errorf(".palette-input does not use var(--ink)")
	}
	placeholder := cssBlock(t, css, ".palette-input::placeholder {")
	if !strings.Contains(placeholder, "var(--muted)") {
		t.Errorf(".palette-input::placeholder does not use the muted token")
	}
	list := cssBlock(t, css, ".palette-list {")
	if !strings.Contains(list, "overflow-y: auto") {
		t.Errorf(".palette-list does not scroll internally (overflow-y: auto)")
	}

	// Groups, options, empty state: muted labels, pointer affordance, the
	// pinned AA accent pair on the active option, muted empty state.
	groupLabel := cssBlock(t, css, ".palette-group-label {")
	if !strings.Contains(groupLabel, "var(--muted)") {
		t.Errorf(".palette-group-label does not use the muted token")
	}
	option := cssBlock(t, css, ".palette-option {")
	if !strings.Contains(option, "cursor: pointer") {
		t.Errorf(".palette-option is not a pointer affordance")
	}
	active := cssBlock(t, css, ".palette-option.is-active {")
	for _, want := range []string{"background: var(--accent)", "color: var(--accent-ink)"} {
		if !strings.Contains(active, want) {
			t.Errorf(".palette-option.is-active lost %q — the active option rides the pinned accent pair", want)
		}
	}
	empty := cssBlock(t, css, ".palette-empty {")
	if !strings.Contains(empty, "var(--muted)") {
		t.Errorf(".palette-empty does not use the muted token")
	}

	// The entrance exists (fade/rise) — and collapses under reduced motion.
	kf := cssBlock(t, css, "@keyframes palette-in {")
	if !strings.Contains(kf, "opacity") || !strings.Contains(kf, "translateY") {
		t.Errorf("@keyframes palette-in is not a fade/rise entrance")
	}

	// Phone: the palette fits the viewport and the input stays at the 16px
	// no-zoom floor.
	mobileOpener := "@media (max-width: 640px)"
	mobileAt := strings.Index(css, mobileOpener)
	if mobileAt < 0 {
		t.Fatalf("app.css has no @media (max-width: 640px) block")
	}
	rest := css[mobileAt+len(mobileOpener):]
	next := strings.Index(rest, "@media")
	if next < 0 {
		t.Fatalf("app.css has no @media block after the 640px block")
	}
	mobile := css[mobileAt : mobileAt+len(mobileOpener)+next]
	for _, want := range []string{
		".palette-backdrop { padding: 12px; }",
		".command-palette",
		"max-height",
		"font-size: 16px",
	} {
		if !strings.Contains(mobile, want) {
			t.Errorf("the 640px media block lost the palette fit rule %q — the palette must fit a phone viewport", want)
		}
	}

	// Reduced motion: the universal collapse stays verbatim, and the
	// palette entrance carries an explicit disable next to the design it
	// belongs to.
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
}
