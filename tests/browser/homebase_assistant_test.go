// homebase_assistant_test.go — TestHomebaseAssistant (Task 4.2 + Phase A
// Task 6): the VM-free end-to-end scenario for the Homebase assistant route.
// It seeds a running (alpha) and a stopped (beta) sandbox through the
// pre-daemon hook, fronts alpha's AgentVM with a recording fake agent, and
// drives the whole #/s/<id>/assistant story through the real panel in a real
// browser:
//
//  1. fixture + fake agent + sign-in; dashboard shows alpha Running / beta
//     Stopped; the sidebar sandbox list shows both rows (nav order, honest
//     status dots, same-tab hrefs, no active row outside a sandbox route)
//     and the beta row navigates to the honest stopped card
//  2. same-tab hash nav from the dashboard's Open assistant (no reload, no new tab)
//  3. shell autohide + the exact iframe contract (src/title/sandbox/referrerpolicy/full-bleed)
//  4. the proxied agent round trip: injected Basic auth, stripped Cookie,
//     no X-Forwarded-*/Proxy-Auth, same-origin POST proof, SSE, upstream
//     framing bait neutralized, upstream Set-Cookie stripped from the panel
//  5. the fixed left sidebar rail + the sandbox settings panel (Phase A):
//     the shared sidebar fixed on the left with the stage reserving the
//     rail width; folded rail shows just the home-icon wordmark + the active
//     sandbox row's gear (no arrow/quick rail/floating dock), gear inside
//     the active row box aligned far right and before the frame in DOM
//     order, the gear's dialog ARIA contract, the full card roster over the
//     assistant (embedded mode: no back arrow, no Open assistant), the
//     iframe expando marker surviving every open/close, #app inert, focus
//     inside the sheet, the close paths (X, real Escape, backdrop press)
//     each restoring focus to the CURRENT gear, the nested Internet-access
//     modal layering over the panel (one Escape per layer), the Files
//     card's Open link navigating with clean teardown, and the exclusivity
//     pins (palette refuses Ctrl+K over the panel; the sidebar gear sits
//     in #app's inert subtree behind the overlay backdrop)
//  6. hover-expanding the sidebar WITHOUT unmounting the iframe (expando
//     marker): the fixed left sidebar widens in flow to the EXACT homepage
//     sidebar style and the framed agent shrinks beside it (no overlay
//     backdrop, main stays live); moving the pointer away folds it back;
//     the wordmark home icon navigates home
//  7. the sandbox page's Open assistant + exactly one new document hit;
//     the sidebar marks the route's sandbox row active
//  8. honest stopped / missing assistant states (synthetic hash, no reload):
//     the stopped route still carries the gear + the active sidebar row, its
//     panel shows the honest Stopped status, and the Files card reaches the
//     stopped sandbox's files page with the panel fully torn down
//  9. the phone viewport (390px): the panel goes near-fullscreen, stays
//     inside the viewport, and scrolls internally
//  10. the real daemon gate outside the iframe (401 cookie-less, 403 no-CSRF,
//     200 with session + same-origin proof, sanitized 200 document)
//  11. final strict air-gap + dialog tripwire
//
// VM-free by construction: no golden image, no real VM, no sandbox verbs —
// only seeded files and one fake sleep process (see assistant_helpers.go).
package browser

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"
)

const (
	assistantPass = "household-e2e-assistant-pass"
	alphaID       = "alpha-a1b2c3"
	betaID        = "beta-d4e5f6"

	// frameSandboxAttr is the EXACT iframe sandbox token list from
	// assistant.js FRAME_SANDBOX (lockstep): the top-navigation token is
	// deliberately absent, and no pointer-lock/device-capture token rides.
	frameSandboxAttr = "allow-same-origin allow-scripts allow-forms allow-popups allow-downloads allow-modals"

	// noReloadSentinel proves no route change in this scenario reloaded the
	// top-level page (a reload would wipe it).
	noReloadSentinel = "hb-no-reload"
)

// gearOpenExpr focuses the assistant rail's gear (a programmatic .click()
// does not move focus, and the panel captures the opener for its fallback
// restore) and clicks it. Every panel open in this scenario rides it.
const gearOpenExpr = `(function(){var g=document.getElementById('sandbox-settings-button');if(!g)return 'NOGEAR';g.focus();g.click();return 'OK';})()`

// panelClosedExpr reports the panel's closed-state contract in one string:
// the sheet is gone, #app lost inert, focus sits on the CURRENT gear, the
// gear says "false", and the framed document's expando marker is untouched.
const panelClosedExpr = `(function(){var s=document.getElementById('sandbox-settings-panel');var ae=document.activeElement;var g=document.getElementById('sandbox-settings-button');var f=document.getElementById('assistant-frame');var who=ae?(ae.classList&&ae.classList.contains('wordmark')?'wordmark':(ae.id||ae.tagName)):'NOACTIVE';return [s?'PANEL-STILL-THERE':'gone',String(document.getElementById('app').hasAttribute('inert')),who,g?String(g.getAttribute('aria-expanded')):'NOGEAR',f?(f.__keep==='marker'?'marker-kept':'marker-lost'):'NOFRAME'].join('|');})()`

const panelClosedWant = "gone|false|wordmark|false|marker-kept"

// sidebarRowsExpr reports both seeded rows' active state + aria-current in
// nav order (alpha first — state order is slot order): "active/page;idle/null"
// style. The dashboard marks no row; any #/s/<id> subroute marks that
// sandbox's row (shell.js setActiveNav + setSidebarSandboxes).
func sidebarRowsExpr() string {
	return `(function(){function st(id){var n=document.querySelector('a.sidebar-sandbox-link[data-sandbox-id="'+id+'"]');if(!n)return 'NOROW';return (n.classList.contains('is-active')?'active':'idle')+'/'+String(n.getAttribute('aria-current'));}return st('` +
		alphaID + `')+';'+st('` + betaID + `');})()`
}

