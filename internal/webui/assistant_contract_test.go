package webui

// Assistant route contract (Task 3.2, plan §1.8): the #/s/<id>/assistant
// sub-route, the same-tab "Open assistant" anchors, the iframe stage view
// (js/views/assistant.js), and the autohide-shell CSS. These are STATIC pins
// over the embedded sources — they fail at commit time when the route, the
// links, the frame's security tokens, or the stage z-order drift. Runtime
// behaviour (drawer over the frame, the pill, the state cards) is pinned in
// tests/browser once Task 4.2's fake-agent scenario lands.

import (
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
	// no messaging bridge, no event streams, no fetches, no new tabs, no
	// HTML injection surfaces.
	for _, banned := range []string{
		"allow-top-navigation", "allow-pointer-lock", "camera", "microphone",
		"contentWindow", "contentDocument", "postMessage", "EventSource",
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

	// The pill: the only door to navigation while the topbar is hidden.
	for _, want := range []string{
		"homebase-pill",
		`pill.id = "homebase-pill"`,
		`pill.type = "button"`,
		`pill.setAttribute("aria-controls", "sidebar")`,
		`pill.setAttribute("aria-label", "Open Homebase menu")`,
		`createTextNode("Homebase")`,
		"toggleDrawer()",
		"closeDrawer()",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js lost the pill/cleanup contract %q", want)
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

// TestAssistantStageCSS pins the stage geometry and the z-order checklist:
// assistant frame < veil < drawer backdrop < Homebase pill < drawer sidebar.
// The backdrop MUST outrank the frame (a click can never reach the agent
// while the drawer is open) and the pill hides while the drawer covers it.
func TestAssistantStageCSS(t *testing.T) {
	css := mustReadCSS(t)

	// The stage/veil/state blocks exist.
	for _, opener := range []string{
		".assistant-stage {",
		".assistant-veil {",
		".assistant-state {",
	} {
		cssBlock(t, css, opener) // t.Fatalf if the block is missing
	}

	// While the drawer is open, the pill hides (the sidebar covers it
	// anyway; nothing may peek out or stay clickable through the backdrop).
	pillRule := cssBlock(t, css, `.app-shell[data-shell="assistant"].drawer-open .homebase-pill {`)
	for _, want := range []string{"visibility: hidden", "pointer-events: none"} {
		if !strings.Contains(pillRule, want) {
			t.Errorf("the drawer-open pill rule does not contain %q — the pill must hide while the drawer is open", want)
		}
	}

	// The z-order checklist: frame (1) < veil (2) < backdrop (45) < pill
	// (46) < sidebar (50).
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
	pill := zIndex(".homebase-pill {")
	sidebar := zIndex(".sidebar {")
	if !(frame < veil && veil < backdrop && backdrop < pill && pill < sidebar) {
		t.Errorf("z-order checklist broken: frame=%d veil=%d backdrop=%d pill=%d sidebar=%d — want frame < veil < backdrop < pill < sidebar",
			frame, veil, backdrop, pill, sidebar)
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
	mainBlock := cssBlock(t, css, `.app-shell[data-shell="assistant"] main {`)
	for _, want := range []string{"padding: 0", "height: 100vh", "height: 100dvh", "overflow: hidden"} {
		if !strings.Contains(mainBlock, want) {
			t.Errorf("the assistant main rule lost %q — the stage must fill the viewport without scroll", want)
		}
	}
}
