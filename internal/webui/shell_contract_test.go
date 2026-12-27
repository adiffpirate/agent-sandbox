package webui

// Shell contract (Task 3.1, plan §1.8): the Homebase shell markup and the
// shell module. These are STATIC pins over the embedded sources — they fail
// at commit time when the shell drifts (a duplicated ID, a second sidebar,
// an external asset, an injection surface, a renamed export). Runtime
// behaviour (drawer mechanics, guest chrome) is pinned in tests/browser.

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func readWebFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("web/" + name)
	if err != nil {
		t.Fatalf("read web/%s: %v", name, err)
	}
	return string(data)
}

// TestShellMarkupIDsAreUnique pins the shell's structural contract: every
// shell surface exists EXACTLY ONCE. A duplicate id (e.g. a second sidebar
// for mobile instead of one aside that becomes a drawer) breaks getElementById
// wiring in shell.js/app.js in ways screenshots hide.
func TestShellMarkupIDsAreUnique(t *testing.T) {
	html := readWebFile(t, "index.html")
	for _, id := range []string{
		"sidebar", "topbar", "view", "home-drawer-backdrop",
		"command-trigger", "sidebar-toggle", "sidebar-nav",
		"server-status", "theme-toggle", "new-sandbox",
		"context-title", "sidebar-sandboxes", "sidebar-close",
	} {
		needle := `id="` + id + `"`
		if n := strings.Count(html, needle); n != 1 {
			t.Errorf("index.html: %s occurs %d times, want exactly 1 (the shell has ONE of each surface; mobile/assistant reuse the same DOM)", needle, n)
		}
	}
}

// TestShellBrandAndNavigation pins the copy contract that survived the
// redesign: the brand is Homebase (title + wordmark with an inline mark, no
// external image), the two destinations keep the words a non-technical
// person recognises, and the one primary action keeps its label.
func TestShellBrandAndNavigation(t *testing.T) {
	html := readWebFile(t, "index.html")
	for _, want := range []string{
		"<title>Homebase</title>",
		`class="wordmark"`,
		`class="icon wordmark-home"`,                  // home icon replaces the old diamond (inline, no external asset)
		`<use href="#icon-home"></use>`,               // the home glyph symbol
		`<span class="wordmark-text">Homebase</span>`, // visible brand name
		`aria-label="Homebase"`,                       // accessible brand name stays Homebase
		`aria-label="Primary"`,                        // the sidebar nav is labelled
		`>Sandboxes</a>`,                              // nav destination 1
		`>Monitoring</a>`,                             // nav destination 2
		`>System Settings</a>`,                        // nav destination 3
		`>New sandbox</button>`,                       // the one primary action
		`aria-live="polite"`,                          // the status digest announces honestly
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lost shell copy %q", want)
		}
	}
	if strings.Contains(html, "◆") || strings.Contains(html, "wordmark-mark") {
		t.Errorf("index.html still carries the old ◆ diamond mark — the wordmark now uses the home icon")
	}
	// The wordmark must be the home link.
	if !regexp.MustCompile(`<a class="wordmark" href="#/" aria-label="Homebase">`).MatchString(html) {
		t.Errorf(`index.html: the wordmark is not <a class="wordmark" href="#/" aria-label="Homebase">`)
	}
	// Nav links keep their hash destinations.
	if !strings.Contains(html, `href="#/"`) || !strings.Contains(html, `href="#/server"`) {
		t.Errorf("index.html: sidebar nav lost the #/ or #/server destinations")
	}
	iSandboxes := strings.Index(html, `class="nav-link" href="#/"`)
	iMonitoring := strings.Index(html, `href="#/monitoring"`)
	iServer := strings.Index(html, `class="nav-link" href="#/server"`)
	if !(iSandboxes >= 0 && iSandboxes < iMonitoring && iMonitoring < iServer) {
		t.Errorf("sidebar nav order must be Sandboxes, Monitoring, System Settings")
	}
}

