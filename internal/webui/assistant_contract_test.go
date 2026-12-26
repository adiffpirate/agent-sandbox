package webui

// Assistant route contract (Task 3.2, plan §1.8): the #/s/<id>/assistant
// sub-route, the same-tab "Open assistant" anchors, the iframe stage view
// (js/views/assistant.js), the fixed left hover-expanding assistant sidebar
// + sandbox settings panel (js/views/sandboxpanel.js), and the
// autohide-shell CSS.
// These are STATIC pins over the embedded sources — they fail at commit time
// when the route, the links, the frame's security tokens, the rail, or the
// stage z-order drift. Runtime behaviour (the fold/expand sidebar over the
// frame, the gear panel, the state cards) is pinned in tests/browser.

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestAssistantRouteWiring pins the route half of the contract: SANDBOX_HASH
// accepts the assistant sub-route, the router classifies it and flips the
// shell into assistant mode, ctx.setState rings the "asb:state" bell the
// assistant view reconciles against, and sandbox.js dispatches the sub-route
// to renderAssistant BEFORE the files/logs pair (order matters: the
// catch-all `if (params.sub)` below would swallow it otherwise).
func TestAssistantRouteWiring(t *testing.T) {
	app := readWebFile(t, "js/app.js")

	// The sandbox hash accepts the assistant sub-route.
	hashLine := ""
	for _, line := range strings.Split(app, "\n") {
		if strings.Contains(line, "SANDBOX_HASH =") {
			hashLine = line
			break
		}
	}
	if hashLine == "" {
		t.Fatalf("js/app.js has no SANDBOX_HASH declaration")
	}
	if !strings.Contains(hashLine, "(files|logs|assistant)") {
		t.Errorf("js/app.js SANDBOX_HASH line does not accept the assistant sub-route: %s",
			strings.TrimSpace(hashLine))
	}

	// The router classifies the assistant route and hands it to setShellMode.
	if !strings.Contains(app, `params.sub === "assistant"`) {
		t.Errorf(`js/app.js has no assistant classification (params.sub === "assistant")`)
	}
	if !strings.Contains(app, "assistant: isAssistant(params)") {
		t.Errorf("js/app.js does not pass the assistant classification to setShellMode (assistant: isAssistant(params)) — the autohide shell would never engage")
	}

	// Live-state refreshes ring a bell the mounted assistant view listens
	// for, so a sandbox that disappears/stops replaces the frame.
	if !strings.Contains(app, `new CustomEvent("asb:state"`) {
		t.Errorf(`js/app.js ctx.setState does not dispatch new CustomEvent("asb:state") — the assistant view cannot reconcile when its sandbox disappears or stops`)
	}

	// The router contract comment names the new route.
	if !strings.Contains(app, "#/s/<id>/assistant") {
		t.Errorf("js/app.js router contract does not mention #/s/<id>/assistant")
	}

	// sandbox.js dispatches the sub-route to the assistant view.
	sb := readWebFile(t, "js/views/sandbox.js")
	if !strings.Contains(sb, `import { renderAssistant } from "/js/views/assistant.js";`) {
		t.Errorf("js/views/sandbox.js does not import renderAssistant from /js/views/assistant.js")
	}
	dispatch := `if (params.sub === "assistant") return renderAssistant(ctx, params);`
	logs := `if (params.sub === "logs") return renderLogs(ctx, params);`
	di := strings.Index(sb, dispatch)
	li := strings.Index(sb, logs)
	if di < 0 {
		t.Errorf("js/views/sandbox.js lacks the assistant dispatch: %q", dispatch)
	}
	if li < 0 {
		t.Fatalf("js/views/sandbox.js lost the logs dispatch (ordering anchor for this test)")
	}
	if di > li {
		t.Errorf("js/views/sandbox.js: the assistant dispatch must run BEFORE the logs/files dispatch, not after")
	}

	// The delegation to the shared renderer (Task 6 pin): the FULL page
	// mounts it with embedded:false into #view — the panel
	// (js/views/sandboxpanel.js) is the ONLY other mount, with embedded:true.
	// A drifted argument set here or there desyncs the back arrow / Open
	// assistant affordances between page and panel.
	if !strings.Contains(sb, `return renderSandboxPage(ctx, params.id, view, { embedded: false });`) {
		t.Errorf("js/views/sandbox.js does not delegate to renderSandboxPage(ctx, params.id, view, { embedded: false }) — the full page must mount the shared renderer unembedded")
	}
	if n := strings.Count(sb, "renderSandboxPage("); n != 1 {
		t.Errorf("js/views/sandbox.js calls renderSandboxPage( %d times, want exactly 1 (the single full-page delegation — the panel owns the embedded mount)", n)
	}
	if !strings.Contains(sb, `import { renderSandboxPage } from "/js/views/sandboxpage.js";`) {
		t.Errorf("js/views/sandbox.js does not import renderSandboxPage from /js/views/sandboxpage.js")
	}
}

