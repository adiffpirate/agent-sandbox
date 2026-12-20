// homebase_assistant_test.go — TestHomebaseAssistant (Task 4.2): the
// VM-free end-to-end scenario for the Homebase assistant route. It seeds a
// running (alpha) and a stopped (beta) sandbox through the pre-daemon hook,
// fronts alpha's AgentVM with a recording fake agent, and drives the whole
// #/s/<id>/assistant story through the real panel in a real browser:
//
//  1. fixture + fake agent + sign-in; dashboard shows alpha Running / beta Stopped
//  2. same-tab hash nav from the dashboard's Open assistant (no reload, no new tab)
//  3. shell autohide + the exact iframe contract (src/title/sandbox/referrerpolicy/full-bleed)
//  4. the proxied agent round trip: injected Basic auth, stripped Cookie,
//     no X-Forwarded-*/Proxy-Auth, same-origin POST proof, SSE, upstream
//     framing bait neutralized, upstream Set-Cookie stripped from the panel
//  5. the pill drawer WITHOUT unmounting the iframe (expando marker),
//     Escape focus restore, backdrop close, nav-link close
//  6. the sandbox page's Open assistant + exactly one new document hit
//  7. honest stopped / missing assistant states (synthetic hash, no reload)
//  8. the real daemon gate outside the iframe (401 cookie-less, 403 no-CSRF,
//     200 with session + same-origin proof, sanitized 200 document)
//  9. final strict air-gap + dialog tripwire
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
	"strconv"
	"strings"
	"testing"
	"time"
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
	// / setSidebarContext, wired at app.js renderRoute): the topbar heading
	// is "Sandboxes", and the sidebar "Current sandbox" slot is hidden and
	// empty — there is no current sandbox outside a sandbox route.
	tab.waitExpr(`(function(){var n=document.getElementById('context-title');return !!(n&&norm(n.textContent)==='Sandboxes');})()`, "dashboard context title", 20*time.Second)
	if got := tab.jsStr(`(function(){var n=document.getElementById('sidebar-context');return n?(n.hidden&&n.children.length===0?'hidden-empty':'SHOWN'):'NOSLOT';})()`); got != "hidden-empty" {
		t.Fatalf("dashboard sidebar context slot = %q, want hidden-empty", got)
	}
	tab.shot("h01-dashboard")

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
	// Shell autohide: assistant data-shell, topbar gone, sidebar inert +
	// aria-hidden (drawer closed), the pill visible with its contract, and
	// the iframe carrying the exact src/title/sandbox/referrerpolicy and
	// filling the viewport.
	if got := tab.jsStr(`String(document.getElementById('app').getAttribute('data-shell'))`); got != "assistant" {
		t.Fatalf(`data-shell = %q, want "assistant"`, got)
	}
	if got := tab.jsStr(`(function(){var s=getComputedStyle(document.getElementById('topbar'));return s.display==='none'?'display-none':(s.visibility==='hidden'?'vis-hidden':'visible');})()`); got != "display-none" {
		t.Fatalf("assistant topbar visibility = %q, want display-none", got)
	}
	if got := tab.jsStr(sidebarInertExpr()); got != "true" {
		t.Fatalf("assistant sidebar inert = %q, want true (drawer closed)", got)
	}
	if got := tab.jsStr(sidebarAriaHiddenExpr()); got != "true" {
		t.Fatalf("assistant sidebar aria-hidden = %q, want true (drawer closed)", got)
	}
	// The pill is position:fixed, so offsetParent is null by CSSOM design:
	// computed style + client rects are the honest visibility test.
	if got := tab.jsStr(`(function(){var p=document.getElementById('homebase-pill');if(!p)return 'NOPILL';var s=getComputedStyle(p);if(s.display==='none')return 'display-none';if(s.visibility==='hidden')return 'vis-hidden';return p.getClientRects().length>0?'visible':'no-rects';})()`); got != "visible" {
		t.Fatalf("Homebase pill visibility = %q, want visible", got)
	}
	pillMeta := tab.jsStr(`(function(){var p=document.getElementById('homebase-pill');if(!p)return 'NOPILL';return String(p.getAttribute('aria-controls'))+'|'+(norm(p.textContent).indexOf('Homebase')>=0?'has-label':'no-label')+'|'+String(p.getAttribute('aria-expanded'));})()`)
	if pillMeta != "sidebar|has-label|false" {
		t.Fatalf("pill aria-controls/label/aria-expanded = %q, want sidebar|has-label|false", pillMeta)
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
	if abs(w-iw) > 2 || abs(h-ih) > 2 {
		t.Fatalf("iframe rect %dx%d does not fill the viewport %dx%d (2px tolerance)", w, h, iw, ih)
	}
	// Let the assistant sidebar slide-out transition finish so the evidence
	// shot shows the settled shell, not a half-slid sidebar.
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
	// The drawer must NOT unmount the iframe: an expando marker on the frame
	// node proves the same DOM node survives opening it.
	tab.call(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';f.__keep='marker';return 'OK';})()`, "h-expando")
	docBefore := fake.docHits()
	// Focus the pill first: a programmatic .click() does not move focus, and
	// the drawer captures document.activeElement as its opener — without the
	// focus the "Escape returns focus to the pill" pin cannot hold.
	tab.call(focusClickPillExpr, "h-pill-open")
	// The drawer's sidebar visibility is ANIMATED (hidden->visible over
	// --dur-slow); a synchronous read of a transitioning `visibility` races
	// the transition (progress 0 still reads "hidden"). Wait for it to land on
	// "visible" so the open-state pin is deterministic, not a coin flip.
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, "drawer sidebar visible", 5*time.Second)
	drawerState := tab.jsStr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');var main=document.querySelector('.app-main');var bd=document.getElementById('home-drawer-backdrop');var pill=document.getElementById('homebase-pill');var f=document.getElementById('assistant-frame');var sbs=getComputedStyle(sb);return [app.classList.contains('drawer-open')?'app-open':'app-closed',sb.classList.contains('drawer-open')?'sb-open':'sb-closed',String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),sbs.visibility,bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',String(pill.getAttribute('aria-expanded')),String(main.hasAttribute('inert')),f?(f.__keep==='marker'?'marker-kept':'marker-lost'):'NOFRAME'].join('|');})()`)
	if want := "app-open|sb-open|false|null|visible|bd-visible|true|true|marker-kept"; drawerState != want {
		t.Fatalf("drawer-open state = %q, want %q", drawerState, want)
	}
	if got := fake.docHits(); got != docBefore {
		t.Fatalf("opening the drawer reloaded the iframe document (docHits %d -> %d)", docBefore, got)
	}
	tab.settle(2 * time.Second)
	tab.shot("h04-drawer-open")

	// Escape closes the drawer and returns focus to the pill.
	tab.call(escapeKeyExpr, "h-escape")
	escapeState := tab.jsStr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');var bd=document.getElementById('home-drawer-backdrop');var pill=document.getElementById('homebase-pill');var ae=document.activeElement;return [app.classList.contains('drawer-open')?'app-open':'app-closed',String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',String(pill.getAttribute('aria-expanded')),ae?(ae.id||ae.tagName):'NOACTIVE'].join('|');})()`)
	if want := "app-closed|true|true|bd-hidden|false|homebase-pill"; escapeState != want {
		t.Fatalf("after Escape = %q, want %q (focus must return to the pill)", escapeState, want)
	}
	// Reopen, then the backdrop closes it.
	tab.call(focusClickPillExpr, "h-pill-reopen-1")
	tab.call(`(function(){var b=document.getElementById('home-drawer-backdrop');if(!b)return 'NOBACKDROP';if(b.hasAttribute('hidden'))return 'HIDDEN';b.click();return 'OK';})()`, "h-backdrop-close")
	if got := tab.jsStr(`String(document.getElementById('app').classList.contains('drawer-open'))`); got != "false" {
		t.Fatalf("drawer still open after the backdrop click (%q)", got)
	}
	// Reopen, then the drawer's Sandboxes link navigates home and restores
	// the normal shell — the iframe gone, the pill gone, sidebar live.
	tab.call(focusClickPillExpr, "h-pill-reopen-2")
	tab.call(`(function(){var a=document.querySelector('#sidebar-nav a[href="#/"]');if(!a)return 'NOLINK';a.click();return 'OK';})()`, "h-drawer-sandboxes")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&!document.getElementById('homebase-pill')&&!document.getElementById('assistant-frame');})()`, "normal shell restored", 20*time.Second)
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

	// ------------------------------ step 6 --------------------------------
	// The sandbox page's own Open assistant: same-tab hash nav, then exactly
	// ONE new framed document load.
	tab.waitExpr(`(function(){return !!all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('alpha')===0;});})()`, "dashboard alpha card", 20*time.Second)
	tab.call(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('alpha')===0;});if(!l)return 'NOCARD';l.click();return 'OK';})()`, "h-dash-to-alpha")
	tab.waitExpr(`location.hash === '#/s/`+alphaID+`'`, "sandbox page hash", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost entering the sandbox page (%q)", got)
	}
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');var o=document.querySelector('a.sb-open');return !!(n&&norm(n.textContent)==='alpha'&&o);})()`, "sandbox page ready", 30*time.Second)
	// The topbar heading is the sandbox's name, and the sidebar "Current
	// sandbox" slot shows the label + the name as a link back to this page
	// (shell.js setSidebarContext; the href is the hash route, not a
	// daemon-reported URL).
	if got := tab.jsStr(`(function(){var n=document.getElementById('context-title');return n?norm(n.textContent):'NOTITLE';})()`); got != "alpha" {
		t.Fatalf("sandbox page context title = %q, want alpha", got)
	}
	ctxSlot := tab.jsStr(`(function(){var n=document.getElementById('sidebar-context');if(!n)return 'NOSLOT';if(n.hidden)return 'hidden';var label=n.querySelector('.sidebar-context-label');var link=n.querySelector('a.sidebar-context-link');return (label?norm(label.textContent):'NOLABEL')+'|'+(link?norm(link.textContent):'NOLINK')+'|'+(link?String(link.getAttribute('href')):'NOHREF');})()`)
	if want := "Current sandbox|alpha|#/s/" + alphaID; ctxSlot != want {
		t.Fatalf("sandbox page sidebar context slot = %q, want %q", ctxSlot, want)
	}
	sbOpenInfo := tab.jsStr(`(function(){var a=document.querySelector('a.sb-open');if(!a)return 'NOOPEN';return a.tagName+'|'+a.getAttribute('href')+'|'+String(a.getAttribute('target'))+'|'+norm(a.textContent);})()`)
	if sbOpenInfo != "A|#/s/"+alphaID+"/assistant|null|Open assistant" {
		t.Fatalf("sandbox page Open assistant = %q, want A|#/s/%s/assistant|null|Open assistant", sbOpenInfo, alphaID)
	}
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

	// Pill -> drawer -> Sandboxes back home, then back to the strict policy.
	tab.call(focusClickPillExpr, "h-pill-open-sb")
	tab.call(`(function(){var a=document.querySelector('#sidebar-nav a[href="#/"]');if(!a)return 'NOLINK';a.click();return 'OK';})()`, "h-drawer-sandboxes-sb")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash 2", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&!document.getElementById('homebase-pill')&&!document.getElementById('assistant-frame');})()`, "normal shell restored 2", 20*time.Second)
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()

	// ------------------------------ step 7 --------------------------------
	// Stopped and missing assistant states — SYNTHETIC hash assignments (not
	// tab.navigate, which would reload and kill the sentinel).
	totalBefore := fake.total()
	tab.call(`(function(){location.hash='#/s/`+betaID+`/assistant';return 'OK';})()`, "h-beta-assistant")
	tab.wantText("This sandbox is not running. Start it to open the assistant.", "h-stopped-copy")
	stoppedBack := tab.jsStr(`(function(){var a=matchEl(all('a'),'Back to sandbox',false);if(!a)return 'NOLINK';return a.getAttribute('href')+'|'+norm(a.textContent);})()`)
	if stoppedBack != "#/s/"+betaID+"|Back to sandbox" {
		t.Fatalf("stopped assistant back link = %q, want #/s/%s|Back to sandbox", stoppedBack, betaID)
	}
	if got := tab.jsStr(`String(document.getElementById('assistant-frame')===null)`); got != "true" {
		t.Fatal("the stopped assistant route mounted an iframe")
	}
	if got := tab.jsStr(`(function(){var p=document.getElementById('homebase-pill');if(!p)return 'NOPILL';var s=getComputedStyle(p);if(s.display==='none')return 'display-none';if(s.visibility==='hidden')return 'vis-hidden';return p.getClientRects().length>0?'visible':'no-rects';})()`); got != "visible" {
		t.Fatalf("pill on the stopped assistant route = %q, want visible", got)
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

	// Back to the stopped sandbox's page: normal shell, no pill.
	tab.call(`(function(){var a=matchEl(all('a'),'Back to sandbox',false);if(!a)return 'NOLINK';a.click();return 'OK';})()`, "h-stopped-back")
	tab.waitExpr(`location.hash === '#/s/`+betaID+`'`, "beta sandbox page", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&!document.getElementById('homebase-pill');})()`, "normal shell after stopped back", 20*time.Second)

	// Missing sandbox: the honest card with the link back to the dashboard.
	tab.call(`(function(){location.hash='#/s/does-not-exist/assistant';return 'OK';})()`, "h-missing-assistant")
	tab.wantText("That sandbox was not found.", "h-missing-copy")
	missingBack := tab.jsStr(`(function(){var a=matchEl(all('a'),'Back to sandboxes',false);if(!a)return 'NOLINK';return a.getAttribute('href')+'|'+norm(a.textContent);})()`)
	if missingBack != "#/|Back to sandboxes" {
		t.Fatalf("missing assistant back link = %q, want #/|Back to sandboxes", missingBack)
	}
	if got := tab.jsStr(`String(document.getElementById('assistant-frame')===null)`); got != "true" {
		t.Fatal("the missing assistant route mounted an iframe")
	}
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost on the synthetic missing hash (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.shot("h09-missing-assistant")
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-back-dashboard")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash 3", 20*time.Second)

	// The topbar's contextual heading on the server route: "Settings". The
	// sandbox-name and "Sandboxes" titles are pinned where those routes are
	// visited (steps 1 and 6); this visit is read-only — every request it
	// makes stays panel-origin, so the strict air-gap policy holds — and the
	// synthetic hash assignment keeps the no-reload sentinel alive like step 7.
	tab.call(`(function(){location.hash='#/server';return 'OK';})()`, "h-server-route")
	tab.waitExpr(`(function(){var n=document.getElementById('context-title');return !!(n&&norm(n.textContent)==='Settings');})()`, "settings context title", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost entering the server route (%q)", got)
	}
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "h-server-back")
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash from server", 20*time.Second)

	// ------------------------------ step 8 --------------------------------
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

	// ------------------------------ step 9 --------------------------------
	// Final strict air-gap (the agent origin was cleared when the last
	// assistant route was left) and the dialog tripwire.
	tab.checkAirGap()
	tab.checkNoDialogs()
	tab.shot("h10-final")
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
