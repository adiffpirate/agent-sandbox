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
		"context-title", "sidebar-context",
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
		"◆",                     // the inline brand mark (no external asset)
		`>Homebase</a>`,         // wordmark text, accessible brand name
		`aria-label="Primary"`,  // the sidebar nav is labelled
		`>Sandboxes</a>`,        // nav destination 1
		`>Settings</a>`,         // nav destination 2
		`>New sandbox</button>`, // the one primary action
		`aria-live="polite"`,    // the status digest announces honestly
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lost shell copy %q", want)
		}
	}
	// The wordmark must be the home link.
	if !regexp.MustCompile(`<a class="wordmark" href="#/">`).MatchString(html) {
		t.Errorf(`index.html: the wordmark is not <a class="wordmark" href="#/">`)
	}
	// Nav links keep their hash destinations.
	if !strings.Contains(html, `href="#/"`) || !strings.Contains(html, `href="#/server"`) {
		t.Errorf("index.html: sidebar nav lost the #/ or #/server destinations")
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
	"setContextTitle", "setSidebarContext",
}

func TestShellModuleExportsAndNoInjection(t *testing.T) {
	shell := readWebFile(t, "js/shell.js")
	for _, name := range shellExports {
		if !strings.Contains(shell, "export function "+name) {
			t.Errorf("js/shell.js does not export function %s — the shell interface changed; app.js/Task 3.2 consume it", name)
		}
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