// TestSandboxPageRendererExtraction pins the shared renderer contract: the
// sandbox page renderer lives in sandboxpage.js, exports the mount-based
// signature, and omits ONLY the back arrow and the Open assistant anchor in
// embedded mode (the floating panel reuses the full page body).
func TestSandboxPageRendererExtraction(t *testing.T) {
	page := readWebFile(t, "js/views/sandboxpage.js")
	for _, want := range []string{
		"export function renderSandboxPage(ctx, id, mount, { embedded = false } = {}) {",
		`const base = "/api/sandboxes/" + encodeURIComponent(id);`,
		"if (!embedded) {",
		"if (!embedded && running && port) {",
		"clear(mount);",
		"mount.appendChild(head);",
		`el("h1", "sb-name", name)`,
		"mount.appendChild(cards);",
		"mount.appendChild(danger);",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("js/views/sandboxpage.js lost the shared renderer contract %q", want)
		}
	}
	// No dependency on the route dispatcher or assistant view (panel/page
	// import sandboxpage.js without a module cycle).
	for _, banned := range []string{
		`from "/js/views/assistant.js"`, `from "/js/views/sandbox.js"`,
	} {
		if strings.Contains(page, banned) {
			t.Errorf("js/views/sandboxpage.js must not import the route/assistant view (%q would create a cycle)", banned)
		}
	}
	// XSS house rule: no DOM-injection surfaces in the shared renderer.
	for _, banned := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML", "document.write"} {
		if strings.Contains(page, banned) {
			t.Errorf("js/views/sandboxpage.js contains banned DOM-injection pattern %q", banned)
		}
	}
	// Embedded mode keeps every card title and danger verb reachable.
	for _, want := range []string{
		`"Internet access"`, `"Assistant"`, `"Address"`, `"Port forwarding"`,
		`"Global instructions"`, `"Password"`, `"Add-ons"`,
		`"Files \u00b7 Activity & logs"`, `"Stop sandbox"`,
		`"Reset to clean state"`, `"Delete sandbox"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("js/views/sandboxpage.js lost card title %q", want)
		}
	}
	// Embedded mode omits EXACTLY the two affordances (Task 6 pin): the
	// back arrow and the Open assistant anchor — the two guards pinned
	// above. A third `if (!embedded` branch would hide yet another control
	// in the panel without a design decision; review event.
	if n := strings.Count(page, "if (!embedded"); n != 2 {
		t.Errorf("js/views/sandboxpage.js has %d `if (!embedded` guards, want exactly 2 (the back arrow + the Open assistant anchor) — embedded mode omits ONLY those two", n)
	}
}

// TestOpenAssistantLinksAreSameTab pins the navigation half: every
// "Open assistant" affordance (dashboard card + sandbox header) is a
// same-tab hash anchor into the assistant route — no target/rel machinery,
// no new tab, no reload (plan §1.8). The sandbox page's Address card keeps
// agentUrl(port) for display/copy; only the anchor changes.
func TestOpenAssistantLinksAreSameTab(t *testing.T) {
	dash := readWebFile(t, "js/views/dashboard.js")
	if !strings.Contains(dash, `open.href = "#/s/" + encodeURIComponent(sb.id) + "/assistant";`) {
		t.Errorf("js/views/dashboard.js: the Open assistant anchor is not the same-tab hash route (#/s/<id>/assistant)")
	}
	if !strings.Contains(dash, `"btn btn-primary btn-open"`) {
		t.Errorf("js/views/dashboard.js: the oversized filled Open assistant button lost its class contract")
	}

	sbjs := readWebFile(t, "js/views/sandboxpage.js")
	if !strings.Contains(sbjs, `open.href = "#/s/" + encodeURIComponent(id) + "/assistant";`) {
		t.Errorf("js/views/sandboxpage.js: the Open assistant anchor is not the same-tab hash route (#/s/<id>/assistant)")
	}
	if !strings.Contains(sbjs, `"btn btn-primary sb-open"`) {
		t.Errorf("js/views/sandboxpage.js: the Open assistant button lost its class contract")
	}

	// No new-tab machinery anywhere in the sandbox page views.
	for name, text := range map[string]string{
		"js/views/dashboard.js":   dash,
		"js/views/sandbox.js":     readWebFile(t, "js/views/sandbox.js"),
		"js/views/sandboxpage.js": sbjs,
	} {
		for _, banned := range []string{`"_blank"`, "noopener", "noreferrer", "target =", "target="} {
			if strings.Contains(text, banned) {
				t.Errorf("%s contains %q — the Open assistant link is same-tab (no target/rel machinery, plan §1.8)", name, banned)
			}
		}
	}
}

// TestAssistantViewContract pins the view module itself: its exports, the
// EXACT iframe sandbox token list (a widened list is a security review
// event), the referrer policy, the honest state copy, the pill, the frame
// ids, and the IPv6-safe origin builder. The banned-pattern list is the
// air-gap/no-cross-into-the-frame rule stated as absence.
func TestAssistantViewContract(t *testing.T) {
	js := readWebFile(t, "js/views/assistant.js")

	// Module interface (the router dispatch and this file's tests consume it).
	for _, want := range []string{
		"export function renderAssistant(ctx, params)",
		"export function assistantOrigin(port)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js does not export %q", want)
		}
	}

	// The exact sandbox token list: the agent UI runs scripts/forms in its
	// own origin and may open downloads/popups/modals — nothing more.
	if !strings.Contains(js, `const FRAME_SANDBOX = "allow-same-origin allow-scripts allow-forms allow-popups allow-downloads allow-modals";`) {
		t.Errorf("js/views/assistant.js: FRAME_SANDBOX is not the exact plan §1.8 token list")
	}
	if !strings.Contains(js, `setAttribute("sandbox", FRAME_SANDBOX)`) {
		t.Errorf("js/views/assistant.js does not apply FRAME_SANDBOX to the iframe's sandbox attribute")
	}

	// Referrer policy: same-origin only.
	if !strings.Contains(js, "referrerpolicy") || !strings.Contains(js, "same-origin") {
		t.Errorf("js/views/assistant.js does not set referrerpolicy to same-origin")
	}

	// The air-gap / no-cross-into-the-frame rule, stated as absence: no
	// top navigation, no pointer lock, no device capture, no DOM crossing,
	// no messaging bridge, no raw event streams, no fetches, no new tabs, no
	// HTML injection surfaces. Interim MIN-1 narrowed "EventSource" to the
	// RAW constructor: the stopped state card's Start door (the page
	// header's shared verb) follows the panel's own start job over
	// jobEventSource — api.js's sanctioned panel-origin client, the same one
	// every job-following view uses (dashboard, server page, sandbox page) —
	// because this route owns no poller of its own. The helper stays the ONLY
	// stream path: a view that opens its own EventSource still fails here,
	// and the browser suite's per-tab air-gap policy enforces the network
	// posture end-to-end.
	for _, banned := range []string{
		"allow-top-navigation", "allow-pointer-lock", "camera", "microphone",
		"contentWindow", "contentDocument", "postMessage", "new EventSource(",
		"fetch(", "_blank", "innerHTML", "insertAdjacentHTML", "outerHTML",
		"document.write",
	} {
		if strings.Contains(js, banned) {
			t.Errorf("js/views/assistant.js contains %q — banned by the assistant contract (plan §1.8: no top navigation, no device capture, no DOM crossing, no polling/messaging, el()/textContent only)", banned)
		}
	}

	// No feature-policy attribute on the frame (Phase 0 default: none).
	if strings.Contains(js, `setAttribute("allow"`) || strings.Contains(js, "allow=") {
		t.Errorf("js/views/assistant.js sets a feature-policy attribute — the Phase 0 default is none; the sandbox tokens above are the whole grant")
	}

	// The honest copy contract: exact sentences, exact back labels, and the
	// heading (the state cards never render a broken iframe).
	for _, want := range []string{
		"That sandbox was not found.",
		"This sandbox is not running. Start it to open the assistant.",
		"This sandbox has no assistant web address yet. Try again after restarting it.",
		"Back to sandboxes",
		"Back to sandbox",
		`el("h1", null, "Assistant")`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js lost copy %q", want)
		}
	}

	// The assistant sidebar is the shared shell sidebar (home icon in the
	// wordmark; the active sandbox row box expands on hover/focus). This view
	// owns only the conditional sandbox settings gear, mounted into the
	// ACTIVE sandbox row's far-right action slot. The old floating pill/dock
	// and the old quick-action rail are gone.
	for _, want := range []string{
		`#sidebar-sandboxes .sidebar-sandbox-item.is-active .sidebar-sandbox-action`,
		"host.appendChild(gear)",
		"closeDrawer()",
		"renderGear();",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js lost the rail/cleanup contract %q", want)
		}
	}
	for _, gone := range []string{"homebase-pill", "assistant-dock", "assistant-rail-actions", "sidebar-quick", "toggleDrawer"} {
		if strings.Contains(js, gone) {
			t.Errorf("js/views/assistant.js still carries %q — the assistant navigation is the shared left sidebar (home icon + active-row gear, hover-expanded)", gone)
		}
	}

	// The frame contract: ids, title prefix, load bookkeeping, veil, and
	// the about:blank stop on teardown.
	for _, want := range []string{
		`iframe.id = "assistant-frame"`,
		`iframe.className = "assistant-frame"`,
		`Assistant \u2014 `, // literal escape in the JS source (repo house style)
		"dataset.loaded",
		"assistant-veil",
		"about:blank",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js lost the frame contract %q", want)
		}
	}

	// assistantOrigin is IPv6-safe via URL parsing: a bare IPv6 literal in
	// location.hostname would break naive string concatenation.
	for _, want := range []string{
		"new URL(location.href)",
		"url.port = String(port)",
		`url.pathname = "/"`,
		`return url.origin + "/"`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js: assistantOrigin is not IPv6-safe via URL (%q missing)", want)
		}
	}
}