// TestSystemSettingsRename pins the visible copy rename end to end: every
// destination that used to read "Settings" now reads "System Settings" —
// sidebar link, topbar contextual title, page heading, command palette, and
// the image-picker hints (dashboard, wizard, Add-ons modal). Route #/server
// and the code identifiers stay unchanged.
func TestSystemSettingsRename(t *testing.T) {
	if html := readWebFile(t, "index.html"); strings.Contains(html, ">Settings</a>") {
		t.Errorf("index.html still carries the bare Settings nav label — the destination is System Settings")
	}
	cases := []struct {
		file string
		want []string
		gone []string
	}{
		{"js/app.js", []string{`return "System Settings";`}, []string{`return "Settings";`}},
		{"js/views/server.js", []string{`el("h1", "srv-title", "System Settings")`}, []string{`"Settings"`}},
		{"js/command.js", []string{"Go to System Settings"}, []string{"Go to Settings"}},
		{"js/views/dashboard.js", []string{`el("a", null, "System Settings")`, "build one in "}, []string{`el("a", null, "Settings")`}},
		{"js/views/wizard.js", []string{"under System Settings first."}, []string{"under Settings first."}},
		{"js/views/sandboxmodals.js", []string{"under System Settings first."}, []string{"under Settings first."}},
	}
	for _, c := range cases {
		text := readWebFile(t, c.file)
		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s lost %q — the visible Settings destination is System Settings", c.file, want)
			}
		}
		for _, gone := range c.gone {
			if strings.Contains(text, gone) {
				t.Errorf("%s still contains %q — the visible Settings destination is System Settings", c.file, gone)
			}
		}
	}
}

// TestShellHasNoExternalAssets pins the air-gap rule AT THE MARKUP LEVEL:
// index.html references only local /css/app.css and /js/app.js — no http(s)
// URL anywhere (asset or comment), no inline event handler (every behaviour
// is wired in JS modules), and no target="_blank" in the shell (the
// assistant stays same-tab per Task 3.2).
func TestShellHasNoExternalAssets(t *testing.T) {
	html := readWebFile(t, "index.html")
	shell := readWebFile(t, "js/shell.js")
	for name, text := range map[string]string{"index.html": html, "js/shell.js": shell} {
		if strings.Contains(text, "http://") || strings.Contains(text, "https://") {
			t.Errorf("%s references an external URL — the panel loads zero third-party assets (air-gap rule)", name)
		}
		if strings.Contains(text, `target="_blank"`) || strings.Contains(text, `"_blank"`) {
			t.Errorf("%s contains target=\"_blank\" — the shell never opens new tabs (assistant is same-tab, Task 3.2)", name)
		}
	}
	if re := regexp.MustCompile(`\son[a-z]+\s*=`); re.MatchString(html) {
		t.Errorf("index.html contains an inline event handler — behaviour belongs in the JS modules (CSP-friendly, XSS-safe)")
	}
	if !strings.Contains(html, `href="/css/app.css"`) || !strings.Contains(html, `src="/js/app.js"`) {
		t.Errorf("index.html lost the local /css/app.css or /js/app.js references")
	}
}

// TestShellAccessibilityWiring pins the drawer affordances' ARIA/type
// contract: the mobile toggle and the backdrop are real buttons with the
// right relationships, so the drawer is operable and announced.
func TestShellAccessibilityWiring(t *testing.T) {
	html := readWebFile(t, "index.html")
	for _, want := range []string{
		`id="sidebar-toggle"`,
		`type="button"`,
		`aria-controls="sidebar"`,
		`aria-expanded="false"`,
		`aria-label="Open navigation"`,
		`id="home-drawer-backdrop"`,
		`aria-label="Close navigation"`,
		`data-shell="panel"`,
		`data-authed="false"`, // guest-first: no authenticated chrome flashes before JS runs
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lost shell attribute %q", want)
		}
	}
}

// shellExports pins the module interface app.js and (Task 3.2) the assistant
// route consume. Renaming or dropping an export breaks the shell silently.
var shellExports = []string{
	"initShell", "setShellMode", "setDrawerOpen", "isDrawerOpen",
	"toggleDrawer", "closeDrawer", "setActiveNav", "setStatus",
	"setContextTitle", "setSidebarSandboxes",
}