func TestHomebaseAssistant(t *testing.T) {
	gate(t)

	// The seed runs BEFORE the daemon exec (the registry is loaded once at
	// startup). The seed is captured for the assertions below; its cleanup
	// is registered right after the fixture so it runs BEFORE fix.teardown
	// (defer order: tab cancel -> alloc cancel -> fake agent -> seed ->
	// fixture), which makes the fixture teardown see alpha as stopped and
	// never issue a real stop against the fake VM.
	var seed *fakeSandboxSeed
	fix := startFixtureWithOptions(t, "assistant", &modelCfg{}, fixtureOptions{
		BeforeDaemon: func(stateDir string, panelPort int) error {
			s, err := seedFakeSandboxes(t, stateDir)
			if err != nil {
				return err
			}
			// Final confirmation M4: seed a folder + file in beta's project
			// folder so the Files page renders a real folder row and the
			// breadcrumb trail (the phone 44px target pin below drives
			// them; read-only listing, no lifecycle verb).
			betaFolder := filepath.Join(stateDir, "projects", s.Beta.ID)
			if err := os.MkdirAll(filepath.Join(betaFolder, "docs"), 0700); err != nil {
				s.cleanup()
				return err
			}
			if err := os.WriteFile(filepath.Join(betaFolder, "docs", "readme.txt"), []byte("hello\n"), 0600); err != nil {
				s.cleanup()
				return err
			}
			if err := os.WriteFile(filepath.Join(betaFolder, "notes.txt"), []byte("hello\n"), 0600); err != nil {
				s.cleanup()
				return err
			}
			seed = s
			return nil
		},
	})
	defer fix.teardown()
	defer seed.cleanup()

	// Bootstrap the passphrase and the Go-side polling session FIRST: the
	// state API (waitSandboxStatus) is behind the session cookie, and login
	// needs the passphrase to exist. The browser keeps its own session.
	fix.bootstrapPassphrase(t, assistantPass)
	fix.clientSignIn(t)

	// State truth before any browser action: alpha on, beta off, and the
	// state API's agentWebPort matches the seeded family formula.
	alphaRow := fix.waitSandboxStatus(t, "alpha", "on", 30*time.Second)
	betaRow := fix.waitSandboxStatus(t, "beta", "off", 30*time.Second)
	if alphaRow.AgentWebPort != seed.Alpha.Ports.AgentWeb {
		t.Fatalf("state API agentWebPort for alpha = %d, want the seeded %d", alphaRow.AgentWebPort, seed.Alpha.Ports.AgentWeb)
	}
	if betaRow.AgentWebPort != seed.Beta.Ports.AgentWeb {
		t.Fatalf("state API agentWebPort for beta = %d, want the seeded %d", betaRow.AgentWebPort, seed.Beta.Ports.AgentWeb)
	}

	// The fake agent occupies alpha's AgentVM — the exact loopback upstream
	// the real agentproxy dials. Started only after the daemon is ready so
	// the slot probe stays honest and nothing races the daemon's binds.
	fake := startFakeAgent(t, seed.Alpha.Ports.AgentVM, fakeAgentPassword)
	defer fake.close()
	if fake.port != seed.Alpha.Ports.AgentVM {
		t.Fatalf("fake agent bound %d, want the seeded AgentVM %d", fake.port, seed.Alpha.Ports.AgentVM)
	}
	agentOrigin := "http://127.0.0.1:" + strconv.Itoa(seed.Alpha.Ports.AgentWeb)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	// ------------------------------ step 1 --------------------------------
	// Sign in through the panel's own form; the dashboard must show the two
	// seeded sandboxes with their honest states.
	tab.navigate(fix.baseURL + "/")
	tab.signInUI(assistantPass)
	tab.waitForShellAuthed("true")
	tab.wantText("Your sandboxes", "h-dashboard-header")

	dashCardStatus := func(name string) string {
		return tab.jsStr(fmt.Sprintf(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf(%s)===0;});if(!l)return 'NOCARD';var c=l.closest('section.card');var m=c&&c.querySelector('.dash-meta');return m?norm(m.textContent):'NOMETA';})()`, q(name)))
	}
	// Poll until both cards carry their honest state (the dashboard renders
	// synchronously after boot's getState, but the poll keeps the pin from
	// racing the first paint).
	tab.waitExpr(`(function(){function st(name){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf(name)===0;});if(!l)return null;var c=l.closest('section.card');var m=c&&c.querySelector('.dash-meta');return m?norm(m.textContent):null;}return st('alpha')==='Running'&&st('beta')==='Stopped';})()`, "dashboard card states", 20*time.Second)
	if got := dashCardStatus("alpha"); got != "Running" {
		t.Fatalf("alpha dashboard card status = %q, want Running", got)
	}
	if got := dashCardStatus("beta"); got != "Stopped" {
		t.Fatalf("beta dashboard card status = %q, want Stopped", got)
	}
	// The shell's context surfaces on the dashboard (shell.js setContextTitle
	// / setSidebarSandboxes, wired at app.js renderRoute): the topbar heading
	// is "Sandboxes", and the sidebar sandbox list shows BOTH seeded rows —
	// in nav order (state order is slot order: alpha first), each a same-tab
	// hash link to that sandbox's assistant with its honest status dot, no
	// target machinery, and NO active row (the dashboard sits inside no
	// sandbox route).
	tab.waitExpr(`(function(){var n=document.getElementById('context-title');return !!(n&&norm(n.textContent)==='Sandboxes');})()`, "dashboard context title", 20*time.Second)
	tab.waitExpr(`(function(){var l=document.getElementById('sidebar-sandboxes');return !!(l&&!l.hidden&&all('a.sidebar-sandbox-link').length===2);})()`, "dashboard sidebar list", 20*time.Second)
	if got := tab.jsStr(`(function(){return all('a.sidebar-sandbox-link').map(function(a){var d=a.querySelector('.status-dot');var n=a.querySelector('.sidebar-sandbox-name');return [norm(n?n.textContent:''),a.getAttribute('href'),String(a.getAttribute('target')),d?d.className:'NODOT',a.classList.contains('is-active')?'active':'idle',String(a.getAttribute('aria-current'))].join('|');}).join(';');})()`); got != "alpha|#/s/"+alphaID+"/assistant|null|status-dot is-live|idle|null;beta|#/s/"+betaID+"/assistant|null|status-dot is-stopped|idle|null" {
		t.Fatalf("dashboard sidebar sandbox rows = %q, want alpha live row then beta stopped row (same-tab hrefs, no target, no active row)", got)
	}
	// The homepage sidebar is the canonical sidebar: home-icon wordmark, no
	// diamond, and its geometry/type is captured for the expanded-assistant
	// equality pin in step 6 ("exactly the same sidebar").
	if got := tab.jsStr(`(function(){var w=document.querySelector('#sidebar .wordmark');return [w?w.getAttribute('href'):'NOBRAND',w&&w.querySelector('.wordmark-home')?'has-home-icon':'NO-HOME-ICON',w?norm(w.textContent):'',String(document.documentElement.innerHTML.indexOf('◆')>=0)].join('|');})()`); got != "#/|has-home-icon|Homebase|false" {
		t.Fatalf("homepage sidebar wordmark = %q, want #/|has-home-icon|Homebase|false (home icon replaces the old diamond)", got)
	}
	tab.call(`(function(){var sb=document.getElementById('sidebar');var cs=getComputedStyle(sb);var w=document.querySelector('#sidebar .wordmark');var ws=getComputedStyle(w);var nav=document.querySelector('#sidebar-nav .nav-link');var ns=getComputedStyle(nav);var foot=document.querySelector('.sidebar-footer');window.__homeSidebarStyle=[cs.width,cs.paddingTop,cs.paddingRight,cs.paddingBottom,cs.paddingLeft,cs.backgroundColor,cs.borderRightWidth,ws.fontSize,ws.fontWeight,ns.fontSize,ns.paddingTop,getComputedStyle(foot).display].join('|');return 'OK';})()`, "h-home-sidebar-style")
	// Settle the staggered card-in entrance before the evidence shot, so it
	// never catches the dashboard mid-fade (a rendering-bug look that is
	// really animation timing).
	tab.settle(1500 * time.Millisecond)
	tab.shot("h01-dashboard")

	// The beta row is a real door: clicking it from the dashboard lands on
	// the honest STOPPED card in the same tab (no iframe — a stopped box
	// makes no agent request, so the strict air-gap policy holds), then the
	// synthetic hash walks back home for step 2.
	tab.call(`(function(){var n=document.querySelector('a.sidebar-sandbox-link[data-sandbox-id="`+betaID+`"]');if(!n)return 'NOROW';n.click();return 'OK';})()`, "h-sidebar-beta")
	tab.waitExpr(`location.hash === '#/s/`+betaID+`/assistant'`, "beta assistant hash from sidebar row", 20*time.Second)
	tab.wantText("This sandbox is not running. Start it to open the assistant.", "h-sidebar-beta-stopped")
	if got := tab.jsStr(`String(document.getElementById('assistant-frame')===null)`); got != "true" {
		t.Fatal("the sidebar beta row mounted an assistant frame")
	}
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-sidebar-back")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash from sidebar row", 20*time.Second)

	// ------------------------------ step 2 --------------------------------
	// The no-reload sentinel + the top-level page target census, then the
	// dashboard's Open assistant contract: a SAME-TAB hash anchor with the
	// exact href and no target/rel; the stopped card has none (it has Start).
	tab.call(`(function(){window.__homebaseNoReload=`+q(noReloadSentinel)+`;return 'OK';})()`, "h-sentinel")
	targetsBefore := pageTargetCount(t, tab.ctx)

	openInfo := tab.jsStr(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('alpha')===0;});if(!l)return 'NOCARD';var c=l.closest('section.card');var a=c&&c.querySelector('a.btn-open');if(!a)return 'NOOPEN';return a.tagName+'|'+a.getAttribute('href')+'|'+String(a.getAttribute('target'))+'|'+String(a.getAttribute('rel'));})()`)
	if wantOpen := "A|#/s/" + alphaID + "/assistant|null|null"; openInfo != wantOpen {
		t.Fatalf("alpha dashboard Open assistant = %q, want %q", openInfo, wantOpen)
	}
	betaInfo := tab.jsStr(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('beta')===0;});if(!l)return 'NOCARD';var c=l.closest('section.card');var open=c&&c.querySelector('a.btn-open');var start=matchEl(Array.from(c.querySelectorAll('button')),'Start',false);return (open?'HASOPEN':'NOOPEN')+'|'+(start?'HASSTART':'NOSTART');})()`)
	if betaInfo != "NOOPEN|HASSTART" {
		t.Fatalf("beta stopped card = %q, want NOOPEN|HASSTART (no Open assistant, Start present)", betaInfo)
	}
	tab.shot("h02-dashboard-links")

	// Opt into the agent's exact origin for the assistant window, then click
	// the running card's Open assistant.
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	// Task 12 (veil): record the loading veil WHILE it is mounted — the
	// frame's load event removes it and the fake agent answers fast, so a
	// post-load read would always miss it. A MutationObserver on #view
	// catches the first .assistant-veil the route mounts and snapshots its
	// role + status sentence (the pinned copy contract).
	tab.call(`(function(){window.__veilSeen='';var view=document.getElementById('view');var snap=function(){var v=document.querySelector('.assistant-veil');if(v&&!window.__veilSeen){window.__veilSeen=(v.getAttribute('role')||'')+'|'+norm(v.textContent);return true;}return false;};if(!snap()){var obs=new MutationObserver(function(){if(snap())obs.disconnect();});obs.observe(view,{childList:true,subtree:true});}return 'OK';})()`, "h-veil-observer")
	tab.call(`jsClick('a.btn-open')`, "h-open-assistant")
	tab.waitExpr(`location.hash === '#/s/`+alphaID+`/assistant'`, "assistant hash", 20*time.Second)

	// ------------------------------ step 3 --------------------------------
	// Same-tab / no-reload proof: the sentinel survived and no new top-level
	// page target appeared.
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel = %q, want %q (the route reloaded the page)", got, noReloadSentinel)
	}
	if got := pageTargetCount(t, tab.ctx); got != targetsBefore {
		t.Fatalf("top-level page target count = %d, want %d (Open assistant opened a new tab)", got, targetsBefore)
	}
	// Shell autohide + the shared LEFT sidebar: assistant data-shell, topbar
	// gone, the sidebar fixed on the left folded to its 56px rail (home-icon
	// wordmark + the active sandbox row's gear, full nav hidden, live and
	// never inert), no arrow/quick-rail/floating dock, and the iframe
	// carrying the exact src/title/sandbox/referrerpolicy and filling the
	// viewport MINUS the folded rail.
	if got := tab.jsStr(`String(document.getElementById('app').getAttribute('data-shell'))`); got != "assistant" {
		t.Fatalf(`data-shell = %q, want "assistant"`, got)
	}
	if got := tab.jsStr(`(function(){var s=getComputedStyle(document.getElementById('topbar'));return s.display==='none'?'display-none':(s.visibility==='hidden'?'vis-hidden':'visible');})()`); got != "display-none" {
		t.Fatalf("assistant topbar visibility = %q, want display-none", got)
	}
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-56)<0.5 && !!fr && Math.abs(fr.left-56)<=2 && Math.abs(fr.width-(window.innerWidth-56))<=2;})()`, "folded rail settled", 5*time.Second)
	if got := tab.jsStr(assistantRailStateExpr); got != "assistant|fixed|visible|0|56|visible|text-hidden|visible|nav-hidden|row-active|hidden|none|gear-in-row|hidden|gear-hidden|bd-hidden|false|false|null|56|1224|clean" {
		t.Fatalf("folded assistant sidebar rail = %q, want fixed left 56px rail with home icon + active-row gear, full nav hidden, no backdrop, no arrow/quick rail/dock", got)
	}
	frameInfo := tab.jsStr(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';var r=f.getBoundingClientRect();return [f.getAttribute('src'),f.title,f.getAttribute('sandbox'),f.getAttribute('referrerpolicy'),String(Math.round(r.width)),String(Math.round(r.height)),String(window.innerWidth),String(window.innerHeight)].join('|');})()`)
	if frameInfo == "NOFRAME" {
		t.Fatal("no #assistant-frame on the assistant route")
	}
	fields := strings.Split(frameInfo, "|")
	if len(fields) != 8 {
		t.Fatalf("unexpected frame info shape: %q", frameInfo)
	}
	if fields[0] != agentOrigin+"/" {
		t.Fatalf("iframe src = %q, want %q", fields[0], agentOrigin+"/")
	}
	if fields[1] != "Assistant \u2014 alpha" {
		t.Fatalf("iframe title = %q, want %q", fields[1], "Assistant \u2014 alpha")
	}
	if fields[2] != frameSandboxAttr {
		t.Fatalf("iframe sandbox = %q, want the exact %q (no top-navigation token)", fields[2], frameSandboxAttr)
	}
	if fields[3] != "same-origin" {
		t.Fatalf("iframe referrerpolicy = %q, want same-origin", fields[3])
	}
	w, _ := strconv.Atoi(fields[4])
	h, _ := strconv.Atoi(fields[5])
	iw, _ := strconv.Atoi(fields[6])
	ih, _ := strconv.Atoi(fields[7])
	if abs(w-(iw-56)) > 2 || abs(h-ih) > 2 {
		t.Fatalf("iframe rect %dx%d does not fill the viewport %dx%d minus the 56px folded rail (2px tolerance)", w, h, iw, ih)
	}
	// Let the rail settle before the evidence shot.
	tab.settle(2 * time.Second)
	tab.shot("h03-assistant-framed")

	// ------------------------------ step 4 --------------------------------
	// The proxied round trip. Waiting for POST /api/sse-received is the
	// strongest framing proof there is: the fake document's bait headers
	// (X-Frame-Options: DENY + frame-ancestors 'none') must have been
	// neutralized by the proxy for the frame to load AND for its script to
	// run far enough to open the EventSource and POST the SSE payload back.
	type reqPair struct{ method, path string }
	for _, np := range []reqPair{
		{"GET", "/"}, {"GET", "/app.css"}, {"GET", "/app.js"},
		{"GET", "/api/ping"}, {"POST", "/api/mutate"}, {"POST", "/api/sse-received"},
	} {
		if !fake.waitForRequest(np.method, np.path, 30*time.Second) {
			tab.shot("FAILED-h-agent-requests")
			var dump []string
			for _, r := range fake.recorded() {
				dump = append(dump, fmt.Sprintf("%s %s authValid=%v", r.Method, r.Path, r.AuthValid))
			}
			t.Fatalf("fake agent never recorded %s %s within 30s (recorded: %s)", np.method, np.path, strings.Join(dump, "; "))
		}
	}
	// Per-request hygiene: injected credential on EVERY request, the browser's
	// session cookie stripped, no forwarding claims. The credential VALUE is
	// never printed — only presence/validity.
	var violations []string
	var mutate *agentRequest
	var sseRecv *agentRequest
	for i, r := range fake.recorded() {
		if !r.AuthValid {
			violations = append(violations, fmt.Sprintf("request #%d %s %s: injected Basic credential missing/invalid (present=%v)", i, r.Method, r.Path, r.AuthPresent))
		}
		if r.Cookie != "" {
			violations = append(violations, fmt.Sprintf("request #%d %s %s: carried a Cookie header (%q) — the proxy must strip it", i, r.Method, r.Path, r.Cookie))
		}
		if r.XForwardedFor != "" {
			violations = append(violations, fmt.Sprintf("request #%d %s %s: carried X-Forwarded-For %q", i, r.Method, r.Path, r.XForwardedFor))
		}
		if r.ProxyAuthorization != "" {
			violations = append(violations, fmt.Sprintf("request #%d %s %s: carried Proxy-Authorization", i, r.Method, r.Path))
		}
		if r.Method == "POST" && r.Path == "/api/mutate" && mutate == nil {
			mut := r
			mutate = &mut
		}
		if r.Method == "POST" && r.Path == "/api/sse-received" && sseRecv == nil {
			rec := r
			sseRecv = &rec
		}
	}
	if len(violations) > 0 {
		t.Fatalf("fake-agent request hygiene violated:\n  %s", strings.Join(violations, "\n  "))
	}
	// The same-origin POST proof the proxy's CSRF gate demands: Sec-Fetch-Site
	// same-origin AND the exact agent Origin (a missing Origin is a rejection
	// there, so anything that reached the fake agent must carry it).
	if mutate == nil {
		t.Fatal("no POST /api/mutate recorded")
	}
	if mutate.SecFetchSite != "same-origin" {
		t.Fatalf("POST /api/mutate Sec-Fetch-Site = %q, want same-origin", mutate.SecFetchSite)
	}
	if mutate.Origin != agentOrigin {
		t.Fatalf("POST /api/mutate Origin = %q, want the exact agent origin %q", mutate.Origin, agentOrigin)
	}
	if !strings.Contains(mutate.Body, `"change":"from-agent"`) {
		t.Fatalf("POST /api/mutate body = %q, want the framed app's JSON change marker", mutate.Body)
	}
	if sseRecv == nil {
		t.Fatal("no POST /api/sse-received recorded")
	}
	if sseRecv.Body != "hello" {
		t.Fatalf("POST /api/sse-received body = %q, want the SSE payload 'hello' posted back", sseRecv.Body)
	}
	// The frame actually loaded (the veil is gone once the load event fires)
	// — the bait headers did not prevent it.
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "frame load event", 20*time.Second)
	if got := tab.jsStr(`String(document.querySelectorAll('.assistant-veil').length)`); got != "0" {
		t.Fatalf("loading veil still mounted (%s), want it removed after the frame loaded", got)
	}
	// Task 12: the veil that WAS mounted carried its pinned contract (the
	// observer snapshotted it before the load event removed it).
	if got := tab.jsStr(`window.__veilSeen || ''`); got != "status|Loading assistant\u2026" {
		t.Fatalf("loading veil snapshot = %q, want status|Loading assistant\u2026 (role=status + the pinned sentence)", got)
	}
	// The upstream Set-Cookie never reached the browser: neither the panel's
	// cookie jar view nor its DOM carries the leaked cookie, its value, or
	// the agent password (which only ever lives host-side and in the proxy's
	// injected header).
	docCookie := tab.jsStr(`document.cookie`)
	outerHTML := tab.jsStr(`document.documentElement.outerHTML`)
	bodyText := tab.jsStr(`document.body.innerText`)
	for _, banned := range []string{leakedCookieName, leakedCookieValue, fakeAgentPassword} {
		if strings.Contains(docCookie, banned) || strings.Contains(outerHTML, banned) || strings.Contains(bodyText, banned) {
			t.Fatalf("panel surface leaked %q (document.cookie / outerHTML / body text)", banned)
		}
	}
	// Air-gap with the exact panel + agent origin allowed, and the audit must
	// actually have SEEN agent-origin traffic (the frame's requests).
	tab.checkAirGap()
	sawAgentRequest := false
	for _, u := range tab.requestURLs() {
		if strings.HasPrefix(u, agentOrigin) {
			sawAgentRequest = true
			break
		}
	}
	if !sawAgentRequest {
		t.Fatal("the request audit never saw an agent-origin request — the air-gap audit is not covering the framed traffic")
	}
	tab.checkNoDialogs()

	// ------------------------------ step 5 --------------------------------
	// The fixed left sidebar rail + the sandbox settings panel (Phase A).
	// The expando marker goes on the frame NOW: it must survive every panel
	// open/close below AND the hover-expand walk in step 6 — the framed
	// document is never unmounted by either.
	tab.call(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';f.__keep='marker';return 'OK';})()`, "h-expando-panel")
	// Gear DOM placement: the gear sits inside the ACTIVE sandbox row's box
	// (after the sandbox link, inside .sidebar-sandbox-action aligned far
	// right), and the sidebar sits before .app-main/the frame in DOM order
	// (the iframe's Tab trap strands anything appended after it). The gear
	// carries its dialog ARIA contract plus the Task 12 title tooltip
	// alongside the aria-label.
	railOrder := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var item=document.querySelector('#sidebar-sandboxes .sidebar-sandbox-item.is-active');var link=item?item.querySelector('.sidebar-sandbox-link'):null;var action=item?item.querySelector('.sidebar-sandbox-action'):null;var g=document.getElementById('sandbox-settings-button');var f=document.getElementById('assistant-frame');if(!sb||!item||!link||!action||!g||!f)return 'MISSING';var follows=function(a,b){return !!(a.compareDocumentPosition(b)&Node.DOCUMENT_POSITION_FOLLOWING);};return [item.classList.contains('is-active')?'active-row':'not-active',item.contains(link)?'row-has-link':'row-no-link',action.contains(g)?'action-has-gear':'action-no-gear',follows(link,g)?'link-before-gear':'gear-before-link',follows(sb,f)?'sidebar-before-frame':'frame-before-sidebar',String(g.getAttribute('aria-expanded')),String(g.getAttribute('aria-haspopup')),String(g.getAttribute('aria-controls')),String(g.getAttribute('aria-label')),String(g.getAttribute('title'))].join('|');})()`)
	if want := "active-row|row-has-link|action-has-gear|link-before-gear|sidebar-before-frame|false|dialog|sandbox-settings-panel|Open sandbox settings|Sandbox settings"; railOrder != want {
		t.Fatalf("assistant rail order = %q, want %q", railOrder, want)
	}

	// The gear opens the FULL sandbox settings panel over the assistant: the
	// title bar + close control, the sandbox's name, the complete card roster
	// (embedded mode — NO back arrow, NO Open assistant anchor), #app inert
	// behind it, focus INSIDE the sheet, the gear announcing expanded — and
	// the framed document untouched (marker kept).
	tab.call(gearOpenExpr, "h-gear-open")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "settings panel open", 20*time.Second)
	panelMeta := tab.jsStr(`(function(){var s=document.getElementById('sandbox-settings-panel');if(!s)return 'NOPANEL';var title=s.querySelector('.sandbox-panel-title');var close=s.querySelector('.sandbox-panel-close');var name=s.querySelector('.sb-name');var titles=all('#sandbox-settings-panel .card-title').map(function(t){return norm(t.textContent);}).join('|');var f=document.getElementById('assistant-frame');return [title?norm(title.textContent):'NOTITLE',close?'has-close':'no-close',String(close?close.getAttribute('aria-label'):''),name?norm(name.textContent):'NONAME',titles,String(s.querySelectorAll('.back-link').length),String(s.querySelectorAll('a.sb-open').length),String(document.getElementById('app').hasAttribute('inert')),String(s.contains(document.activeElement)),String(document.getElementById('sandbox-settings-button').getAttribute('aria-expanded')),f?(f.__keep==='marker'?'marker-kept':'marker-lost'):'NOFRAME'].join('|');})()`)
	wantPanel := "Sandbox settings|has-close|Close sandbox settings|alpha|" +
		"Internet access|Assistant|Address|Port forwarding|Global instructions|Password|Add-ons|Usage|Files \u00b7 Activity & logs|Stop sandbox|Reset to clean state|Delete sandbox|" +
		"0|0|true|true|true|marker-kept"
	if panelMeta != wantPanel {
		t.Fatalf("settings panel = %q, want %q", panelMeta, wantPanel)
	}
	tab.settle(2 * time.Second)
	tab.shot("h10-panel-open")

	// Close via the X button: the sheet leaves the DOM, #app loses inert,
	// focus lands back on the CURRENT gear, the gear says "false", and the
	// framed document is untouched.
	tab.call(`jsClick('.sandbox-panel-close')`, "h-panel-x")
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "panel closed via X", 10*time.Second)
	if got := tab.jsStr(panelClosedExpr); got != panelClosedWant {
		t.Fatalf("panel after the X close = %q, want %q", got, panelClosedWant)
	}
	tab.settle(1500 * time.Millisecond)
	tab.shot("h11-panel-closed")

	// Reopen, then a REAL Escape closes the panel (the overlay's capture
	// handler owns the key — one press, one layer) with the same cleanup.
	tab.call(gearOpenExpr, "h-gear-reopen-escape")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "panel reopened for Escape", 10*time.Second)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "panel closed via Escape", 10*time.Second)
	if got := tab.jsStr(panelClosedExpr); got != panelClosedWant {
		t.Fatalf("panel after the Escape close = %q, want %q", got, panelClosedWant)
	}

	// Reopen, then a press on the BACKDROP itself closes the panel (the
	// overlay listens for mousedown on the backdrop node; clicks inside the
	// sheet never leak into a close).
	tab.call(gearOpenExpr, "h-gear-reopen-backdrop")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "panel reopened for backdrop", 10*time.Second)
	tab.call(`(function(){var bd=document.querySelector('.overlay-backdrop');if(!bd)return 'NOBACKDROP';bd.dispatchEvent(new MouseEvent('mousedown',{bubbles:true}));return 'OK';})()`, "h-panel-backdrop-close")
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "panel closed via backdrop", 10*time.Second)
	if got := tab.jsStr(panelClosedExpr); got != panelClosedWant {
		t.Fatalf("panel after the backdrop close = %q, want %q", got, panelClosedWant)
	}

	// The nested modal: the Internet access card's Change opens its modal
	// ABOVE the panel (the modal backdrop's z-index 65 outranks the overlay's
	// 60 — elementFromPoint at the shared center belongs to the modal). One
	// real Escape closes ONLY the modal (focus returns inside the panel); a
	// second Escape closes the panel (focus back on the gear).
	tab.call(gearOpenExpr, "h-gear-reopen-modal")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "panel reopened for the modal", 10*time.Second)
	tab.cardAction("Internet access", "Change", "h-panel-internet-change")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "internet modal open", 10*time.Second)
	if got := tab.jsStr(`modalText().indexOf('Nothing is deleted when the internet option changes.')>=0?'modal-copy':'NOMODALCOPY'`); got != "modal-copy" {
		t.Fatalf("internet modal body = %q, want the panel's own modal copy", got)
	}
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');var bd=document.querySelector('.modal-backdrop');var ov=document.querySelector('.overlay-backdrop');if(!m||!bd||!ov)return 'MISSING';var r=ov.getBoundingClientRect();var hit=document.elementFromPoint(Math.round(r.left+r.width/2),Math.round(r.top+r.height/2));var zm=parseInt(getComputedStyle(bd).zIndex,10);var zo=parseInt(getComputedStyle(ov).zIndex,10);return [bd.contains(hit)?'modal-at-center':'panel-at-center',String(zm),String(zo),String(zm>zo)].join('|');})()`); got != "modal-at-center|65|60|true" {
		t.Fatalf("modal layering over the panel = %q, want modal-at-center|65|60|true", got)
	}
	tab.settle(1500 * time.Millisecond)
	tab.shot("h12-nested-modal")
	// The modal's Escape closes ONLY the modal: the panel stays open and
	// focus returns inside it (the modal's opener was the panel's focused
	// control — a programmatic card click never moved focus).
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "modal closed via Escape", 10*time.Second)
	if got := tab.jsStr(`(function(){var s=document.getElementById('sandbox-settings-panel');if(!s)return 'panel-gone';return 'panel-open|'+String(s.contains(document.activeElement));})()`); got != "panel-open|true" {
		t.Fatalf("after the modal Escape = %q, want panel-open|true (one Escape closes one layer)", got)
	}
	// The second Escape closes the PANEL and returns focus to the gear.
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "panel closed via second Escape", 10*time.Second)
	if got := tab.jsStr(panelClosedExpr); got != panelClosedWant {
		t.Fatalf("panel after the second Escape = %q, want %q", got, panelClosedWant)
	}

	// Exclusivity: the palette refuses the Ctrl+K chord while the panel is
	// open (command.js's modal/overlay gate), and the sidebar gear sits
	// inside #app's inert subtree with the overlay backdrop covering its
	// point, so a real tap can never reach it behind the panel.
	tab.call(gearOpenExpr, "h-gear-reopen-excl")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "panel reopened for exclusivity", 10*time.Second)
	tab.js(blurActiveExpr)
	tab.pressKey("k", "ctrl")
	if got := tab.jsStr(`String(document.getElementById('command-palette-backdrop').hasAttribute('hidden'))`); got != "true" {
		t.Fatal("Ctrl+K opened the command palette while the settings panel was open")
	}
	if got := tab.jsStr(`(function(){var g=document.getElementById('sandbox-settings-button');var app=document.getElementById('app');var r=g.getBoundingClientRect();var hit=document.elementFromPoint(Math.round(r.left+r.width/2),Math.round(r.top+r.height/2));return [(g.closest('[inert]')===app?'gear-inert':'gear-live'),(hit&&hit.closest('.overlay-backdrop')?'backdrop-covers-gear':'point-not-covered')].join('|');})()`); got != "gear-inert|backdrop-covers-gear" {
		t.Fatalf("sidebar gear reachability while the panel is open = %q, want gear-inert|backdrop-covers-gear (the sidebar cannot be reached over the panel)", got)
	}
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "panel closed after exclusivity", 10*time.Second)
	if got := tab.jsStr(panelClosedExpr); got != panelClosedWant {
		t.Fatalf("panel after the exclusivity close = %q, want %q", got, panelClosedWant)
	}

	// ------------------------------ step 6 --------------------------------
	// The fixed LEFT sidebar expands on genuine hover in flow WITHOUT
	// unmounting the iframe: an expando marker on the frame node proves the
	// same DOM node survives, the frame shrinks beside the sidebar, and the
	// expanded sidebar matches the homepage sidebar's geometry/type exactly.
	tab.call(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';f.__keep='marker';return 'OK';})()`, "h-expando")
	docBefore := fake.docHits()
	// Reset keyboard/pointer state so the rail starts folded before hover.
	tab.js(blurActiveExpr)
	tab.parkPointerAway()
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-56)<0.5 && !!fr && Math.abs(fr.left-56)<=2;})()`, "assistant rail folded before hover", 5*time.Second)
	// Hover intent: a brief pass of the pointer over the rail must NOT start
	// the expansion — only a ~0.3 s rest expands it (pinned below).
	tab.hoverSelector("#sidebar", "h-rail-hover-pass")
	tab.settle(120 * time.Millisecond)
	if got := tab.jsStr(`String(Math.round(document.getElementById('sidebar').getBoundingClientRect().width))`); got != "56" {
		t.Fatalf("a brief pointer pass over the rail expanded the assistant sidebar to %s px, want 56 (hover-intent delay missing)", got)
	}
	tab.parkPointerAway()
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-56)<0.5`, "assistant rail folded after pointer pass", 5*time.Second)
	// Resting the pointer on the rail expands it into the full sidebar.
	tab.hoverSelector("#sidebar", "h-rail-hover")
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-260)<0.5 && !!fr && Math.abs(fr.left-260)<=2 && Math.abs(fr.width-1020)<=2;})()`, "assistant sidebar hover-expanded", 5*time.Second)
	// Let the width/margin transition settle before the geometry readback.
	tab.settle(600 * time.Millisecond)
	if got := tab.jsStr(assistantRailStateExpr); got != "assistant|fixed|visible|0|260|visible|text-shown|visible|nav-shown|row-active|visible|flex|gear-in-row|visible|gear-far-right|bd-hidden|false|false|null|260|1020|clean" {
		t.Fatalf("hover-expanded assistant sidebar = %q, want fixed left 260px sidebar matching the homepage sidebar, gear in active row far right, frame shrunk to 1020px, no backdrop, main live", got)
	}
	// The expanded sidebar must be EXACTLY the homepage sidebar's shell.
	if got := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var cs=getComputedStyle(sb);var w=document.querySelector('#sidebar .wordmark');var ws=getComputedStyle(w);var nav=document.querySelector('#sidebar-nav .nav-link');var ns=getComputedStyle(nav);var foot=document.querySelector('.sidebar-footer');return [cs.width,cs.paddingTop,cs.paddingRight,cs.paddingBottom,cs.paddingLeft,cs.backgroundColor,cs.borderRightWidth,ws.fontSize,ws.fontWeight,ns.fontSize,ns.paddingTop,getComputedStyle(foot).display].join('|');})()`); got != tab.jsStr(`window.__homeSidebarStyle || ''`) {
		t.Fatalf("expanded assistant sidebar style = %q, want the exact homepage sidebar style %q", got, tab.jsStr(`window.__homeSidebarStyle || ''`))
	}
	if got := tab.jsStr(`(function(){var f=document.getElementById('assistant-frame');return f?(f.__keep==='marker'?'marker-kept':'marker-lost'):'NOFRAME';})()`); got != "marker-kept" {
		t.Fatalf("hover-expanding the sidebar replaced the iframe (%q)", got)
	}
	if got := fake.docHits(); got != docBefore {
		t.Fatalf("hover-expanding the sidebar reloaded the iframe document (docHits %d -> %d)", docBefore, got)
	}
	tab.shot("h04-sidebar-expanded")

	// Moving the pointer away folds the sidebar back to the 56px rail.
	tab.parkPointerAway()
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-56)<0.5 && !!fr && Math.abs(fr.left-56)<=2 && Math.abs(fr.width-(window.innerWidth-56))<=2;})()`, "assistant sidebar hover-folded", 5*time.Second)
	tab.settle(600 * time.Millisecond)
	if got := tab.jsStr(assistantRailStateExpr); got != "assistant|fixed|visible|0|56|visible|text-hidden|visible|nav-hidden|row-active|hidden|none|gear-in-row|hidden|gear-hidden|bd-hidden|false|false|null|56|1224|clean" {
		t.Fatalf("hover-folded assistant sidebar = %q, want the 56px left rail again (home icon + active-row gear), live and no backdrop", got)
	}
	// The folded rail's Home door is the shared wordmark home icon: clicking
	// it navigates home and restores the normal panel shell — the iframe
	// gone, the row gear gone, no arrow/quick rail left behind.
	tab.call(`(function(){var a=document.querySelector('#sidebar .wordmark');if(!a)return 'NOBRAND';a.click();return 'OK';})()`, "h-sidebar-home")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&document.getElementById('sandbox-settings-button')===null&&!document.getElementById('assistant-frame');})()`, "normal shell restored", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost on the way home (%q)", got)
	}
	if got := tab.jsStr(`(function(){var s=getComputedStyle(document.getElementById('topbar'));return s.display==='none'?'display-none':'visible';})()`); got != "visible" {
		t.Fatalf("topbar not visible after leaving the assistant route (%q)", got)
	}
	// Leave the assistant window: settle, then back to the strict panel-only
	// policy — the frame is already removed/about:blank, so no late agent
	// request can hide behind the cleared origin.
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()
	tab.shot("h05-shell-restored")

	// ------------------------------ step 7 --------------------------------
	// The sandbox page's own Open assistant: same-tab hash nav, then exactly
	// ONE new framed document load.
	tab.waitExpr(`(function(){return !!all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('alpha')===0;});})()`, "dashboard alpha card", 20*time.Second)
	tab.call(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('alpha')===0;});if(!l)return 'NOCARD';l.click();return 'OK';})()`, "h-dash-to-alpha")
	tab.waitExpr(`location.hash === '#/s/`+alphaID+`'`, "sandbox page hash", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost entering the sandbox page (%q)", got)
	}
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');var o=document.querySelector('a.sb-open');return !!(n&&norm(n.textContent)==='alpha'&&o);})()`, "sandbox page ready", 30*time.Second)
	// The topbar heading is the sandbox's name, and the sidebar sandbox list
	// marks the ALPHA row active (any #/s/<id> subroute lights that
	// sandbox's row — shell.js setActiveNav; the beta row stays idle).
	if got := tab.jsStr(`(function(){var n=document.getElementById('context-title');return n?norm(n.textContent):'NOTITLE';})()`); got != "alpha" {
		t.Fatalf("sandbox page context title = %q, want alpha", got)
	}
	if got := tab.jsStr(sidebarRowsExpr()); got != "active/page;idle/null" {
		t.Fatalf("sandbox page sidebar rows = %q, want alpha active / beta idle", got)
	}
	sbOpenInfo := tab.jsStr(`(function(){var a=document.querySelector('a.sb-open');if(!a)return 'NOOPEN';return a.tagName+'|'+a.getAttribute('href')+'|'+String(a.getAttribute('target'))+'|'+norm(a.textContent);})()`)
	if sbOpenInfo != "A|#/s/"+alphaID+"/assistant|null|Open assistant" {
		t.Fatalf("sandbox page Open assistant = %q, want A|#/s/%s/assistant|null|Open assistant", sbOpenInfo, alphaID)
	}
	// Final confirmation M3: the panel is served over plain HTTP on the LAN
	// (not a secure context), where navigator.clipboard is undefined. Stub
	// that environment and prove the legacy execCommand fallback still
	// copies the Address value ("Address copied.").
	tab.call(`(function(){window.__clipboardSaved=navigator.clipboard;try{Object.defineProperty(navigator,'clipboard',{value:undefined,configurable:true});}catch(e){}window.__execCalls=[];window.__execSaved=document.execCommand;document.execCommand=function(cmd){window.__execCalls.push(cmd);return true;};return 'OK';})()`, "h-copy-fallback-stub")
	tab.call(`(function(){var c=all('.card.mgmt-card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='Address';});if(!c)return 'NOCARD';var b=matchEl(Array.from(c.querySelectorAll('button')),'Copy',false);if(!b)return 'NOBTN';if(b.disabled)return 'DISABLED';b.click();return 'OK';})()`, "h-copy-fallback-click")
	tab.waitExpr(`(function(){var c=all('.card.mgmt-card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='Address';});var l=c&&c.querySelector('.result-line');return !!(l&&norm(l.textContent)==='Address copied.');})()`, "address copy fallback result", 10*time.Second)
	if got := tab.jsStr(`(window.__execCalls||[]).join(',')`); got != "copy" {
		t.Fatalf("quick copy fallback = %q, want one execCommand('copy') call (M3)", got)
	}
	tab.call(`(function(){try{Object.defineProperty(navigator,'clipboard',{value:window.__clipboardSaved,configurable:true});}catch(e){}if(window.__execSaved)document.execCommand=window.__execSaved;return 'OK';})()`, "h-copy-fallback-restore")

	// Final confirmation M2: on a RUNNING box the Set-password modal says
	// the value installs at the next start and the box restarts briefly
	// (opened + cancelled only; no PATCH).
	tab.cardAction("Password", "Change", "h-alpha-password-open")
	tab.waitExpr(`!!document.querySelector('.modal')`, "running password modal open", 10*time.Second)
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var t=norm(m.textContent);return [t.indexOf('Set restarts the box briefly to install the value')!==-1?'restarts-briefly':'NO-RESTART',t.indexOf('installed at the next start')===-1?'no-next-start':'MISLEADING-NEXT-START'].join('|');})()`); got != "restarts-briefly|no-next-start" {
		t.Fatalf("running-box password modal copy = %q, want the single running-box disclosure (M2)", got)
	}
	tab.modalClick("Cancel", "h-alpha-password-cancel")
	tab.waitExpr(`!document.querySelector('.modal')`, "running password modal closed", 10*time.Second)
	tab.shot("h06-sandbox-page")

	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	docBefore = fake.docHits()
	tab.call(`jsClick('a.sb-open')`, "h-sb-open")
	tab.waitExpr(`location.hash === '#/s/`+alphaID+`/assistant'`, "assistant hash from sandbox page", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost entering the assistant from the sandbox page (%q)", got)
	}
	if got := pageTargetCount(t, tab.ctx); got != targetsBefore {
		t.Fatalf("top-level page target count = %d, want %d", got, targetsBefore)
	}
	if got := tab.jsStr(`String(document.getElementById('app').getAttribute('data-shell'))`); got != "assistant" {
		t.Fatalf(`data-shell after sandbox-page Open assistant = %q, want "assistant"`, got)
	}
	frameSrc := tab.jsStr(`(function(){var f=document.getElementById('assistant-frame');return f?f.getAttribute('src'):'NOFRAME';})()`)
	if frameSrc != agentOrigin+"/" {
		t.Fatalf("iframe src from the sandbox page = %q, want %q", frameSrc, agentOrigin+"/")
	}
	// Exactly one NEW document hit: poll for the increment, let any stray
	// second load land, then pin the count.
	deadline := time.Now().Add(30 * time.Second)
	for fake.docHits() < docBefore+1 {
		if time.Now().After(deadline) {
			tab.shot("FAILED-h-second-doc")
			t.Fatalf("the second assistant entry never hit the fake agent's document (docHits stayed %d)", docBefore)
		}
		time.Sleep(100 * time.Millisecond)
	}
	tab.settle(2 * time.Second)
	if got := fake.docHits(); got != docBefore+1 {
		t.Fatalf("iframe document hit count = %d, want exactly %d (one new framed document load)", got, docBefore+1)
	}
	tab.settle(2 * time.Second)
	tab.shot("h07-assistant-from-sandbox")
	// The sidebar marks the route's sandbox row active (the assistant
	// sub-route counts: any #/s/<id>… lights that sandbox's row).
	if got := tab.jsStr(sidebarRowsExpr()); got != "active/page;idle/null" {
		t.Fatalf("alpha assistant sidebar rows = %q, want alpha active / beta idle", got)
	}

	// Hover-expand the fixed left sidebar, then its Sandboxes nav link goes
	// home and restores the panel shell; back to the strict air-gap policy.
	tab.hoverSelector("#sidebar", "h-rail-hover-sb")
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-260)<0.5`, "assistant sidebar hover-expanded (sandbox page entry)", 5*time.Second)
	tab.call(`(function(){var a=document.querySelector('#sidebar-nav a[href="#/"]');if(!a)return 'NOLINK';a.click();return 'OK';})()`, "h-drawer-sandboxes-sb")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash 2", 20*time.Second)
	tab.parkPointerAway()
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&document.getElementById('sandbox-settings-button')===null&&!document.getElementById('assistant-frame');})()`, "normal shell restored 2", 20*time.Second)
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()

	// ------------------------------ step 8 --------------------------------
	// Stopped and missing assistant states — SYNTHETIC hash assignments (not
	// tab.navigate, which would reload and kill the sentinel).
	totalBefore := fake.total()
	tab.call(`(function(){location.hash='#/s/`+betaID+`/assistant';return 'OK';})()`, "h-beta-assistant")
	tab.wantText("This sandbox is not running. Start it to open the assistant.", "h-stopped-copy")
	stoppedBack := tab.jsStr(`(function(){var a=matchEl(all('a'),'Back to sandbox',false);if(!a)return 'NOLINK';return a.getAttribute('href')+'|'+norm(a.textContent);})()`)
	if stoppedBack != "#/s/"+betaID+"|Back to sandbox" {
		t.Fatalf("stopped assistant back link = %q, want #/s/%s|Back to sandbox", stoppedBack, betaID)
	}
	// Interim MIN-1/D-4: the stopped card carries the shared Start door
	// paired with that Back link — present and ENABLED on this stopped beta
	// route (no job in flight). NEVER clicked: a start job here would boot a
	// real VM the fake fixture never meant to run.
	if got := tab.jsStr(`(function(){var c=document.querySelector('.assistant-state-card');if(!c)return 'NOCARD';var b=matchEl(Array.from(c.querySelectorAll('button')),'Start',false);if(!b)return 'NOSTART';return b.disabled?'DISABLED':'ENABLED';})()`); got != "ENABLED" {
		t.Fatalf("stopped assistant card Start door = %q, want ENABLED (interim MIN-1; never click it)", got)
	}
	// m5 (Task 12): the stopped card NAMES the sandbox (the autohidden shell
	// has no sidebar — an operator with two boxes must know WHICH box is
	// stopped) and carries the status glyph from the inline sprite.
	if got := tab.jsStr(`(function(){var c=document.querySelector('.assistant-state-card');if(!c)return 'NOCARD';var n=c.querySelector('.assistant-state-name');var i=c.querySelector('.assistant-state-icon svg');return [n?norm(n.textContent):'NONAME',i?'has-icon':'NOICON'].join('|');})()`); got != "beta|has-icon" {
		t.Fatalf("stopped assistant card = %q, want beta|has-icon (the card names the sandbox + the status glyph)", got)
	}
	if got := tab.jsStr(`String(document.getElementById('assistant-frame')===null)`); got != "true" {
		t.Fatal("the stopped assistant route mounted an iframe")
	}
	if got := tab.jsStr(`(function(){var w=document.querySelector('#sidebar .wordmark');var i=w&&w.querySelector('.wordmark-home');var s=w?getComputedStyle(w):null;return [w?'has-wordmark':'NOWORDMARK',i?'has-home-icon':'NO-HOME-ICON',s&&s.display!=='none'&&w.getClientRects().length>0?'visible':'hidden'].join('|');})()`); got != "has-wordmark|has-home-icon|visible" {
		t.Fatalf("home-icon wordmark on the stopped assistant route = %q, want has-wordmark|has-home-icon|visible", got)
	}
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-56)<0.5`, "stopped assistant rail settled", 5*time.Second)
	if got := tab.jsStr(assistantRailStateExpr); got != "assistant|fixed|visible|0|56|visible|text-hidden|visible|nav-hidden|row-active|hidden|none|gear-in-row|hidden|gear-hidden|bd-hidden|false|false|null|noframe|nowidth|clean" {
		t.Fatalf("stopped assistant fixed left rail = %q, want fixed|56px left rail with home icon + beta row gear, no frame, clean", got)
	}
	time.Sleep(1500 * time.Millisecond) // let any stray request land
	if got := fake.total(); got != totalBefore {
		t.Fatalf("the stopped assistant route made %d fake-agent request(s), want 0", got-totalBefore)
	}
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost on the synthetic stopped hash (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.shot("h08-stopped-assistant")

	// The stopped route's rail still carries the gear (the sandbox RESOLVES —
	// only the frame is missing), the sidebar marks the BETA row active, and
	// the panel opens showing the honest Stopped status — no iframe anywhere.
	if got := tab.jsStr(sidebarRowsExpr()); got != "idle/null;active/page" {
		t.Fatalf("stopped beta assistant sidebar rows = %q, want beta active / alpha idle", got)
	}
	if got := tab.jsStr(`(function(){var g=document.getElementById('sandbox-settings-button');return g?String(g.getAttribute('aria-expanded')):'NOGEAR';})()`); got != "false" {
		t.Fatalf("gear on the stopped beta assistant route = %q, want present with aria-expanded=false", got)
	}
	tab.call(gearOpenExpr, "h-beta-gear-open")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "stopped panel open", 20*time.Second)
	if got := tab.jsStr(`(function(){var s=document.getElementById('sandbox-settings-panel');var n=s.querySelector('.sb-name');var st=s.querySelector('.sb-status');return [n?norm(n.textContent):'NONAME',st?norm(st.textContent):'NOSTATUS',String(document.getElementById('assistant-frame')===null)].join('|');})()`); got != "beta|Stopped|true" {
		t.Fatalf("stopped panel = %q, want beta|Stopped|true (no iframe anywhere)", got)
	}
	// M2 (Task 10): the embedded panel renders the SAME header band, so the
	// stopped box's panel carries its Start door too — enabled once the
	// detail DTO lands, never clicked (a VM-free scenario posts no lifecycle
	// verb). The enable is asynchronous (the first paint has no detail yet),
	// so WAIT for the ready state rather than racing the view's refresh.
	tab.waitExpr(`(function(){var s=document.getElementById('sandbox-settings-panel');var b=s&&s.querySelector('.sb-head button.sb-start');return !!(b&&b.className.indexOf('btn-primary')!==-1&&!b.disabled&&norm(b.textContent)==='Start');})()`, "stopped panel Start enabled", 20*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("h13-stopped-panel")

	// The Files card's Open link navigates to the sandbox's FILES page — a
	// read-only folder listing, no VM verb rides this click — and the route
	// change tears the panel down cleanly (no sheet, no inert, no leftover
	// dialog chrome anywhere).
	tab.cardAction("Files \u00b7 Activity & logs", "Open", "h-panel-files-open")
	tab.waitExpr(`location.hash === '#/s/`+betaID+`/files'`, "files hash from panel", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');return app.getAttribute('data-shell')==='panel';})()`, "files page shell", 20*time.Second)
	if got := tab.jsStr(`(function(){var s=document.getElementById('sandbox-settings-panel');return [s?'PANEL-STILL-THERE':'gone',String(document.getElementById('app').hasAttribute('inert')),String(document.querySelectorAll('.overlay-backdrop,.modal-backdrop').length)].join('|');})()`); got != "gone|false|0" {
		t.Fatalf("panel cleanup after the Files navigation = %q, want gone|false|0", got)
	}
	tab.settle(1500 * time.Millisecond)
	tab.shot("h14-files-from-panel")

	// Final confirmation M2: a Files delete-file dialog must NOT survive a
	// route change — the router's central cleanup is now the single owner
	// (the same cleanup the 401 swap calls). Open the dialog for the seeded
	// notes.txt (never click Delete), then navigate away via the existing
	// synthetic-hash step below and assert the modal is gone.
	tab.call(`(function(){var row=Array.from(document.querySelectorAll('.file-row')).find(function(r){return norm(r.textContent).indexOf('notes.txt')!==-1;});if(!row)return 'NOROW';var b=matchEl(Array.from(row.querySelectorAll('button')),'Delete',false);if(!b)return 'NOBTN';b.click();return 'OK';})()`, "h-files-delete-open")
	tab.waitExpr(`!!document.querySelector('.modal')`, "delete file modal open", 10*time.Second)
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var t=m.querySelector('.card-title');var acts=Array.from(m.querySelectorAll('.modal-actions button'));var cancel=matchEl(acts,'Cancel',false);var del=matchEl(acts,'Delete',false);if(!t||!cancel||!del)return 'MISSING';return [norm(t.textContent),m.classList.contains('card-red')?'red-paper':'NO-PAPER',String(cancel.className.indexOf('btn-cancel-neutral')!==-1)].join('|');})()`); got != "Delete file|red-paper|true" {
		t.Fatalf("Delete file modal = %q, want Delete file + red paper + neutral Cancel (M2)", got)
	}

	// Back to the stopped assistant route (synthetic hash — the sentinel
	// survives) and the panel REOPENS successfully: the route teardown
	// released everything the panel owned, including that delete dialog.
	tab.call(`(function(){location.hash='#/s/`+betaID+`/assistant';return 'OK';})()`, "h-beta-assistant-again")
	tab.wantText("This sandbox is not running. Start it to open the assistant.", "h-stopped-copy-again")
	if got := tab.jsStr(`(function(){return [document.querySelector('.modal-backdrop')?'MODAL-STILL-THERE':'modal-gone',String(document.getElementById('app').hasAttribute('inert'))].join('|');})()`); got != "modal-gone|false" {
		t.Fatalf("Files delete dialog after route change = %q, want modal-gone|false (central cleanup, M2)", got)
	}
	tab.call(gearOpenExpr, "h-beta-gear-reopen")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "stopped panel reopened", 20*time.Second)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "stopped panel closed", 10*time.Second)
	if got := tab.jsStr(`String(document.getElementById('app').hasAttribute('inert'))`); got != "false" {
		t.Fatalf("#app stayed inert after the stopped panel closed (%q)", got)
	}

	// Back to the stopped sandbox's page: normal panel shell, no rail gear.
	tab.call(`(function(){var a=matchEl(all('a'),'Back to sandbox',false);if(!a)return 'NOLINK';a.click();return 'OK';})()`, "h-stopped-back")
	tab.waitExpr(`location.hash === '#/s/`+betaID+`'`, "beta sandbox page", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&document.getElementById('sandbox-settings-button')===null;})()`, "normal shell after stopped back", 20*time.Second)

	// M2 (Task 10): the stopped sandbox page answers "how do I get it back?"
	// with a Start in the header band — enabled once the detail DTO lands.
	// NEVER clicked here: a VM-free scenario posts no lifecycle verb. The
	// enable is asynchronous, so WAIT for it rather than race the refresh.
	tab.waitExpr(`(function(){var b=document.querySelector('.sb-head button.sb-start');return !!(b&&b.className.indexOf('btn-primary')!==-1&&!b.disabled&&norm(b.textContent)==='Start');})()`, "stopped page Start enabled", 20*time.Second)

	// m8 (Task 10 review M-1): the Address card's URL carries .addr-url —
	// the card's CONTENT, so its computed color is the ink token, NOT the
	// muted footnote color of the other cards' descs (the CSS block alone
	// was a vacuous pin: deleting the wiring left every test green).
	if got := tab.jsStr(`(function(){var d=document.querySelector('.card-desc.addr-url');if(!d)return 'NOADDR';var other=null;var ds=document.querySelectorAll('.card-desc');for(var i=0;i<ds.length;i++){if(!ds[i].classList.contains('addr-url')&&ds[i].textContent.trim()!==''){other=ds[i];break;}}if(!other)return 'NOCOMPARE';return getComputedStyle(d).color===getComputedStyle(other).color?'SAME':'DIFF';})()`); got != "DIFF" {
		t.Fatalf("Address card URL = %q, want .addr-url ink differing from the muted .card-desc footnote color (m8/M-1)", got)
	}
	// Final confirmation m1: the stopped box's Address card warns that the
	// URL/Copy only works while the sandbox is running.
	if got := tab.jsStr(`(function(){var c=all('.card.mgmt-card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='Address';});return c&&norm(c.textContent).indexOf('Available while the sandbox is running.')!==-1?'hint':'NOHINT';})()`); got != "hint" {
		t.Fatalf("stopped Address card caveat = %q, want the while-running hint (m1)", got)
	}

	// Final confirmation M2: on a STOPPED box the Set-password modal must
	// disclose that Set starts the sandbox to install the password and
	// leaves it running (never "installed at the next start" there). Opened
	// and cancelled only — no PATCH, no start verb.
	tab.cardAction("Password", "Change", "h-beta-password-open")
	tab.waitExpr(`!!document.querySelector('.modal')`, "stopped password modal open", 10*time.Second)
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var t=norm(m.textContent);return [t.indexOf('Set starts the sandbox to install this password and leaves it running')!==-1?'starts-disclosed':'NO-START-COPY',t.indexOf('installed at the next start')===-1?'no-misleading-next-start':'MISLEADING-NEXT-START',t.indexOf('Nothing changes until Set.')!==-1?'generate-note':'NO-NOTE'].join('|');})()`); got != "starts-disclosed|no-misleading-next-start|generate-note" {
		t.Fatalf("stopped-box password modal copy = %q, want the honest single starts-the-sandbox disclosure (M2)", got)
	}
	tab.modalClick("Cancel", "h-beta-password-cancel")
	tab.waitExpr(`!document.querySelector('.modal')`, "stopped password modal closed", 10*time.Second)

	// M1 (Task 10): the Global instructions modal on a VM-free box — the
	// editable textarea is the modal's FIRST surface, the server-rendered
	// fixed notice collapses CLOSED below it behind the pinned summary, the
	// dialog is wide, Save is the filled commit and Reset-to-default the
	// quiet draft-clearing verb.
	tab.cardAction("Global instructions", "Manage", "h-beta-instructions-open")
	tab.wantText("The agent receives the fixed part below at every boot, followed by your text.", "h-beta-instructions-note")
	// Review M-5: the editor OWNS focus on open — openModal's first-control
	// selector (button, input, select, a[href]) skips the textarea and would
	// land on the quiet Reset button; input.focus() must override it.
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');var ta=m&&m.querySelector('textarea');return String(!!ta&&document.activeElement===ta);})()`); got != "true" {
		t.Fatalf("instructions modal focus = %q, want the textarea focused on open (the editor is the modal's first surface, M-5)", got)
	}
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var ta=m.querySelector('textarea');var d=m.querySelector('details.notice-details');if(!ta||!d)return 'NODETAILS';return (ta.compareDocumentPosition(d)&Node.DOCUMENT_POSITION_FOLLOWING)?'ORDER-OK':'ORDER-BAD';})()`); got != "ORDER-OK" {
		t.Fatalf("instructions modal DOM order = %q, want the textarea before the collapsed fixed notice (M1)", got)
	}
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var d=m.querySelector('details.notice-details');var s=d&&d.querySelector('summary');var acts=Array.from(m.querySelectorAll('.modal-actions button'));var save=matchEl(acts,'Save',false);var reset=matchEl(acts,'Reset to default',false);return [String(d.open),s?norm(s.textContent):'NOSUMMARY',save?save.className:'NOSAVE',reset?reset.className:'NORESET',String(m.className.indexOf('modal-wide')!==-1)].join('|');})()`); got != "false|What the agent always receives (fixed)|btn btn-primary|btn btn-quiet|true" {
		t.Fatalf("instructions modal structure = %q, want closed details + pinned summary + primary Save + quiet Reset + wide", got)
	}
	// Review I-3: the "Right now" status line is a real browser-asserted
	// sentence, read from the live SAVED settings — it names the standard
	// notice on this instructions-less fixture, and typing a draft must NOT
	// claim the agent already receives it.
	rightNow := func() string {
		return tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var n=Array.from(m.querySelectorAll('p.panel-note')).find(function(p){return norm(p.textContent).indexOf('Right now the agent receives')===0;});return n?norm(n.textContent):'NOLINE';})()`)
	}
	if got := rightNow(); got != "Right now the agent receives the standard notice." {
		t.Fatalf("instructions modal status line = %q, want the standard-notice sentence (review I-3)", got)
	}
	tab.call(`(function(){var m=document.querySelector('.modal');var ta=m.querySelector('textarea');ta.value='Keep answers short.';ta.dispatchEvent(new Event('input',{bubbles:true}));return 'OK';})()`, "h-beta-instructions-type")
	if got := rightNow(); got != "Right now the agent receives the standard notice." {
		t.Fatalf("instructions modal status line after typing = %q, want it to stay on the SAVED settings (never the draft)", got)
	}
	tab.modalClick("Cancel", "h-beta-instructions-cancel")

	// Review M-5: in the danger modals ONLY the commit verb is red — the
	// Delete modal's Cancel keeps the neutral outline instead of inheriting
	// .card-red .btn-outline (Cancel and Delete rendered identically, so the
	// destructive verb was ambiguous in the app's most dangerous dialog).
	// Opened + Cancelled like the gallery walk: NO lifecycle verb POSTed.
	tab.cardAction("Delete sandbox", "Delete", "h-beta-delete-open")
	tab.waitExpr(`!!document.querySelector('.modal')`, "delete modal open", 10*time.Second)
	// Coverage I-2 / minor 1: the folder question's two radios exist, default
	// to "Keep the folder", and carry the exact dangerous copy (never clicked).
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var rs=Array.from(m.querySelectorAll('input[type="radio"]'));if(rs.length!==2)return 'RADIOS:'+rs.length;var labels=rs.map(function(r){var l=r.closest('label');return l?norm(l.textContent):'';});return [String(rs[0].checked),String(rs[1].checked),labels[0]==='Keep the folder \u2014 its files stay on the server.'?'keep':'BAD1',labels[1]==='Delete the folder too \u2014 the files inside it are removed as well. This cannot be undone.'?'del':'BAD2'].join('|');})()`); got != "true|false|keep|del" {
		t.Fatalf("Delete modal folder question = %q, want two radios with Keep default-checked and the exact dangerous copy (I-2)", got)
	}
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var acts=Array.from(m.querySelectorAll('.modal-actions button'));var cancel=matchEl(acts,'Cancel',false);var del=matchEl(acts,'Delete',false);if(!cancel||!del)return 'NOBTNS';var cs=getComputedStyle(cancel);var ds=getComputedStyle(del);return [cs.borderColor===ds.borderColor?'SAME':'DIFF',String(cancel.className.indexOf('btn-cancel-neutral')!==-1)].join('|');})()`); got != "DIFF|true" {
		t.Fatalf("Delete modal Cancel vs commit = %q, want a neutral Cancel differing from the red Delete commit and carrying btn-cancel-neutral (M-5)", got)
	}
	tab.modalClick("Cancel", "h-beta-delete-cancel")
	tab.waitExpr(`!document.querySelector('.modal')`, "delete modal closed", 10*time.Second)

	// Coverage I-2: the Reset-to-clean-state confirmation (changed in this
	// branch: neutral Cancel, danger-outline Reset, backup-first checkbox)
	// opened and cancelled in the real browser — NO reset verb POSTed.
	tab.cardAction("Reset to clean state", "Reset", "h-beta-reset-open")
	tab.waitExpr(`!!document.querySelector('.modal')`, "reset modal open", 10*time.Second)
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var t=m.querySelector('.card-title');var d=m.querySelector('.card-desc');var chk=m.querySelector('input[type="checkbox"]');var lbl=chk&&chk.closest('label');var acts=Array.from(m.querySelectorAll('.modal-actions button'));var cancel=matchEl(acts,'Cancel',false);var reset=matchEl(acts,'Reset',false);if(!t||!d||!chk||!cancel||!reset)return 'MISSING';var cs=getComputedStyle(cancel);var rs=getComputedStyle(reset);return [norm(t.textContent),norm(d.textContent),String(chk.checked),lbl?norm(lbl.textContent):'NOLABEL',m.className.indexOf('card-red')!==-1?'red-paper':'NO-PAPER',String(cs.borderColor!==rs.borderColor),String(cancel.className.indexOf('btn-cancel-neutral')!==-1),reset.className.indexOf('btn-danger-outline')!==-1?'danger-commit':'BAD-COMMIT'].join('|');})()`); got != "Reset to clean state|Your folder stays. The sandbox's working state starts over.|true|Back up the assistant's home first|red-paper|true|true|danger-commit" {
		t.Fatalf("Reset modal = %q, want the pinned copy + checked backup + neutral Cancel vs danger Reset commit (I-2)", got)
	}
	tab.modalClick("Cancel", "h-beta-reset-cancel")
	tab.waitExpr(`!document.querySelector('.modal')`, "reset modal closed", 10*time.Second)

	// Security-phase-a (Task 10): a modal opened over the sandbox page must
	// NOT survive route teardown — the view's cleanup closes the modal
	// registry (closeAllModals({restoreFocus:false})), so no dialog floats
	// over the dashboard after the navigation.
	tab.cardAction("Global instructions", "Manage", "h-beta-instructions-reopen")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "instructions modal open for teardown", 10*time.Second)
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-beta-teardown-nav")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "modal gone after route change", 10*time.Second)
	if got := tab.jsStr(`String(document.getElementById('app').hasAttribute('inert'))`); got != "false" {
		t.Fatalf("#app stayed inert after the modal-teardown navigation (%q)", got)
	}

	// Missing sandbox: the honest card with the link back to the dashboard.
	tab.call(`(function(){location.hash='#/s/does-not-exist/assistant';return 'OK';})()`, "h-missing-assistant")
	tab.wantText("That sandbox was not found.", "h-missing-copy")
	// m5 (Task 12): a MISSING sandbox does not resolve — the card shows no
	// name line (nothing to name) and keeps the honest sentence; the
	// warning glyph still rides.
	if got := tab.jsStr(`(function(){var c=document.querySelector('.assistant-state-card');if(!c)return 'NOCARD';return [String(c.querySelectorAll('.assistant-state-name').length),c.querySelector('.assistant-state-icon svg')?'has-icon':'NOICON'].join('|');})()`); got != "0|has-icon" {
		t.Fatalf("missing assistant card = %q, want 0|has-icon (no name line, glyph present)", got)
	}
	missingBack := tab.jsStr(`(function(){var a=matchEl(all('a'),'Back to sandboxes',false);if(!a)return 'NOLINK';return a.getAttribute('href')+'|'+norm(a.textContent);})()`)
	if missingBack != "#/|Back to sandboxes" {
		t.Fatalf("missing assistant back link = %q, want #/|Back to sandboxes", missingBack)
	}
	if got := tab.jsStr(`String(document.getElementById('assistant-frame')===null)`); got != "true" {
		t.Fatal("the missing assistant route mounted an iframe")
	}
	// Design §6 / coverage minor 4: a missing sandbox does not resolve — the
	// rail carries NO gear (there is no sandbox to configure).
	if got := tab.jsStr(`String(document.getElementById('sandbox-settings-button')===null)`); got != "true" {
		t.Fatalf("missing assistant route gear = %q, want absent (the sandbox does not resolve)", got)
	}
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost on the synthetic missing hash (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.shot("h09-missing-assistant")
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-back-dashboard")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash 3", 20*time.Second)

	// The topbar's contextual heading on the server route: "System
	// Settings". The sandbox-name and "Sandboxes" titles are pinned where
	// those routes are visited (steps 1 and 7); this visit is read-only —
	// every request it makes stays panel-origin, so the strict air-gap policy
	// holds — and the synthetic hash assignment keeps the no-reload sentinel
	// alive like step 8.
	tab.call(`(function(){location.hash='#/server';return 'OK';})()`, "h-server-route")
	tab.waitExpr(`(function(){var n=document.getElementById('context-title');return !!(n&&norm(n.textContent)==='System Settings');})()`, "system settings context title", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost entering the server route (%q)", got)
	}
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-server-back")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash from server", 20*time.Second)

	// ------------------------------ step 9 --------------------------------
	// Phone fit (Phase A): at a 390px viewport the settings panel goes
	// near-fullscreen over the assistant — the sheet stays inside the
	// viewport, nothing overflows horizontally, and the BODY scrolls
	// internally while the title bar pins. The agent origin rides ONLY this
	// framed window (set before entry, cleared after leaving; the strict
	// policy is re-checked below).
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	tab.call(`(function(){location.hash='#/s/`+alphaID+`/assistant';return 'OK';})()`, "h-phone-assistant")
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "phone assistant frame loaded", 30*time.Second)
	tab.setViewport(390, 844)
	// The phone assistant chrome: a full-width 48px TOP strip at the top edge
	// (wordmark WITH text, menu hint, gear hidden until the sheet opens), and
	// the framed agent full-width BELOW it — its bottom pinned to the viewport
	// bottom so it can never hide behind browser chrome (the send-button bug).
	// The aria opener rides the viewport-change sync, which is an async task:
	// the settle waits for geometry AND the attribute together so the pin
	// never races the resize task under load.
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');var fr=f&&f.getBoundingClientRect();var sb=document.getElementById('sidebar').getBoundingClientRect();var wm=document.querySelector('#sidebar .wordmark');return !!(fr&&Math.abs(fr.width-window.innerWidth)<=2&&Math.abs(fr.top-48)<=2&&Math.abs(fr.bottom-window.innerHeight)<=2&&Math.abs(sb.top)<1&&Math.abs(sb.height-48)<=1&&Math.abs(sb.width-window.innerWidth)<=2&&wm&&wm.getAttribute('aria-controls')==='sidebar');})()`, "phone assistant strip settled", 10*time.Second)
	if got := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var r=sb.getBoundingClientRect();var text=document.querySelector('#sidebar .wordmark-text');var hint=document.querySelector('.sidebar-strip-hint');var gear=document.getElementById('sandbox-settings-button');var gearState=gear&&gear.getClientRects().length===0?'gear-hidden':'gear-visible';var se=document.scrollingElement;var wm=document.querySelector('#sidebar .wordmark');return [String(Math.round(r.width)),String(Math.round(r.height)),String(Math.round(r.top)),String(window.innerWidth),String(se.scrollWidth),gearState,text&&text.getClientRects().length>0?'text-shown':'text-hidden',hint&&hint.getClientRects().length>0?'hint-shown':'hint-hidden',wm?wm.getAttribute('aria-controls')||'no-ctl':'NOHOME'].join('|');})()`); got != "390|48|0|390|390|gear-hidden|text-shown|hint-shown|sidebar" {
		t.Fatalf("phone assistant strip = %q, want 390|48|0|390|390|gear-hidden|text-shown|hint-shown|sidebar (full-width 48px top strip, wordmark text + menu hint visible, gear hidden, opener aria-controls, no overflow)", got)
	}
	// Let the stage settle at its phone geometry before measuring (a resize
	// must snap, never slide, but the wait keeps the pin honest either way).
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');var r=f&&f.getBoundingClientRect();return !!(r&&Math.abs(r.left)<=1&&Math.abs(r.width-window.innerWidth)<=2);})()`, "phone assistant frame settled", 5*time.Second)
	if got := tab.jsStr(`(function(){var f=document.getElementById('assistant-frame').getBoundingClientRect();return [String(Math.round(f.left)),String(Math.round(f.width)),String(Math.round(f.bottom)),String(window.innerHeight)].join('|');})()`); got != "0|390|844|844" {
		t.Fatalf("phone assistant frame = %q, want 0|390|844|844 (full width, bottom at the viewport bottom — nothing hides behind browser chrome)", got)
	}
	tab.shot("h15a-assistant-phone-strip")
	// Phones have no hover: moving the pointer over the strip must not expand
	// or squeeze the frame; tapping ANYWHERE on it — the empty area included,
	// not only the wordmark — opens the navigation as a top sheet.
	tab.js(blurActiveExpr)
	tab.parkPointerAway()
	tab.hoverSelector("#sidebar", "h-phone-hover-noop")
	tab.settle(500 * time.Millisecond)
	if got := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');return [String(Math.round(sb.getBoundingClientRect().width)),String(document.getElementById('app').classList.contains('drawer-open'))].join('|');})()`); got != "390|false" {
		t.Fatalf("phone hover must not expand the assistant strip = %q, want 390|false (hover expansion is desktop-only)", got)
	}
	tab.parkPointerAway()
	// A tap on the strip's EMPTY right edge (the hint's neighbourhood, not a
	// link) must open the sheet — the wordmark alone was too small a door.
	tab.call(`(function(){var sb=document.getElementById('sidebar');if(!sb)return 'NOSB';sb.dispatchEvent(new MouseEvent('click',{bubbles:true,cancelable:true}));return 'OK';})()`, "h-phone-strip-tap-empty")
	tab.waitExpr(`document.getElementById('app').classList.contains('drawer-open') && document.getElementById('sidebar').classList.contains('drawer-open')`, "phone assistant sheet open", 5*time.Second)
	tab.waitExpr(`(function(){var r=document.getElementById('sidebar').getBoundingClientRect();return r.width>=window.innerWidth-1&&r.top<=1&&r.height<=window.innerHeight*0.86+1;})()`, "phone assistant sheet geometry", 5*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.shot("h15b-assistant-phone-sheet")
	if got := tab.jsStr(assistantRailStateExpr); got != "assistant|fixed|visible|0|390|visible|text-shown|visible|nav-shown|row-active|visible|flex|gear-in-row|visible|gear-far-right|bd-visible|true|false|null|0|390|clean" {
		t.Fatalf("phone assistant top sheet = %q, want full-width top sheet over the untouched full-width frame, main inert, gear in active row far right", got)
	}
	if got := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var g=document.getElementById('sandbox-settings-button');var item=sb.querySelector('#sidebar-sandboxes .sidebar-sandbox-item.is-active');var gr=g?g.getBoundingClientRect():null;var ir=item?item.getBoundingClientRect():null;var x=document.getElementById('sidebar-close');return [String(document.scrollingElement.scrollWidth),gr?String(Math.round(gr.width)):'NOGEAR',gr?String(Math.round(gr.height)):'NOGEAR',ir&&gr&&Math.abs(gr.right-(ir.right-6))<=2?'aligned':'misaligned',x&&getComputedStyle(x).display!=='none'&&x.getClientRects().length>0?'x-visible':'x-hidden'].join('|');})()`); got != "390|44|44|aligned|x-visible" {
		t.Fatalf("phone top sheet details = %q, want 390|44|44|aligned|x-visible (no overflow, 44px far-right gear, visible close X)", got)
	}
	// The wordmark is the opener's accessible name while phones+assistant:
	// focus it and Enter opens the sheet (keyboard parity with the tap).
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "phone assistant sheet closed via Escape", 5*time.Second)
	tab.call(`(function(){var w=document.querySelector('#sidebar .wordmark');if(!w)return 'NOBRAND';w.focus();return 'OK';})()`, "h-phone-wordmark-focus")
	tab.call(`(function(){var w=document.querySelector('#sidebar .wordmark');if(!w)return 'NOBRAND';var ev=new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true});w.dispatchEvent(ev);if(!w.defaultPrevented){w.click();}return 'OK';})()`, "h-phone-wordmark-enter")
	tab.waitExpr(`document.getElementById('app').classList.contains('drawer-open')`, "phone assistant sheet open via wordmark", 5*time.Second)
	// The expanded sidebar shows the gear; open the settings panel from it.
	tab.call(gearOpenExpr, "h-phone-gear-open")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "phone panel open", 20*time.Second)
	fit := tab.jsStr(`(function(){var s=document.getElementById('sandbox-settings-panel');var r=s.getBoundingClientRect();var se=document.scrollingElement;return [String(Math.round(r.left)),String(Math.round(r.top)),String(Math.round(r.right)),String(Math.round(r.bottom)),String(window.innerWidth),String(window.innerHeight),String(se.scrollWidth)].join('|');})()`)
	fitFields := strings.Split(fit, "|")
	if len(fitFields) != 7 {
		t.Fatalf("unexpected panel fit shape: %q", fit)
	}
	pLeft, _ := strconv.Atoi(fitFields[0])
	pTop, _ := strconv.Atoi(fitFields[1])
	pRight, _ := strconv.Atoi(fitFields[2])
	pBottom, _ := strconv.Atoi(fitFields[3])
	vW, _ := strconv.Atoi(fitFields[4])
	vH, _ := strconv.Atoi(fitFields[5])
	scrollW, _ := strconv.Atoi(fitFields[6])
	if pLeft < 0 || pTop < 0 || pRight > vW+1 || pBottom > vH+1 {
		t.Fatalf("phone panel rect (left %d, top %d)-(right %d, bottom %d) does not fit the %dx%d viewport", pLeft, pTop, pRight, pBottom, vW, vH)
	}
	if scrollW > vW {
		t.Fatalf("phone viewport overflows horizontally: scrollWidth %d > innerWidth %d with the panel open", scrollW, vW)
	}
	// The body scrolls internally (the bar pins): overflow-y auto AND the
	// scroll actually moves.
	if got := tab.jsStr(`(function(){var b=document.querySelector('#sandbox-settings-panel .sandbox-panel-body');var s=getComputedStyle(b);return [s.overflowY,String(b.scrollHeight>b.clientHeight)].join('|');})()`); got != "auto|true" {
		t.Fatalf("phone panel body scroll contract = %q, want auto|true (the body scrolls internally)", got)
	}
	if got := tab.jsStr(`(function(){var b=document.querySelector('#sandbox-settings-panel .sandbox-panel-body');b.scrollTop=60;var moved=b.scrollTop>0;b.scrollTop=0;return String(moved);})()`); got != "true" {
		t.Fatal("the phone panel body did not scroll")
	}
	// Self-eval round 1 (Minor-1): the Password card's three verbs ride in ONE
	// .card-actions group, flush to the card's content right edge — no loose
	// button sibling that a phone row would strand as a lone left-aligned
	// orphan under the icon column (shots 90/96; same family on the server
	// page's model card, shot 91). Regression pin for the wrap-as-a-group fix.
	if got := tab.jsStr(`(function(){var c=all('.card.mgmt-card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='Password';});if(!c)return 'NOCARD';var loose=Array.from(c.children).filter(function(x){return x.tagName==='BUTTON'||x.tagName==='A';});if(loose.length)return 'LOOSE-VERBS:'+loose.length;var g=c.querySelector('.card-actions');if(!g)return 'NOGROUP';var n=g.querySelectorAll('button,a').length;if(n!==3)return 'GROUP-CHILDREN:'+n;var cr=c.getBoundingClientRect();var gr=g.getBoundingClientRect();var padR=parseFloat(getComputedStyle(c).paddingRight)||0;var off=Math.round((cr.right-padR)-gr.right);if(Math.abs(off)>2)return 'NOT-FLUSH-RIGHT:'+off;return 'OK';})()`); got != "OK" {
		t.Fatalf("phone Password card action group contract = %q, want OK (three verbs in one flush-right group)", got)
	}
	tab.settle(1500 * time.Millisecond)
	// Coverage I-1: the 44px phone touch floor on the settings panel — every
	// visible button/link inside the sheet plus the gear meets the floor
	// (the pinned CSS rules plus a real computed-rect assertion; measured
	// after the sheet's entrance animation settles).
	if got := tab.jsStr(`(function(){var bad=[];var s=document.getElementById('sandbox-settings-panel');Array.from(s.querySelectorAll('button, a.btn')).forEach(function(b){if(b.getClientRects().length===0)return;var r=b.getBoundingClientRect();if(r.height<44-0.5||r.width<44-0.5)bad.push(norm(b.textContent)+':'+Math.round(r.width)+'x'+Math.round(r.height));});return bad.length?bad.join(','):'OK';})()`); got != "OK" {
		t.Fatalf("phone panel touch targets below 44px: %s (coverage I-1)", got)
	}
	tab.shot("h15-phone-panel")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "phone panel closed", 10*time.Second)
	// Closing the panel folded the phone sheet; the strip is back (full width,
	// 48px tall).
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open') && Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-window.innerWidth)<=2 && Math.abs(document.getElementById('sidebar').getBoundingClientRect().height-48)<=1`, "phone assistant strip settled after panel", 5*time.Second)
	// Mobile drawer close paths: the visible X, the backdrop, and Escape each
	// close it and restore focus to the home-icon wordmark.
	const focusClickHomeExpr = `(function(){var w=document.querySelector('#sidebar .wordmark');if(!w)return 'NOBRAND';w.focus();w.click();return 'OK';})()`
	tab.call(focusClickHomeExpr, "h-phone-drawer-reopen-x")
	tab.waitExpr(`document.getElementById('app').classList.contains('drawer-open')`, "phone assistant drawer open for X", 5*time.Second)
	tab.call(`jsClick('#sidebar-close')`, "h-phone-drawer-close-x")
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "phone assistant drawer closed via X", 5*time.Second)
	if got := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var bd=document.getElementById('home-drawer-backdrop');var main=document.querySelector('.app-main');var ae=document.activeElement;return [String(Math.round(sb.getBoundingClientRect().width)),bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',String(main.hasAttribute('inert')),ae&&ae.classList&&ae.classList.contains('wordmark')?'wordmark':(ae?(ae.id||ae.tagName):'NOACTIVE')].join('|');})()`); got != "390|bd-hidden|false|wordmark" {
		t.Fatalf("phone assistant strip after X close = %q, want 390|bd-hidden|false|wordmark (full-width strip, backdrop hidden, main live, focus back on the opener)", got)
	}
	tab.call(focusClickHomeExpr, "h-phone-drawer-reopen-backdrop")
	tab.waitExpr(`document.getElementById('app').classList.contains('drawer-open')`, "phone assistant drawer open for backdrop", 5*time.Second)
	tab.call(`(function(){var b=document.getElementById('home-drawer-backdrop');if(!b)return 'NOBACKDROP';b.click();return 'OK';})()`, "h-phone-drawer-close-backdrop")
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "phone assistant drawer closed via backdrop", 5*time.Second)
	tab.call(focusClickHomeExpr, "h-phone-drawer-reopen-escape")
	tab.waitExpr(`document.getElementById('app').classList.contains('drawer-open')`, "phone assistant drawer open for Escape", 5*time.Second)
	tab.call(escapeKeyExpr, "h-phone-drawer-close-escape")
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "phone assistant drawer closed via Escape", 5*time.Second)
	tab.setViewport(1280, 800)
	// Leave the framed window, settle any strays, then back to the strict
	// panel-only policy.
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-phone-leave")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash from phone assistant", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost on the phone assistant window (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()
	tab.checkNoDialogs()

	// Coverage I-1: the 44px phone touch floor on the DASHBOARD + shell rows.
	// Measured on the dashboard at 390x844 with the drawer open — the
	// autohidden assistant shell has no topbar or dashboard cards, so this
	// block must run HERE (after leaving the framed window, strict policy
	// restored). Every expected selector must MATCH at least one element
	// (no silent zero-match skips) and every matched target clears 44px.
	tab.setViewport(390, 844)
	tab.waitExpr(`all('.dash-name').length >= 2 && getComputedStyle(document.getElementById('sidebar-toggle')).display !== 'none'`, "phone dashboard controls", 10*time.Second)
	tab.call(`jsClick('#sidebar-toggle')`, "h-phone-drawer-open")
	tab.waitExpr(`document.getElementById('sidebar').classList.contains('drawer-open')`, "phone drawer open for targets", 10*time.Second)
	if got := tab.jsStr(`(function(){var groups=['#new-sandbox','#sidebar-toggle','.command-trigger','.dash-name','.nav-link','.sidebar-sandbox-link'];var bad=[];var seen=0;groups.forEach(function(sel){var els=document.querySelectorAll(sel);if(els.length===0){bad.push('MISSING:'+sel);return;}Array.from(els).forEach(function(el){var r=el.getBoundingClientRect();if(r.width===0&&r.height===0){bad.push('ZERO:'+sel);return;}seen++;var needW=(el.id==='sidebar-toggle'||el.classList.contains('command-trigger'));if(r.height<44-0.5||(needW&&r.width<44-0.5))bad.push((el.id||el.className.split(' ')[0])+':'+Math.round(r.width)+'x'+Math.round(r.height));});});return bad.length?bad.join(','):('OK:'+seen);})()`); !strings.HasPrefix(got, "OK:") {
		t.Fatalf("phone shell/dashboard touch targets = %q, want OK:<count> with every expected selector matched and >= 44px (coverage I-1)", got)
	}
	tab.call(`jsClick('#sidebar-close')`, "h-phone-drawer-close")
	tab.waitExpr(`!document.getElementById('sidebar').classList.contains('drawer-open')`, "phone drawer closed after targets", 10*time.Second)

	// Final confirmation M4: files folder rows + breadcrumbs join the 44px
	// phone touch floor. Drive the real Files page at 390px (read-only
	// listing; entering the folder is view state, no verb): the folder
	// .name-btn and root .crumb a at the root, then the .crumb-btn + .crumb a
	// inside the folder.
	tab.call(`(function(){location.hash='#/s/`+betaID+`/files';return 'OK';})()`, "h-phone-files")
	tab.waitExpr(`!!document.querySelector('.file-row .name-btn')`, "phone files folder row", 20*time.Second)
	if got := tab.jsStr(`(function(){var bad=[];var els=[document.querySelector('.file-row .name-btn'),document.querySelector('.crumb a')];els.forEach(function(el,i){if(!el){bad.push('MISSING:'+i);return;}var r=el.getBoundingClientRect();if(r.height<44-0.5)bad.push((i===0?'name-btn':'crumb-a')+':'+Math.round(r.height));});return bad.length?bad.join(','):'OK';})()`); got != "OK" {
		t.Fatalf("phone files root targets = %q, want OK (folder name-btn and breadcrumb link >= 44px, M4)", got)
	}
	tab.call(`jsClick('.file-row .name-btn')`, "h-phone-files-open-docs")
	tab.waitExpr(`!!document.querySelector('.crumb-btn')`, "phone files breadcrumb button", 20*time.Second)
	if got := tab.jsStr(`(function(){var bad=[];var els=[document.querySelector('.crumb-btn'),document.querySelector('.crumb a')];els.forEach(function(el,i){if(!el){bad.push('MISSING:'+i);return;}var r=el.getBoundingClientRect();if(r.height<44-0.5)bad.push((i===0?'crumb-btn':'crumb-a')+':'+Math.round(r.height));});return bad.length?bad.join(','):'OK';})()`); got != "OK" {
		t.Fatalf("phone files breadcrumb targets = %q, want OK (crumb button and link >= 44px, M4)", got)
	}
	tab.settle(600 * time.Millisecond)
	tab.shot("h15b-phone-files")
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-phone-files-back")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash after phone files", 20*time.Second)
	tab.setViewport(1280, 800)

	// ------------------------------ step 10 -------------------------------
	// The real daemon gate, driven from Go outside the iframe.
	agentWeb := agentOrigin
	docBeforeGate := fake.docHits()

	// (a) Cookie-less GET: 401 at the session gate, BEFORE any upstream dial.
	anonClient := &http.Client{Timeout: 15 * time.Second}
	respA, err := anonClient.Get(agentWeb + "/")
	if err != nil {
		t.Fatalf("cookie-less GET %s: %v", agentWeb, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(respA.Body, 1<<16))
	respA.Body.Close()
	if respA.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie-less GET %s = %d, want 401", agentWeb, respA.StatusCode)
	}
	if got := fake.docHits(); got != docBeforeGate {
		t.Fatalf("cookie-less 401 dialed upstream (docHits %d -> %d)", docBeforeGate, got)
	}

	// (b) A freshly signed-in Go session (its own cookie jar).
	jar, _ := cookiejar.New(nil)
	goClient := &http.Client{
		Jar:     jar,
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // never follow: the gate's redirects are part of the contract
		},
	}
	sessionBody, _ := json.Marshal(map[string]string{"passphrase": assistantPass})
	sessReq, _ := http.NewRequest(http.MethodPost, fix.baseURL+"/api/session", strings.NewReader(string(sessionBody)))
	sessReq.Header.Set("Content-Type", "application/json")
	sessReq.Header.Set("X-Requested-With", "fetch") // the global CSRF middleware runs before the session exemption
	sessResp, err := goClient.Do(sessReq)
	if err != nil {
		t.Fatalf("go-side sign-in: %v", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(sessResp.Body, 1<<16))
	sessResp.Body.Close()
	if sessResp.StatusCode != http.StatusOK {
		t.Fatalf("go-side sign-in = %d, want 200", sessResp.StatusCode)
	}

	// (c) POST /api/mutate WITH the session but WITHOUT CSRF proof: 403 at
	// the CSRF gate, before any upstream dial.
	mutBeforeGate := fake.mutationHits()
	mutBody, _ := json.Marshal(map[string]string{"change": "go-client"})
	mutReq, _ := http.NewRequest(http.MethodPost, agentWeb+"/api/mutate", strings.NewReader(string(mutBody)))
	mutReq.Header.Set("Content-Type", "application/json")
	// Deliberately NO Origin and NO Sec-Fetch-Site: sameOriginProof requires
	// both, so this must be refused before the fake agent is ever dialed.
	mutResp, err := goClient.Do(mutReq)
	if err != nil {
		t.Fatalf("go-side no-CSRF POST: %v", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(mutResp.Body, 1<<16))
	mutResp.Body.Close()
	if mutResp.StatusCode != http.StatusForbidden {
		t.Fatalf("no-CSRF POST %s/api/mutate = %d, want 403", agentWeb, mutResp.StatusCode)
	}
	if got := fake.mutationHits(); got != mutBeforeGate {
		t.Fatalf("403 no-CSRF POST dialed upstream (mutationHits %d -> %d)", mutBeforeGate, got)
	}

	// (d) The SAME POST with the full same-origin proof: 200, and the fake
	// agent sees the mutation exactly once (with the proxy's injected auth).
	proofReq, _ := http.NewRequest(http.MethodPost, agentWeb+"/api/mutate", strings.NewReader(string(mutBody)))
	proofReq.Header.Set("Content-Type", "application/json")
	proofReq.Header.Set("Sec-Fetch-Site", "same-origin")
	proofReq.Header.Set("Origin", agentWeb)
	proofResp, err := goClient.Do(proofReq)
	if err != nil {
		t.Fatalf("go-side proven POST: %v", err)
	}
	proofBody, _ := io.ReadAll(io.LimitReader(proofResp.Body, 1<<16))
	proofResp.Body.Close()
	if proofResp.StatusCode != http.StatusOK {
		t.Fatalf("proven POST %s/api/mutate = %d, want 200 (body %s)", agentWeb, proofResp.StatusCode, proofBody)
	}
	if got := fake.mutationHits(); got != mutBeforeGate+1 {
		t.Fatalf("proven POST mutationHits = %d, want exactly %d", got, mutBeforeGate+1)
	}

	// (e) GET the framed document WITH the session: 200, the fake index
	// marker, and a sanitized response — no Set-Cookie, no WWW-Authenticate,
	// no upstream secret in the body.
	docReq, _ := http.NewRequest(http.MethodGet, agentWeb+"/", nil)
	docResp, err := goClient.Do(docReq)
	if err != nil {
		t.Fatalf("go-side session GET: %v", err)
	}
	docBody, _ := io.ReadAll(io.LimitReader(docResp.Body, 1<<16))
	docResp.Body.Close()
	if docResp.StatusCode != http.StatusOK {
		t.Fatalf("session GET %s = %d, want 200", agentWeb, docResp.StatusCode)
	}
	if !strings.Contains(string(docBody), `id="agent-root"`) {
		t.Fatalf("session GET body lacks the fake index marker: %s", snippet(string(docBody), 200))
	}
	if v := docResp.Header.Get("Set-Cookie"); v != "" {
		t.Fatalf("session GET response carried Set-Cookie %q — the proxy must strip upstream cookies", v)
	}
	if v := docResp.Header.Get("WWW-Authenticate"); v != "" {
		t.Fatalf("session GET response carried WWW-Authenticate %q — a challenge must never reach the client", v)
	}
	for _, banned := range []string{leakedCookieValue, fakeAgentPassword} {
		if strings.Contains(string(docBody), banned) {
			t.Fatalf("session GET body leaked %q", banned)
		}
	}
	if got := fake.docHits(); got != docBeforeGate+1 {
		t.Fatalf("session GET docHits = %d, want %d (the cookie-less 401 must not dial, the session GET must)", got, docBeforeGate+1)
	}

	// ------------------------------ step 11 -------------------------------
	// Final strict air-gap (the agent origin was cleared when the last
	// assistant route was left) and the dialog tripwire.
	tab.checkAirGap()
	tab.checkNoDialogs()
	tab.shot("h16-final")
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