// TestSandboxSettingsPanelContract pins the floating sandbox settings panel
// (Task 5): js/views/sandboxpanel.js opens the FULL sandbox page (the shared
// renderer in embedded mode) in an openOverlay sheet over the assistant
// route. Contract points: the module-level one-panel-at-a-time guard, the
// sheet's bar/body anatomy (title + close + the page mount), #app inert
// while open (removed in onDismiss, which openOverlay runs BEFORE its focus
// restore), the gear's aria-expanded sync, the close-time gear resolution
// (the dock re-renders on live state, so the opener captured at open may be
// stale), and the handle's idempotent close/isOpen. No module cycle (the
// panel must not import the route dispatcher or the assistant view) and no
// DOM-injection or external-URL surfaces.
func TestSandboxSettingsPanelContract(t *testing.T) {
	panel := readWebFile(t, "js/views/sandboxpanel.js")

	// Module interface + the one-panel-at-a-time guard: a second open while
	// open is a no-op returning the existing handle.
	for _, want := range []string{
		"export function openSandboxSettingsPanel(ctx, id, { opener, onOpenChange } = {}) {",
		"if (active) return active;",
		"close(restoreFocus = true)",
		"isOpen()",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("js/views/sandboxpanel.js lost the panel contract %q", want)
		}
	}

	// The sheet rides openOverlay with the pinned label/class and resolves
	// the focus target at close time (the CURRENT gear, never a stale pill).
	for _, want := range []string{
		`import { el, svgIcon, openOverlay } from "/js/ui.js";`,
		`import { renderSandboxPage } from "/js/views/sandboxpage.js";`,
		`label: "Sandbox settings"`,
		`className: "sandbox-panel-sheet"`,
		"onDismiss,",
		"restoreFocusTo:",
		`sheet.id = "sandbox-settings-panel"`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("js/views/sandboxpanel.js lost the openOverlay contract %q", want)
		}
	}

	// The bar/body anatomy: title, close button (icon + aria-label), and the
	// page mount rendered in EMBEDDED mode (the panel has its own close and
	// the assistant is already the route behind it).
	for _, want := range []string{
		`el("div", "sandbox-panel-bar")`,
		`el("h2", "sandbox-panel-title", "Sandbox settings")`,
		`el("button", "icon-btn sandbox-panel-close")`,
		`setAttribute("aria-label", "Close sandbox settings")`,
		`svgIcon("x")`,
		`el("div", "sandbox-panel-body")`,
		`renderSandboxPage(ctx, id, body, { embedded: true })`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("js/views/sandboxpanel.js lost the sheet anatomy %q", want)
		}
	}

	// #app inert while open, gear aria-expanded synced, and the inert comes
	// OFF inside onDismiss (openOverlay runs it BEFORE its focus restore, so
	// focus() back on the gear is not swallowed by the inert subtree).
	for _, want := range []string{
		`document.getElementById("app")`,
		`app.setAttribute("inert", "")`,
		`app.removeAttribute("inert")`,
		`document.getElementById("sandbox-settings-button")`,
		`setAttribute("aria-expanded", "true")`,
		`setAttribute("aria-expanded", "false")`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("js/views/sandboxpanel.js lost the inert/aria contract %q", want)
		}
	}

	// The optional onOpenChange callback (Task 6 pin — strengthened beyond
	// substring presence): the TRUE edge fires only AFTER the sheet is fully
	// built, the guard is set, and focus is inside; the FALSE edge fires only
	// inside onDismiss AFTER the inert removal and the gear sync, and only
	// when the TRUE edge fired (the synchronous-throw path closes before the
	// announcement — a false-without-true would lie to the caller).
	dismiss := jsSlice(t, panel, "function onDismiss() {", "\n  }")
	iInert := strings.Index(dismiss, `app.removeAttribute("inert")`)
	iFalse := strings.Index(dismiss, "onOpenChange(false)")
	if iInert < 0 || iFalse < 0 || iInert > iFalse {
		t.Errorf("js/views/sandboxpanel.js onDismiss must fire onOpenChange(false) AFTER removing #app inert (offsets %d/%d)", iInert, iFalse)
	}
	if !strings.Contains(dismiss, `if (openAnnounced && typeof onOpenChange === "function") onOpenChange(false);`) {
		t.Errorf("js/views/sandboxpanel.js onDismiss must gate the FALSE edge on the TRUE edge having fired (openAnnounced)")
	}
	tail := jsSlice(t, panel, "active = handle;", "\n}")
	iAnnounce := strings.Index(tail, "openAnnounced = true;")
	iTrue := strings.Index(tail, "onOpenChange(true)")
	if iAnnounce < 0 || iTrue < 0 || iAnnounce > iTrue {
		t.Errorf("js/views/sandboxpanel.js must set openAnnounced BEFORE firing onOpenChange(true) (offsets %d/%d)", iAnnounce, iTrue)
	}

	// Synchronous-throw hardening (Task 5 review minor): the renderer call
	// sits INSIDE a try; the catch closes the overlay (openOverlay runs
	// onDismiss exactly once — the sheet leaves the DOM; active/inert are
	// released, both still unset on that path) and rethrows. Without this a
	// renderer that throws mid-build would leave a floating half-built
	// panel with a live keydown listener and no cleanup path.
	trySlice := jsSlice(t, panel, "try {", "} catch (err) {")
	if !strings.Contains(trySlice, "cleanupPage = renderSandboxPage(ctx, id, body, { embedded: true });") {
		t.Errorf("js/views/sandboxpanel.js: the renderSandboxPage call must sit INSIDE the try (a throw elsewhere would skip the cleanup)")
	}
	catchSlice := jsSlice(t, panel, "} catch (err) {", "\n  }")
	if !strings.Contains(catchSlice, "overlay.close(false);") || !strings.Contains(catchSlice, "throw err;") {
		t.Errorf("js/views/sandboxpanel.js catch block must close the overlay (restoreFocus=false) and rethrow — found %q", catchSlice)
	}

	// Focus lands INSIDE the sheet on open (the create wizard's pattern):
	// the first control, else the sheet itself. #app is inert by then, so
	// nothing behind the backdrop can take focus back — and the gear click's
	// own focus (blurred by the inert mutation) must not strand focus on
	// <body> for keyboard and screen-reader users.
	if !strings.Contains(panel, `sheet.querySelector("button, input, select, a[href]")`) {
		t.Errorf("js/views/sandboxpanel.js does not resolve the first control inside the sheet on open")
	}
	if !strings.Contains(panel, "first.focus();") || !strings.Contains(panel, "sheet.focus();") {
		t.Errorf("js/views/sandboxpanel.js does not move focus inside the sheet on open (first control, else the sheet)")
	}

	// No module cycle: the panel imports the shared renderer, never the route
	// dispatcher or the assistant view (both would cycle through the dock).
	for _, banned := range []string{
		`from "/js/views/sandbox.js"`, `from "/js/views/assistant.js"`,
	} {
		if strings.Contains(panel, banned) {
			t.Errorf("js/views/sandboxpanel.js must not import %q (module cycle)", banned)
		}
	}
	// XSS house rule + air-gap: no DOM-injection surfaces, no external URLs.
	for _, banned := range []string{
		"innerHTML", "insertAdjacentHTML", "outerHTML", "document.write",
		"http://", "https://",
	} {
		if strings.Contains(panel, banned) {
			t.Errorf("js/views/sandboxpanel.js contains %q — banned (el()/textContent only, zero third-party assets)", banned)
		}
	}
}