func TestShellModuleExportsAndNoInjection(t *testing.T) {
	shell := readWebFile(t, "js/shell.js")
	for _, name := range shellExports {
		if !strings.Contains(shell, "export function "+name) {
			t.Errorf("js/shell.js does not export function %s — the shell interface changed; app.js/Task 3.2 consume it", name)
		}
	}
	// The old single-sandbox slot is gone, not merely unused: the keyed
	// sidebar list replaced it (design §2.1) and nothing may call it again.
	if strings.Contains(shell, "setSidebarContext") {
		t.Errorf("js/shell.js still defines setSidebarContext — the sidebar sandbox list replaced that slot")
	}
	// The XSS house rule, pinned here as well as in the tree-wide hygiene
	// scan: the shell builds DOM only via el()/textContent/attribute setters.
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
}

// TestSidebarSandboxListMarkup pins the markup half of design §2.1: the
// sandbox list lives INSIDE #sidebar-nav — directly after the Sandboxes
// link, before the #/server link — and ships hidden and empty (shell.js
// fills it from live state). The old #sidebar-context slot is gone.
func TestSidebarSandboxListMarkup(t *testing.T) {
	html := readWebFile(t, "index.html")
	const needle = `id="sidebar-sandboxes"`
	if n := strings.Count(html, needle); n != 1 {
		t.Fatalf("index.html: %s occurs %d times, want exactly 1", needle, n)
	}
	navAt := strings.Index(html, `<nav id="sidebar-nav"`)
	listAt := strings.Index(html, needle)
	serverAt := strings.Index(html, `href="#/server"`)
	navClose := strings.Index(html, "</nav>")
	if navAt < 0 || serverAt < 0 || navClose < 0 {
		t.Fatalf("index.html lost the #sidebar-nav block or the #/server link")
	}
	if !(navAt < listAt && listAt < serverAt && serverAt < navClose) {
		t.Errorf("index.html: #sidebar-sandboxes must sit inside #sidebar-nav between the Sandboxes link and the #/server link (nav@%d list@%d server@%d /nav@%d)",
			navAt, listAt, serverAt, navClose)
	}
	if !strings.Contains(html, `<ul id="sidebar-sandboxes" class="sidebar-sandboxes" hidden></ul>`) {
		t.Errorf(`index.html: the list is not <ul id="sidebar-sandboxes" class="sidebar-sandboxes" hidden></ul> — it must start hidden and empty (shell.js owns the rows)`)
	}
	if strings.Contains(html, "sidebar-context") {
		t.Errorf("index.html still references the removed #sidebar-context slot — the keyed list replaced it")
	}
}