// TestAssistantRailContract pins the rail gear: renderAll mounts it in the
// active sandbox row's far-right action slot in the fixed left sidebar
// BEFORE the frame stage (a11y_polish pins the order too), the gear appears
// only when the route's sandbox resolves, its click closes any drawer and
// opens the settings panel with itself as the opener, and both reconcile
// (sandbox missing) and cleanup close the panel with restoreFocus=false
// BEFORE re-render/teardown.
func TestAssistantRailContract(t *testing.T) {
	js := readWebFile(t, "js/views/assistant.js")

	// The imports: svgIcon + toast for the state card's verbs (interim
	// MIN-1), the api client for the shared Start door's job POST + follow,
	// the panel module for the dialog. The assistant view must NOT import
	// the route dispatcher (sandbox.js) — the cycle would run through the
	// panel.
	if !strings.Contains(js, `import { el, clear, svgIcon, toast } from "/js/ui.js";`) {
		t.Errorf("js/views/assistant.js lost the svgIcon/toast import from /js/ui.js")
	}
	if !strings.Contains(js, `import { getState, startJob, jobEventSource, ApiError } from "/js/api.js";`) {
		t.Errorf("js/views/assistant.js lost the api import the stopped card's Start door rides (interim MIN-1)")
	}
	if !strings.Contains(js, `import { openSandboxSettingsPanel } from "/js/views/sandboxpanel.js";`) {
		t.Errorf("js/views/assistant.js does not import openSandboxSettingsPanel from /js/views/sandboxpanel.js")
	}
	if strings.Contains(js, `from "/js/views/sandbox.js"`) {
		t.Errorf("js/views/assistant.js must not import js/views/sandbox.js (module cycle through the panel)")
	}

	// The gear: id, class, aria contract, glyph.
	for _, want := range []string{
		`el("button", "homebase-gear")`,
		`gear.id = "sandbox-settings-button"`,
		`gear.type = "button"`,
		`gear.setAttribute("aria-label", "Open sandbox settings")`,
		`gear.setAttribute("aria-haspopup", "dialog")`,
		`gear.setAttribute("aria-controls", "sandbox-settings-panel")`,
		`gear.setAttribute("aria-expanded", "false")`,
		`gear.appendChild(svgIcon("gear"))`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js lost the gear contract %q", want)
		}
	}

	// The gear click: fold the sidebar FIRST (one overlay at a time), then
	// open the panel with the gear itself as the opener (the panel resolves
	// the CURRENT gear at close; the opener is the fallback).
	if !strings.Contains(js, "function renderGear() {") {
		t.Fatalf("js/views/assistant.js lost renderGear() (the pin anchor for the click order)")
	}
	click := jsSlice(t, js, `gear.addEventListener("click"`, "host.appendChild(gear)")
	iClose := strings.Index(click, "closeDrawer();")
	iOpen := strings.Index(click, "openSandboxSettingsPanel(ctx, params.id, { opener: gear })")
	if iClose < 0 || iOpen < 0 {
		t.Errorf("js/views/assistant.js gear click lost closeDrawer() or openSandboxSettingsPanel(ctx, params.id, { opener: gear })")
	} else if iClose > iOpen {
		t.Errorf("js/views/assistant.js gear click opens the panel BEFORE closing any drawer — one overlay at a time")
	}

	// The gear is conditional on the sandbox resolving: a missing sandbox has
	// no settings to open.
	if !strings.Contains(js, `if (!resolveSandbox()) return;`) {
		t.Errorf("js/views/assistant.js does not gate the gear on resolveSandbox() — a missing sandbox must not offer settings")
	}

	// renderAll refreshes the active-row gear before the stage (a11y_polish
	// pins the ordering against the frame append too).
	if !strings.Contains(js, "renderGear();") {
		t.Errorf("js/views/assistant.js renderAll lost the renderGear() call")
	}

	// reconcile: a sandbox that becomes MISSING closes the open panel with
	// restoreFocus=false BEFORE renderAll (the gear it would focus is about
	// to be replaced). Other classification changes re-render behind the
	// open panel untouched.
	if !strings.Contains(js, "function reconcile() {") {
		t.Fatalf("js/views/assistant.js lost reconcile() (the pin anchor for the missing-sandbox close)")
	}
	rec := jsSlice(t, js, "function reconcile() {", "\n  }")
	iMissing := strings.Index(rec, "if (!resolveSandbox()")
	iPClose := strings.Index(rec, "panel.close(false);")
	iRender := strings.Index(rec, "renderAll();")
	if iMissing < 0 || iPClose < 0 || iRender < 0 {
		t.Errorf("js/views/assistant.js reconcile lost the missing-sandbox panel close or the renderAll call")
	} else if !(iMissing < iPClose && iPClose < iRender) {
		t.Errorf("js/views/assistant.js reconcile must close the open panel (restoreFocus=false) on missing BEFORE renderAll (offsets %d/%d/%d)", iMissing, iPClose, iRender)
	}

	// cleanup: the panel closes FIRST (restoreFocus=false — the route is
	// going away), then any drawer closes, then the row gear is removed.
	if !strings.Contains(js, "function cleanup() {") {
		t.Fatalf("js/views/assistant.js lost cleanup() (the pin anchor for the teardown order)")
	}
	cu := jsSlice(t, js, "function cleanup() {", "\n  }")
	iPanel := strings.Index(cu, "panel.close(false);")
	iDrawer := strings.Index(cu, "closeDrawer();")
	iGearRemove := strings.Index(cu, "gear.remove();")
	iGearNull := strings.Index(cu, "gear = null;")
	if iPanel < 0 || iDrawer < 0 || iGearRemove < 0 || iGearNull < 0 {
		t.Errorf("js/views/assistant.js cleanup lost the panel close, the drawer close, or the gear removal")
	} else if !(iPanel < iDrawer && iDrawer < iGearRemove && iGearRemove < iGearNull) {
		t.Errorf("js/views/assistant.js cleanup must close the panel FIRST, then close any drawer, then remove the gear (offsets %d/%d/%d/%d)", iPanel, iDrawer, iGearRemove, iGearNull)
	}

	// The sprite: the gear glyph (svgIcon) plus the wordmark's home glyph;
	// the old chevron arrow is gone.
	html := readWebFile(t, "index.html")
	for _, sym := range []string{`id="icon-gear"`, `id="icon-x"`, `id="icon-home"`} {
		if n := strings.Count(html, sym); n != 1 {
			t.Errorf("index.html: sprite symbol %s occurs %d times, want exactly 1 — the home/settings glyphs render empty without it", sym, n)
		}
	}
	if strings.Contains(html, "icon-chevron-left") {
		t.Errorf("index.html still carries icon-chevron-left — the fold arrow was removed (the rail expands on hover/focus)")
	}
}

// TestAssistantRailMarkup pins the static shell half of the assistant
// sidebar: it is the SAME #sidebar the homepage uses — the wordmark's home
// icon (replacing the old diamond) is the folded rail's Home door, the
// active sandbox row carries a far-right action slot for the gear, and the
// old quick-action row / edge arrow toggle are gone (expansion is hover/
// focus CSS).
func TestAssistantRailMarkup(t *testing.T) {
	html := readWebFile(t, "index.html")
	sidebarAt := strings.Index(html, `<aside id="sidebar"`)
	asideEnd := strings.Index(html, "</aside>")
	wordmarkAt := strings.Index(html, `<a class="wordmark" href="#/" aria-label="Homebase">`)
	wordmarkIconAt := strings.Index(html, `<use href="#icon-home"></use>`)
	wordmarkTextAt := strings.Index(html, `<span class="wordmark-text">Homebase</span>`)
	navAt := strings.Index(html, `<nav id="sidebar-nav"`)
	if sidebarAt < 0 || asideEnd < 0 || wordmarkAt < 0 || wordmarkIconAt < 0 || wordmarkTextAt < 0 || navAt < 0 {
		t.Fatalf("index.html lost a piece of the shared sidebar markup")
	}
	if !(sidebarAt < wordmarkAt && wordmarkAt < wordmarkIconAt && wordmarkIconAt < wordmarkTextAt && wordmarkTextAt < navAt && navAt < asideEnd) {
		t.Errorf("index.html: the home-icon wordmark must sit inside #sidebar before #sidebar-nav (sidebar@%d wordmark@%d icon@%d text@%d nav@%d /aside@%d)", sidebarAt, wordmarkAt, wordmarkIconAt, wordmarkTextAt, navAt, asideEnd)
	}
	for _, gone := range []string{
		`id="sidebar-quick"`, `id="assistant-home"`, `id="assistant-rail-actions"`,
		`id="assistant-sidebar-toggle"`, `sidebar-edge-toggle`, `icon-chevron-left`,
		`id="homebase-pill"`, `assistant-dock`, "◆", "wordmark-mark",
	} {
		if strings.Contains(html, gone) {
			t.Errorf("index.html still carries removed assistant/sidebar markup %q", gone)
		}
	}

	shell := readWebFile(t, "js/shell.js")
	for _, want := range []string{
		`el("span", "sidebar-sandbox-action")`,
		`item.appendChild(action);`,
		`node.appendChild(dot);`,
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("js/shell.js lost the active-row action slot contract %q", want)
		}
	}
	for _, gone := range []string{"assistant-sidebar-toggle", "Collapse sidebar", "Expand sidebar"} {
		if strings.Contains(shell, gone) {
			t.Errorf("js/shell.js still carries removed sidebar toggle wiring %q — expansion is hover/focus CSS", gone)
		}
	}
	// Phones have no hover: the assistant route's sidebar is a slim TOP strip
	// and tapping ANYWHERE on it — the wordmark included, but also its empty
	// area — opens the navigation as a top-sheet drawer (overlay + backdrop).
	// Desktop keeps the wordmark as a normal home link. The opener announces
	// itself: while phones+assistant the wordmark carries aria-controls and
	// the aria-expanded value the shell syncs on every state change.
	for _, want := range []string{
		`if (!drawerOpen && modeAssistant && isMobileViewport()) {`,
		`event.preventDefault();`,
		`event.stopPropagation();`,
		`setDrawerOpen(true);`,
		`wm.setAttribute("aria-controls", "sidebar");`,
		`wm.setAttribute("aria-expanded", expanded);`,
		`wm.removeAttribute("aria-controls");`,
		// The gear's click closes the sheet BEFORE its panel opens, so the
		// bubbled click must not re-open the sheet over the panel: button-
		// originated clicks stay with their button.
		`origin.closest("button")`,
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("js/shell.js lost the phone assistant strip tap/aria contract %q", want)
		}
	}
	if strings.Contains(shell, `const assistantHome = sidebar.querySelector(".wordmark");`) {
		t.Errorf("js/shell.js still wires the wordmark-only phone tap — the WHOLE strip must open the sheet")
	}
	// Desktop hover-intent: the rail expands only after the pointer rests on
	// it for ASSISTANT_HOVER_DELAY_MS (300 ms), never on a bare :hover — a
	// pointer merely traveling across the rail leaves it folded. Leaving
	// cancels the timer and folds; keyboard focus stays immediate (CSS
	// :focus-visible, pinned below).
	for _, want := range []string{
		`const ASSISTANT_HOVER_DELAY_MS = 300;`,
		`function cancelAssistantRailHover() {`,
		`sidebar.classList.remove("rail-open");`,
		`sidebar.addEventListener("mouseenter"`,
		`sidebar.addEventListener("mouseleave", cancelAssistantRailHover);`,
		`sidebar.classList.add("rail-open");`,
		`}, ASSISTANT_HOVER_DELAY_MS);`,
		`if (!modeAssistant || !modeAuthed) cancelAssistantRailHover();`,
		`if (isMobileViewport()) cancelAssistantRailHover();`,
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("js/shell.js lost the assistant rail hover-intent contract %q", want)
		}
	}
}