// TestSidebarSandboxListModule pins the module half of design §2.1: the row
// contract (class, encoded href, assistant destination, no new tabs) in
// shell.js, the deletion of the old "Current sandbox" copy, and app.js
// actually feeding the list at its chrome update points.
func TestSidebarSandboxListModule(t *testing.T) {
	shell := readWebFile(t, "js/shell.js")
	for _, want := range []string{
		"sidebar-sandbox-link",
		"encodeURIComponent(sandbox.id)",
		`"/assistant"`,
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("js/shell.js lost the sidebar-list contract %q — rows are same-tab hash links to #/s/<id>/assistant", want)
		}
	}
	if strings.Contains(shell, `"Current sandbox"`) {
		t.Errorf(`js/shell.js still carries the "Current sandbox" copy — the list replaced that slot`)
	}
	app := readWebFile(t, "js/app.js")
	if !strings.Contains(app, "setSidebarSandboxes,") {
		t.Errorf("js/app.js no longer imports setSidebarSandboxes — the sidebar list would never update")
	}
	if !strings.Contains(app, "setSidebarSandboxes(") {
		t.Errorf("js/app.js never calls setSidebarSandboxes — the sidebar list would stay frozen")
	}
	if strings.Contains(app, "setSidebarContext") {
		t.Errorf("js/app.js still references setSidebarContext — the call sites moved to setSidebarSandboxes")
	}

	// The call sites (Task 6 pin): the list is fed at exactly the chrome
	// update points — TWO feeds (the ctx.setState live-refresh path, which
	// keeps the current route's row highlighted via currentSandboxId, and
	// renderRoute's authed branch) and THREE clears (the guest/signed-out
	// route branch, the 401 swap, and the unreachable screen). A sixth call
	// site or a dropped clear is a drift, so the count is pinned exactly.
	if n := strings.Count(app, "setSidebarSandboxes("); n != 5 {
		t.Errorf("js/app.js calls setSidebarSandboxes( %d times, want exactly 5 (ctx.setState feed, renderRoute authed feed, guest clear, 401 clear, unreachable clear)", n)
	}
	for _, want := range []string{
		"setSidebarSandboxes(state && state.sandboxes, currentSandboxId)",
		"setSidebarSandboxes(session.sandboxes, currentSandboxId)",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("js/app.js lost the sidebar-list feed %q", want)
		}
	}
	if n := strings.Count(app, "setSidebarSandboxes([], null)"); n != 3 {
		t.Errorf("js/app.js clears setSidebarSandboxes([], null) %d times, want exactly 3 (guest route branch, 401 swap, unreachable screen)", n)
	}
	// Order pins inside the two owners of the clear/fed state:
	// - ctx.setState feeds the list BEFORE it rings the asb:state bell (the
	//   assistant reconcile must never read a stale sidebar row).
	setState := jsSlice(t, app, "setState(state) {", "\n  },")
	iFeed := strings.Index(setState, "setSidebarSandboxes(state && state.sandboxes, currentSandboxId)")
	iBell := strings.Index(setState, `new CustomEvent("asb:state"`)
	if iFeed < 0 || iBell < 0 || iFeed > iBell {
		t.Errorf("js/app.js ctx.setState must feed setSidebarSandboxes BEFORE dispatching asb:state (offsets %d/%d)", iFeed, iBell)
	}
	// - renderRoute's authed branch feeds the list after ctx.state = session
	//   and before the view mounts.
	authed := jsSlice(t, app, "ctx.state = session;", "\n    return;")
	iState := strings.Index(authed, "ctx.state = session;")
	iSb := strings.Index(authed, "setSidebarSandboxes(session.sandboxes, currentSandboxId)")
	iMount := strings.Index(authed, "mountResult(route.view(ctx, params));")
	if iSb < 0 || iMount < 0 || !(iState < iSb && iSb < iMount) {
		t.Errorf("js/app.js renderRoute must feed setSidebarSandboxes(session.sandboxes, currentSandboxId) between ctx.state = session and the view mount (offsets %d/%d/%d)", iState, iSb, iMount)
	}
	// - the 401 swap clears the list right after it forgets the sandbox id
	//   (a signed-out visitor has no rows; a stale row is a fake affordance).
	unauth := jsSlice(t, app, `window.addEventListener("asb:unauthorized"`, "if (view && !view.querySelector")
	iForgetId := strings.Index(unauth, "currentSandboxId = null;")
	iClear := strings.Index(unauth, "setSidebarSandboxes([], null)")
	if iForgetId < 0 || iClear < 0 || iForgetId > iClear {
		t.Errorf("js/app.js 401 swap must clear setSidebarSandboxes([], null) after currentSandboxId = null (offsets %d/%d)", iForgetId, iClear)
	}
}