// TestAssistantStageCSS pins the stage geometry and the z-order checklist:
// assistant frame (1) < loading veil (2) < drawer backdrop (45, phone panel
// drawer only) < fixed left sidebar (50) < overlay (60) < modal backdrop
// (65) < command palette (70). The backdrop MUST outrank the frame (a click
// can never reach the agent while the overlay drawer is open), the modal
// backdrop must outrank the settings panel's overlay (a modal opened from
// the panel covers it), and the assistant sidebar is the shared homepage
// sidebar fixed left: a 56px folded rail that expands on hover/focus with
// no arrow toggle and no floating dock.
func TestAssistantStageCSS(t *testing.T) {
	css := mustReadCSS(t)

	// The stage/veil/state blocks exist; the old floating dock/pill, quick
	// rail and edge-arrow CSS is gone for good.
	for _, opener := range []string{
		".assistant-stage {",
		".assistant-veil {",
		".assistant-state {",
		".homebase-gear {",
		".sidebar-sandbox-action {",
	} {
		cssBlock(t, css, opener) // t.Fatalf if the block is missing
	}
	for _, gone := range []string{".assistant-dock", ".homebase-pill", ".sidebar-edge-toggle", ".sidebar-quick", ".rail-home", ".rail-actions"} {
		if strings.Contains(css, gone) {
			t.Errorf("app.css still carries %q — the old dock/quick rail/arrow was replaced by the hover-expanding shared sidebar", gone)
		}
	}

	// The z-order checklist: frame (1) < veil (2) < drawer backdrop (45) <
	// sidebar (50) < overlay (60) < modal backdrop (65) < palette (70).
	zIndex := func(opener string) int {
		block := cssBlock(t, css, opener)
		v := cssToken(t, block, "z-index")
		n, err := strconv.Atoi(v)
		if err != nil {
			t.Fatalf("%s: z-index is not an integer: %q", opener, v)
		}
		return n
	}
	frame := zIndex(`.assistant-stage .assistant-frame {`)
	veil := zIndex(".assistant-veil {")
	backdrop := zIndex(".drawer-backdrop {")
	sidebar := zIndex(".sidebar {")
	overlay := zIndex(".overlay-backdrop {")
	modal := zIndex(".modal-backdrop {")
	palette := zIndex(".palette-backdrop {")
	if !(frame < veil && veil < backdrop && backdrop < sidebar &&
		sidebar < overlay && overlay < modal && modal < palette) {
		t.Errorf("z-order checklist broken: frame=%d veil=%d backdrop=%d sidebar=%d overlay=%d modal=%d palette=%d — want frame < veil < backdrop < sidebar < overlay < modal < palette",
			frame, veil, backdrop, sidebar, overlay, modal, palette)
	}

	// The existing autohide rules stay: topbar and footer hidden, main a
	// full-viewport stage with no scroll.
	for _, want := range []string{
		`.app-shell[data-shell="assistant"] .topbar { display: none; }`,
		`.app-shell[data-shell="assistant"] .footer-note { display: none; }`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lost the assistant autohide rule %q", want)
		}
	}
	// The assistant shell is a DEFINITE, non-scrolling box: the height stack
	// (vh -> dvh -> svh) plus overflow:hidden is what keeps the framed
	// agent's bottom above the visible browser chrome on phones (the
	// send-button-behind-the-toolbar bug class). svh is the conservative
	// unit: the assistant parent never scrolls, so browser UI is always
	// shown and svh equals the visible area on every toolbar configuration.
	shellBlock := cssBlock(t, css, `.app-shell[data-shell="assistant"] {`)
	for _, want := range []string{
		"min-height: 0",
		"height: 100vh",
		"height: 100dvh",
		"height: 100svh",
		"overflow: hidden",
	} {
		if !strings.Contains(shellBlock, want) {
			t.Errorf("the assistant shell rule lost %q — the stage must be a definite, non-scrolling viewport box", want)
		}
	}
	// main flexes into the definite shell (percentage heights cannot: it is
	// a flex item) and never scrolls; the stage's absolute inset:0 fills it.
	mainBlock := cssBlock(t, css, `.app-shell[data-shell="assistant"] main {`)
	for _, want := range []string{"padding: 0", "flex: 1 1 auto", "min-height: 0", "overflow: hidden"} {
		if !strings.Contains(mainBlock, want) {
			t.Errorf("the assistant main rule lost %q — the stage must fill the remaining stage without scroll", want)
		}
	}

	// Fixed LEFT rail, 56px folded, expanding on hover/focus to the base
	// sidebar width/padding (so the expanded view is the homepage sidebar).
	railVar := cssBlock(t, css, `.app-shell[data-shell="assistant"] {`)
	if !strings.Contains(railVar, "--assistant-rail-w: 56px") {
		t.Errorf("assistant rail width token is not 56px — the folded sidebar must be smaller")
	}
	sidebarRule := cssBlock(t, css, `.app-shell[data-shell="assistant"] .sidebar {`)
	for _, want := range []string{
		"left: 0",
		"right: auto",
		"width: var(--assistant-rail-w)",
		"border-right: 1px solid var(--sidebar-line)",
		"transform: none",
		"visibility: visible",
	} {
		if !strings.Contains(sidebarRule, want) {
			t.Errorf("assistant .sidebar is missing %q — the sidebar must be fixed on the left folded to the narrow rail", want)
		}
	}
	hoverRule := cssBlock(t, css, `.app-shell[data-shell="assistant"] .sidebar.rail-open:not(.drawer-open),
.app-shell[data-shell="assistant"] .sidebar:has(:focus-visible):not(.drawer-open) {`)
	for _, want := range []string{"width: var(--sidebar-w)", "padding: 16px 14px 14px"} {
		if !strings.Contains(hoverRule, want) {
			t.Errorf("the hover/focus-expanded assistant sidebar is missing %q — expanded must use the exact homepage sidebar geometry", want)
		}
	}
	if strings.Contains(css, `.app-shell[data-shell="assistant"] .sidebar:hover`) {
		t.Errorf("app.css still expands the assistant sidebar on bare :hover — hover expansion must wait for shell.js hover-intent (.rail-open), or a pointer just crossing the rail pops it open")
	}
	mainOffset := cssBlock(t, css, `.app-shell[data-shell="assistant"] .app-main {`)
	if !strings.Contains(mainOffset, "margin-left: var(--assistant-rail-w)") {
		t.Errorf("assistant .app-main is missing margin-left: var(--assistant-rail-w) — the stage must reserve the folded rail width")
	}
	expandedOffset := cssBlock(t, css, `.app-shell[data-shell="assistant"]:has(.sidebar.rail-open) .app-main,
.app-shell[data-shell="assistant"]:has(.sidebar :focus-visible) .app-main {`)
	if !strings.Contains(expandedOffset, "margin-left: var(--sidebar-w)") {
		t.Errorf("hover/focus-expanded assistant .app-main lost margin-left: var(--sidebar-w) — the framed agent must shrink beside the expanded sidebar")
	}

	// Folded: hide the wordmark text, the whole navigation (so the active
	// row's gear is NOT shown), and the footer — only the home icon remains.
	folded := `.app-shell[data-shell="assistant"] .sidebar:not(.drawer-open):not(.rail-open):not(:has(:focus-visible)) `
	if !strings.Contains(css, folded+`.wordmark-text {
    display: none;
  }`) {
		t.Errorf("the folded assistant rail does not hide the wordmark text — folded shows only the home icon")
	}
	if !strings.Contains(css, folded+`#sidebar-nav,
  `+folded+`.sidebar-footer {
    display: none;
  }`) {
		t.Errorf("the folded assistant rail does not hide the full navigation + footer — folded must show only the home icon (no gear icon)")
	}
	if strings.Contains(css, folded+".sidebar-sandbox-action") {
		t.Errorf("the folded assistant rail still renders a gear action rule — the gear icon must be removed from the folded sidebar")
	}
}

// TestAssistantPhoneTopBarCSS pins the phone assistant chrome: the shared
// sidebar becomes a slim TOP strip (tap anywhere opens navigation), the open
// state is ONE full-width TOP sheet shared by BOTH shells (the panel drawer
// is this sheet too — the homepage's left 320px drawer is gone), the stage
// reserves the strip with margin-top instead of the rail's margin-left, and
// the folded rail's desktop-only rules stay desktop-only.
func TestAssistantPhoneTopBarCSS(t *testing.T) {
	css := mustReadCSS(t)
	m899 := mediaBlock(t, css, "@media (max-width: 899px)")

	// The strip token: 48px — slim chrome, above the 44px touch floor.
	if !strings.Contains(css, "--assistant-top-h: 48px") {
		t.Errorf("app.css lost the --assistant-top-h: 48px token — the phone assistant strip height is a contract")
	}

	// Folded strip: full width across the TOP, horizontal row, bottom hairline.
	strip := cssBlock(t, m899, `.app-shell[data-shell="assistant"] .sidebar {`)
	for _, want := range []string{
		"top: 0",
		"left: 0",
		"right: 0",
		"bottom: auto",
		"width: auto",
		"height: var(--assistant-top-h)",
		"flex-direction: row",
		"border-bottom: 1px solid var(--sidebar-line)",
		"border-right: 0",
		"transform: none",
		"visibility: visible",
	} {
		if !strings.Contains(strip, want) {
			t.Errorf("the phone assistant strip rule lost %q — the folded sidebar must be a slim full-width TOP strip", want)
		}
	}

	// Open state: ONE full-width TOP sheet shared by BOTH shells (the panel
	// drawer and the assistant strip both open into it), capped by the
	// dynamic-viewport stack, scrolling internally when tall.
	sheet := cssBlock(t, m899, `.app-shell.drawer-open .sidebar {`)
	for _, want := range []string{
		"top: 0",
		"left: 0",
		"right: 0",
		"bottom: auto",
		"width: auto",
		"height: auto",
		"max-height: 85vh",
		"max-height: 85dvh",
		"max-height: 85svh",
		"flex-direction: column",
		"overflow-y: auto",
		"border-right: 0",
		"border-bottom: 1px solid var(--sidebar-line)",
		"box-shadow: var(--shadow-lg)",
		"transform: none",
		"visibility: visible",
		"animation: assistant-sheet-drop",
	} {
		if !strings.Contains(sheet, want) {
			t.Errorf("the shared phone top sheet rule lost %q — the open drawer is a full-width top sheet in BOTH shells, not the left 320px drawer", want)
		}
	}

	// Source order is the cascade tie-break: the shared open rule and the
	// assistant strip rule share specificity (0,3,0), so the open rule MUST
	// sit AFTER the strip rule inside the block — otherwise the strip's 48px
	// height wins and the open assistant sheet renders collapsed.
	iOpen := strings.Index(m899, ".app-shell.drawer-open .sidebar {")
	iStrip := strings.Index(m899, `.app-shell[data-shell="assistant"] .sidebar {`)
	if iOpen < 0 || iStrip < 0 || iOpen < iStrip {
		t.Errorf("the shared open rule (offset %d) does not sit after the assistant strip rule (offset %d) inside the 899px block — equal specificity means source order breaks the tie; in the wrong order the open sheet collapses to the strip's 48px height", iOpen, iStrip)
	}

	// The stage reserves the strip vertically (margin-top), never the old
	// rail width (margin-left) on phones.
	if !strings.Contains(m899, "margin-top: var(--assistant-top-h)") {
		t.Errorf("the 899px block does not reserve the assistant strip with margin-top — the stage must sit below the strip")
	}
	phoneMain := cssBlock(t, m899, `.app-shell[data-shell="assistant"] .app-main {`)
	for _, want := range []string{"margin-left: 0", "margin-top: var(--assistant-top-h)"} {
		if !strings.Contains(phoneMain, want) {
			t.Errorf("the phone assistant .app-main rule lost %q — phones reserve the strip with margin-top and no left margin", want)
		}
	}

	// The folded strip shows the wordmark WITH its text (the strip is the
	// app's header now) and the decorative menu hint; nav/footer stay hidden
	// until the sheet opens.
	if !strings.Contains(m899, `.app-shell[data-shell="assistant"] .sidebar:not(.drawer-open) .sidebar-strip-hint {`) {
		t.Errorf("the 899px block does not show the strip hint — a full-width tappable bar needs the menu-glyph affordance")
	}
	if !strings.Contains(m899, `.app-shell[data-shell="assistant"].drawer-open .sidebar .sidebar-strip-hint {`) {
		t.Errorf("the 899px block does not hide the strip hint once the sheet is open (the drawer head's X owns the right edge)")
	}

	// The folded rail's desktop rules (icon-only wordmark, hidden nav) must
	// not leak onto phones: they live behind a min-width: 900px gate.
	iGate := strings.Index(css, "@media (min-width: 900px)")
	iFolded := strings.Index(css, `.app-shell[data-shell="assistant"] .sidebar:not(.drawer-open):not(.rail-open):not(:has(:focus-visible)) .wordmark-text {`)
	if iGate < 0 || iFolded < 0 || iFolded < iGate {
		t.Errorf("the desktop folded-rail rules are not gated behind @media (min-width: 900px) (gate@%d folded@%d) — phones need their own strip geometry, not the icon-only rail", iGate, iFolded)
	}

	// The hint element itself: sprite glyph, aria-hidden, hidden by default.
	html := readWebFile(t, "index.html")
	if !strings.Contains(html, `class="sidebar-strip-hint"`) || !strings.Contains(html, `<use href="#icon-list"></use>`) {
		t.Errorf("index.html lacks the strip hint (sprite #icon-list, aria-hidden) — the tappable bar's affordance")
	}
	hint := cssBlock(t, css, ".sidebar-strip-hint {")
	if !strings.Contains(hint, "display: none") {
		t.Errorf(".sidebar-strip-hint is not hidden by default — the hint exists only on the phone assistant strip")
	}

	// One entrance animation for the sheet, collapsed by the universal
	// reduced-motion rule at the foot of the file.
	if !strings.Contains(css, "@keyframes assistant-sheet-drop") {
		t.Errorf("app.css lost the assistant sheet entrance keyframes")
	}
}

// TestAssistantModulesEndWithNewline pins the Task 5 review minor: the two
// assistant-route view modules end with a trailing newline (POSIX text-file
// hygiene — git/diff tools flag a final line without one). The fix landed
// together with this pin; a future edit that strips it fails here.
func TestAssistantModulesEndWithNewline(t *testing.T) {
	for _, name := range []string{"js/views/assistant.js", "js/views/sandboxpanel.js"} {
		data, err := os.ReadFile("web/" + name)
		if err != nil {
			t.Fatalf("read web/%s: %v", name, err)
		}
		if len(data) == 0 || data[len(data)-1] != '\n' {
			t.Errorf("web/%s does not end with a trailing newline", name)
		}
	}
}