// TestSidebarSandboxListCSS pins the style half of design §2.1: rows mirror
// .nav-link on the graphite token ramp (no raw hex), the active row carries
// the cobalt tint + inset indicator, long names truncate instead of
// overflowing, the [hidden] attribute survives the flex display rule, and
// guest chrome hides the list (never a fake affordance for guests).
func TestSidebarSandboxListCSS(t *testing.T) {
	css := mustReadCSS(t)
	link := cssBlock(t, css, ".sidebar-sandbox-link {")
	for _, want := range []string{
		"padding: 9px 12px",
		"color: var(--sidebar-muted)",
	} {
		if !strings.Contains(link, want) {
			t.Errorf(".sidebar-sandbox-link is missing %q — rows mirror .nav-link on the graphite ramp", want)
		}
	}
	active := cssBlock(t, css, ".sidebar-sandbox-item.is-active {")
	if !strings.Contains(active, "box-shadow: inset 2px 0 0 var(--accent-bright)") {
		t.Errorf(".sidebar-sandbox-item.is-active lost the inset indicator — the active sandbox row box (name + gear action) must read like .nav-link.is-active")
	}
	item := cssBlock(t, css, ".sidebar-sandbox-item {")
	for _, want := range []string{"display: flex", "align-items: center"} {
		if !strings.Contains(item, want) {
			t.Errorf(".sidebar-sandbox-item is missing %q — the row box must hold the sandbox link and the far-right gear action", want)
		}
	}
	action := cssBlock(t, css, ".sidebar-sandbox-action {")
	for _, want := range []string{"flex: none", "padding-right"} {
		if !strings.Contains(action, want) {
			t.Errorf(".sidebar-sandbox-action is missing %q — the active row's gear action sits inside the row box at the far right", want)
		}
	}
	name := cssBlock(t, css, ".sidebar-sandbox-name {")
	for _, want := range []string{
		"min-width: 0",
		"overflow: hidden",
		"text-overflow: ellipsis",
		"white-space: nowrap",
	} {
		if !strings.Contains(name, want) {
			t.Errorf(".sidebar-sandbox-name is missing %q — long names truncate instead of overflowing the drawer", want)
		}
	}
	for blockName, block := range map[string]string{
		".sidebar-sandbox-link":           link,
		".sidebar-sandbox-item":           item,
		".sidebar-sandbox-item.is-active": active,
		".sidebar-sandbox-action":         action,
		".sidebar-sandbox-name":           name,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the sidebar list stays on the graphite token ramp", blockName)
		}
	}
	// The UA [hidden] rule loses to an author display:flex; without this
	// override the hidden-at-rest list would still render.
	if !strings.Contains(css, ".sidebar-sandboxes[hidden] { display: none; }") {
		t.Errorf("app.css lost .sidebar-sandboxes[hidden] { display: none; } — the hidden attribute must win over the flex display rule")
	}
	if !strings.Contains(css, `#app[data-authed="false"] #sidebar-sandboxes`) {
		t.Errorf(`app.css lost the guest hide for #sidebar-sandboxes — a signed-out visitor has no sandboxes to navigate to (fake affordance)`)
	}
	if strings.Contains(css, "sidebar-context") {
		t.Errorf("app.css still carries .sidebar-context styles — the keyed list replaced that slot")
	}
}

// The About & updates card's branch surface (the deploy-manifest flow): the
// card tracks the branch install.sh --dev recorded, offers Check branch and
// (behind) an Upgrade confirm, and keeps the dev dead-end note for manifests-
// less dev builds. Copy is a contract: the browser suite and the operator's
// trust both read these sentences.
func TestAboutCardBranchCopy(t *testing.T) {
	server := readWebFile(t, "js/views/server.js")
	for _, want := range []string{
		`"Tracked branch: "`,
		`"Not checked against the branch yet."`,
		`"Up to date with origin/"`,
		`commits behind on origin/`,
		`"Check branch"`,
		`"Upgrade now"`,
		`"Upgrade from "`,
		`"Branch check failed: "`,
		`diag.branch`,
		`"Development build`,
		`"update-branch-check"`,
		`"update-branch-upgrade"`,
	} {
		if !strings.Contains(server, want) {
			t.Errorf("js/views/server.js is missing %q — the About card's branch surface (tracked line, verdicts, verbs, job captions) is the operator's view of the upgrade flow", want)
		}
	}
	// The branch surface must be gated on a manifest: a release deployment
	// (no diag.branch) keeps today's card untouched, dead-end note included.
	if !strings.Contains(server, "br && br.branch") {
		t.Errorf("server.js does not gate the branch surface on the manifest (br && br.branch) — a release deployment must not see branch verbs")
	}
}
