// assistant_hermes_live_test.go — TestAssistantHermesLive (Task 4.4): the
// LIVE full-suite Hermes assistant scenario. Unlike TestHomebaseAssistant
// (VM-free, fake agent), this boots ONE real 4 GB Hermes sandbox VM through
// the real golden image and drives the framed REAL Hermes UI
// (hermes-webui v0.52.735, vendored assets) through the real agentproxy:
//
//  1. own fixture + golden + API create (no wizard) + wait Running
//  2. dashboard Open assistant: same tab, no reload, autohide shell, exact
//     iframe contract (src/title/sandbox/referrerpolicy), fixed-left hover rail
//  3. framed real UI ready marker via an ISOLATED-WORLD in-frame eval
//     (titlebar/composer/session list present, NO login form) + the
//     spike-recorded idle /api/sessions fetch 200 + document 200 with the
//     sanitized header shape (no XFO; upstream CSP preserved minus
//     frame-ancestors; separate added frame-ancestors <panelOrigin>;
//     report-only passes through; no www-authenticate/401 anywhere)
//  4. vendored-assets air-gap pin: strict checkAirGap, zero
//     cdn.jsdelivr.net requests (explicit old-golden failure message),
//     in-frame /static/vendor/ references with zero CDN URLs
//  5. real login-cookie + CSRF proof: the proxy's server-side jar is
//     invisible to the browser (no Set-Cookie anywhere, no hermes_session
//     in the jar or document.cookie), /api/auth/status reports logged_in,
//     the page-delivered 64-hex CSRF token powers a harmless
//     POST /api/session/new mutation that answers 2xx JSON through the
//     proxy (spike 0.2 §4.2 run-A shape)
//  6. logout neutralization: POST /api/auth/logout answers the proxy's
//     local 204 (spike 0.2 §3.3 delta; upstream would answer 200 + cookie
//     clears and kill the session), and re-entering the route still loads
//     the Hermes UI with no login form — the proxy jar survives
//  7. Hermes SSE-through-proxy carry-over (spike 0.2 §8): an authenticated
//     text/event-stream from the frame, first event observed (a session
//     mutation triggers it), plus the CDP response record
//  8. sidebar hover-expand live check on the re-entered frame: the iframe is never
//     unmounted (expando marker), no new document response, Escape,
//     Sandboxes restore, strict air-gap after clearing the origin
//
// ORDERING (binding): this file sorts lexically before browser_test.go, so
// Go runs this scenario BEFORE (b) TestCreateWizardLive; it owns its own
// fixture and tears the VM down before (b) starts (defer). The guard at the
// top fails loudly if the shared vmFixture is already running — the two 4 GB
// VMs must never overlap. Standalone invocation (see tests/browser/README.md):
//
//	cd tests/browser && ASB_BROWSER_E2E=1 \
//	  ASB_GOLDEN_FROM=/home/agent/.local/share/agent-sandbox-e2e-live \
//	  go test -count=1 -v -timeout 30m -run '^TestAssistantHermesLive$'
package browser

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
)

const (
	hermesLivePass        = "household-e2e-hermes-live-pass"
	hermesLiveSandboxName = "e2e-hermes"

	// hermesSessionCookie is the upstream session cookie name (spike 0.2
	// §3.1). The browser must NEVER hold it: the proxy strips every
	// Set-Cookie and owns the session server-side.
	hermesSessionCookie = "hermes_session"
)

// TestAssistantHermesLive is the live Hermes half of Task 4.4. See the file
// header for the full step list and the ordering contract.
func TestAssistantHermesLive(t *testing.T) {
	gate(t)

	// Ordering guard: this scenario boots its OWN 4 GB VM. If the shared
	// (b)/(c) fixture is already running, the two VMs would overlap on a
	// memory-tight host — fail with the ordering message instead. In an
	// unfiltered run this file sorts before browser_test.go, so the guard
	// never fires; it exists for filtered/reordered runs.
	if vmFixture != nil {
		t.Fatalf("TestAssistantHermesLive must run BEFORE TestCreateWizardLive (it owns its own VM fixture and must tear it down first): the shared vmFixture is already running. Run the suite unfiltered in source order, or run this scenario standalone (see tests/browser/README.md)")
	}

	mb, err := memAvailableMB()
	if err != nil {
		t.Fatalf("read MemAvailable: %v", err)
	}
	if mb < vmMemFloorMB {
		t.Fatalf("MemAvailable %d MB < %d — controller must free host memory before the live Hermes VM scenario (never a soft skip)", mb, vmMemFloorMB)
	}

	// Own fixture + own VM: the wizard's model endpoint is needed before the
	// page asks (same pre-write as (b)), and the teardown ALWAYS runs so the
	// 4 GB VM is gone before (b) starts.
	fix := startFixture(t, "hermes-live", &modelCfg{key: "test-key"})
	defer fix.teardown()
	seedGolden(t, fix.stateDir)
	fix.bootstrapPassphrase(t, hermesLivePass)
	fix.clientSignIn(t) // the Go-side polling session (the browser keeps its own)

	// Create the Hermes sandbox through the REAL API (no wizard UI here: the
	// wizard's Hermes tile copy is pinned elsewhere, and this scenario
	// isolates the assistant/proxy behavior). Body exactly as the task
	// brief: name/agent/model/memory/networkMode/context.
	createBody := map[string]any{
		"name":        hermesLiveSandboxName,
		"agent":       "hermes",
		"model":       stubModelA,
		"memory":      "4G",
		"networkMode": "model-only",
		"context":     256000,
	}
	if err := fix.postJobQuiet("/api/sandboxes", createBody, 5*time.Minute); err != nil {
		t.Fatalf("create hermes sandbox job: %v (daemon log tail: %s)", err, fix.tail())
	}
	sb := fix.waitSandboxStatus(t, hermesLiveSandboxName, "on", 5*time.Minute)
	if sb.Agent != "hermes" {
		t.Fatalf("state row agent = %q, want hermes", sb.Agent)
	}
	if sb.AgentWebPort == 0 {
		t.Fatalf("state row carries no agentWebPort (the state DTO must publish it for the assistant route)")
	}
	agentOrigin := "http://127.0.0.1:" + strconv.Itoa(sb.AgentWebPort)
	t.Logf("live hermes sandbox %s up: agentWeb %s (state row %d)", sb.ID, agentOrigin, sb.AgentWebPort)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	// ------------------------------ entry --------------------------------
	tab.navigate(fix.baseURL + "/")
	tab.signInUI(hermesLivePass)
	tab.waitForShellAuthed("true")

	// The dashboard card shows the Hermes box Running.
	tab.waitExpr(fmt.Sprintf(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf(%s)===0;});if(!l)return false;var c=l.closest('section.card');var m=c&&c.querySelector('.dash-meta');return !!m&&norm(m.textContent)==='Running';})()`, q(hermesLiveSandboxName)), "hermes dashboard Running", 30*time.Second)
	tab.shot("e01-dashboard-hermes-running")

	// No-reload sentinel + top-level target census (the same-tab proof).
	tab.call(`(function(){window.__homebaseNoReload=`+q(noReloadSentinel)+`;return 'OK';})()`, "e-sentinel")
	targetsBefore := pageTargetCount(t, tab.ctx)

	// The dashboard card's Open assistant: same-tab hash anchor, exact href,
	// no target/rel (the D1 contract, live).
	openInfo := tab.jsStr(fmt.Sprintf(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf(%s)===0;});if(!l)return 'NOCARD';var c=l.closest('section.card');var a=c&&c.querySelector('a.btn-open');if(!a)return 'NOOPEN';return a.tagName+'|'+a.getAttribute('href')+'|'+String(a.getAttribute('target'))+'|'+String(a.getAttribute('rel'));})()`, q(hermesLiveSandboxName)))
	if wantOpen := "A|#/s/" + sb.ID + "/assistant|null|null"; openInfo != wantOpen {
		t.Fatalf("hermes dashboard Open assistant = %q, want %q", openInfo, wantOpen)
	}

	tab.setAgentOrigin(sb.AgentWebPort)
	tab.call(`jsClick('a.btn-open')`, "e-open-assistant")
	tab.waitExpr(`location.hash === '#/s/`+sb.ID+`/assistant'`, "assistant hash", 20*time.Second)

	// Same-tab / no-reload proof.
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel = %q, want %q (the route reloaded the page)", got, noReloadSentinel)
	}
	if got := pageTargetCount(t, tab.ctx); got != targetsBefore {
		t.Fatalf("top-level page target count = %d, want %d (Open assistant opened a new tab)", got, targetsBefore)
	}

	// Shell autohide + the exact iframe contract (the D7/§1.8 pins, live).
	if got := tab.jsStr(`String(document.getElementById('app').getAttribute('data-shell'))`); got != "assistant" {
		t.Fatalf(`data-shell = %q, want "assistant"`, got)
	}
	if got := tab.jsStr(`(function(){var s=getComputedStyle(document.getElementById('topbar'));return s.display==='none'?'display-none':(s.visibility==='hidden'?'vis-hidden':'visible');})()`); got != "display-none" {
		t.Fatalf("assistant topbar visibility = %q, want display-none", got)
	}
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-56)<0.5&&Math.abs(r.left)<1&&!!fr&&Math.abs(fr.left-56)<=2;})()`, "folded assistant rail settled (Hermes)", 5*time.Second)
	if got := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var w=sb.querySelector('.wordmark');var text=sb.querySelector('.wordmark-text');var nav=sb.querySelector('#sidebar-nav .nav-link');var item=sb.querySelector('#sidebar-sandboxes .sidebar-sandbox-item.is-active');var g=document.getElementById('sandbox-settings-button');var r=sb.getBoundingClientRect();return [String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),getComputedStyle(sb).position,getComputedStyle(sb).visibility,String(Math.round(r.left)),String(Math.round(r.width)),w&&w.querySelector('.wordmark-home')?'home-icon':'BAD',getComputedStyle(text).display==='none'?'text-hidden':'text-shown',getComputedStyle(sb.querySelector('#sidebar-nav')).display==='none'?'nav-hidden':'nav-shown',item&&item.contains(g)?'gear-in-row':'gear-missing',String(document.getElementById('assistant-sidebar-toggle')===null),String(document.getElementById('homebase-pill')===null),String(document.querySelector('.assistant-dock')===null),String(document.querySelector('.sidebar-quick')===null)].join('|');})()`); got != "false|null|fixed|visible|0|56|home-icon|text-hidden|nav-hidden|gear-in-row|true|true|true|true" {
		t.Fatalf("folded assistant rail on the live Hermes route = %q, want false|null|fixed|visible|0|56|home-icon|text-hidden|nav-hidden|gear-in-row|true|true|true|true", got)
	}
	frameInfo := tab.jsStr(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';return [f.getAttribute('src'),f.title,f.getAttribute('sandbox'),f.getAttribute('referrerpolicy')].join('|');})()`)
	if frameInfo == "NOFRAME" {
		t.Fatal("no #assistant-frame on the assistant route")
	}
	ff := strings.Split(frameInfo, "|")
	if len(ff) != 4 {
		t.Fatalf("unexpected frame info shape: %q", frameInfo)
	}
	if ff[0] != agentOrigin+"/" {
		t.Fatalf("iframe src = %q, want %q", ff[0], agentOrigin+"/")
	}
	if ff[1] != "Assistant \u2014 "+hermesLiveSandboxName {
		t.Fatalf("iframe title = %q, want %q", ff[1], "Assistant \u2014 "+hermesLiveSandboxName)
	}
	if ff[2] != frameSandboxAttr {
		t.Fatalf("iframe sandbox = %q, want the exact %q (no top-navigation token)", ff[2], frameSandboxAttr)
	}
	if ff[3] != "same-origin" {
		t.Fatalf("iframe referrerpolicy = %q, want same-origin", ff[3])
	}
	tab.settle(2 * time.Second)
	tab.shot("e02-assistant-framed")

	// --------------------- document + UI load (90s) ----------------------
	// The framed document itself: 200 from the proxy.
	docResp, ok := tab.waitForResponse(func(r responseRecord) bool {
		return r.URL == agentOrigin+"/" && r.Status == 200
	}, 90*time.Second)
	if !ok {
		tab.shot("FAILED-e-document")
		t.Fatalf("the framed Hermes document never answered 200 within 90s; response audit:\n  %s", tab.responseAudit(agentOrigin))
	}
	// The spike-recorded idle UI fetch (spike 0.2 §8): the real UI's own JS
	// asks for the session list on load — a 200 here proves the framed
	// scripts are running, not just that a document arrived.
	if _, ok := tab.waitForResponse(func(r responseRecord) bool {
		return strings.HasPrefix(r.URL, agentOrigin) && strings.Contains(r.URL, "/api/sessions") && r.Status == 200
	}, 90*time.Second); !ok {
		tab.shot("FAILED-e-sessions-fetch")
		t.Fatalf("the framed UI's idle /api/sessions fetch never answered 200 within 90s; response audit:\n  %s", tab.responseAudit(agentOrigin))
	}
	// At least one vendored static asset 200 (the vendor dir exists only on
	// an image built with Task 2.1/2.2 vendoring).
	if _, ok := tab.waitForResponse(func(r responseRecord) bool {
		return strings.HasPrefix(r.URL, agentOrigin) && strings.Contains(r.URL, "/static/vendor/") && r.Status == 200
	}, 90*time.Second); !ok {
		tab.shot("FAILED-e-vendor-asset")
		t.Fatalf("no /static/vendor/ asset answered 200 within 90s — golden image predates Hermes asset vendoring? response audit:\n  %s", tab.responseAudit(agentOrigin))
	}

	// --------------------- real UI ready (in-frame) ----------------------
	// The REAL Hermes UI mounted: the app shell's structural markers are all
	// present (titlebar, chat panel, composer, session list) and NO login
	// form anywhere (spike 0.2 §6: the guarantee comes from the proxy's jar,
	// not an upstream redirect — the /login page renders its form even with a
	// valid cookie, so its absence here is the proof the frame never
	// navigated there). The titlebar's TEXT is NOT a marker: panels.js
	// syncAppTitlebar() rewrites it to the active panel name ("Chat") the
	// moment the UI's JS runs; the /api/sessions 200 above is the proof the
	// scripts ran.
	tab.waitInFrame(agentOrigin, `(function(){
		if (document.getElementById('login-form')) return 'NO:login-form';
		if (!document.getElementById('appTitlebarTitle')) return 'NOTITLEBAR';
		if (!document.getElementById('panelChat')) return 'NOPANELCHAT';
		if (!document.getElementById('msg')) return 'NOCOMPOSER';
		if (!document.getElementById('sessionList')) return 'NOSESSIONLIST';
		return true;
	})()`, "hermes UI ready", 90*time.Second)

	// The credential-free browser contract, first pass: no 401, no
	// www-authenticate, no set-cookie on any agent response, no login-path
	// navigation, and the panel's document.cookie carries no hermes_session.
	tab.ensureNoBrowserCredentialsPrompt(hermesSessionCookie)

	// --------------------- sanitized document headers ---------------------
	// From the CDP response record (spike 0.2 §7): the proxy removed the
	// upstream X-Frame-Options, stripped frame-ancestors from the upstream
	// CSP while PRESERVING its other directives, added exactly one separate
	// frame-ancestors <panelOrigin> policy, and passed the report-only
	// policy through untouched.
	if vals := headerValues(docResp, "x-frame-options"); len(vals) > 0 {
		t.Fatalf("framed document still carries X-Frame-Options %v — the proxy must remove it for Hermes framing", vals)
	}
	policies := headerValues(docResp, "content-security-policy")
	wantAncestors := "frame-ancestors http://127.0.0.1:" + strconv.Itoa(fix.panelPort)
	var ancestors []string
	joined := ""
	for _, p := range policies {
		joined += p + ";"
		if strings.Contains(strings.ToLower(p), "frame-ancestors") {
			ancestors = append(ancestors, strings.TrimSpace(p))
		}
	}
	if len(ancestors) != 1 || ancestors[0] != wantAncestors {
		t.Fatalf("framed document frame-ancestors policies = %q, want exactly one %q (upstream 'none' stripped, panel origin added as a separate policy)", ancestors, wantAncestors)
	}
	for _, directive := range []string{"default-src 'self'", "script-src", "connect-src"} {
		if !strings.Contains(joined, directive) {
			t.Fatalf("upstream CSP directive %q did not survive sanitization (policies: %q)", directive, joined)
		}
	}
	if vals := headerValues(docResp, "content-security-policy-report-only"); len(vals) == 0 {
		t.Fatal("Content-Security-Policy-Report-Only did not pass through — the proxy must not touch it")
	}

	// --------------------- vendored assets air-gap ------------------------
	// Strict exact-origin air-gap (panel + this sandbox's agent origin only):
	// any external host or sibling sandbox port lands in offOrigin and fails
	// here, with every offending URL named.
	tab.checkAirGap()
	if n := tab.requestCount("cdn.jsdelivr.net"); n != 0 {
		tab.shot("FAILED-e-cdn-hit")
		t.Fatalf("the framed UI made %d cdn.jsdelivr.net request(s) — golden image predates Hermes asset vendoring — rebuild the golden image", n)
	}
	// In-frame: at least one /static/vendor/ asset referenced/loaded and
	// zero CDN URLs anywhere in the document (link/script elements + the
	// resource-timing buffer). A CDN reference here means the served image
	// predates vendoring — the same explicit failure as a CDN request.
	{
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, err := tab.inFrame(agentOrigin, `(function(){
				var urls = [];
				Array.prototype.forEach.call(document.querySelectorAll('link[href],script[src]'), function(el){
					urls.push(el.href || el.src);
				});
				if (window.performance && performance.getEntriesByType) {
					performance.getEntriesByType('resource').forEach(function(r){ urls.push(r.name); });
				}
				var vendor = 0, cdn = 0;
				urls.forEach(function(u){
					if (u.indexOf('/static/vendor/') >= 0) vendor++;
					if (u.indexOf('cdn.jsdelivr.net') >= 0) cdn++;
				});
				return JSON.stringify({vendor: vendor, cdn: cdn});
			})()`)
			if err == nil {
				s := fmt.Sprint(v)
				if strings.Contains(s, `"cdn":0`) && !strings.Contains(s, `"vendor":0`) {
					break // vendored refs present, zero CDN URLs — ready
				}
				if strings.Contains(s, `"cdn":`) && !strings.Contains(s, `"cdn":0`) {
					tab.shot("FAILED-e-cdn-in-frame")
					t.Fatalf("the framed document references cdn.jsdelivr.net (%s) — golden image predates Hermes asset vendoring — rebuild the golden image", s)
				}
			}
			if time.Now().After(deadline) {
				tab.shot("FAILED-e-vendor-in-frame")
				t.Fatalf("vendored-asset in-frame check never settled within 30s (last: %v, err: %v)", v, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Logf("vendored-asset in-frame pin passed (vendor refs >= 1, zero CDN URLs)")
	}

	// --------------------- real cookie + CSRF proof -----------------------
	// (a) /api/auth/status through the proxy reports logged_in — the proxy's
	// server-side jar is valid; the browser itself holds no session cookie.
	tab.waitInFrame(agentOrigin, `(async function(){
		try {
			var res = await fetch('/api/auth/status', {credentials:'same-origin'});
			var body = await res.json();
			if (res.status !== 200) return 'STATUS:'+res.status;
			if (body.logged_in !== true) return 'NOTLOGGEDIN:'+JSON.stringify(body);
			return true;
		} catch (e) { return 'ERR:'+e.message; }
	})()`, "hermes auth status logged_in", 30*time.Second)

	// (b) The browser cookie jar holds NO hermes_session (the upstream cookie
	// is HttpOnly, so document.cookie alone cannot prove absence — the CDP
	// jar can).
	{
		var cookies []*network.Cookie
		if err := chromedp.Run(tab.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			var err error
			cookies, err = storage.GetCookies().Do(ctx)
			return err
		})); err != nil {
			t.Fatalf("list browser cookies: %v", err)
		}
		for _, c := range cookies {
			if c.Name == hermesSessionCookie {
				t.Fatalf("the browser cookie jar holds %q — the proxy must never let an upstream session cookie reach the browser (domain %s)", hermesSessionCookie, c.Domain)
			}
		}
	}

	// (c) The CSRF token rides inside the page shell (spike 0.2 §4.1: the
	// HTML config script, non-empty only with a valid session) and powers a
	// harmless browser-style mutation: POST /api/session/new with the
	// X-Hermes-CSRF-Token header answers 2xx JSON through the proxy.
	tab.waitInFrame(agentOrigin, `(async function(){
		try {
			var tok = '';
			var scripts = document.querySelectorAll('script');
			for (var i = 0; i < scripts.length; i++) {
				var m = (scripts[i].textContent || '').match(/csrfToken:"([0-9a-f]{64})"/);
				if (m) { tok = m[1]; break; }
			}
			if (!/^[0-9a-f]{64}$/.test(tok)) return 'NOTOKEN:' + tok.slice(0, 12);
			var res = await fetch('/api/session/new', {
				method: 'POST',
				headers: {'Content-Type': 'application/json', 'X-Hermes-CSRF-Token': tok},
				body: '{}',
				credentials: 'same-origin'
			});
			var ct = res.headers.get('content-type') || '';
			var text = await res.text();
			if (res.status < 200 || res.status > 299) return 'STATUS:' + res.status + ' ' + text.slice(0, 120);
			if (ct.indexOf('application/json') < 0) return 'CTYPE:' + ct;
			return true;
		} catch (e) { return 'ERR:' + e.message; }
	})()`, "hermes CSRF mutation", 30*time.Second)
	// The mutation's own response must not have smuggled a Set-Cookie to the
	// browser (the whole-tab response audit re-checked below covers it too).
	tab.ensureNoBrowserCredentialsPrompt(hermesSessionCookie)
	tab.shot("e03-csrf-proof")

	// --------------------- logout neutralization --------------------------
	// The spike-confirmed shape (spike 0.2 §3.3): upstream would answer
	// POST /api/auth/logout with 200 + cookie clears and KILL the session;
	// the proxy neutralizes it locally with 204 and keeps the jar (Task 1.4).
	tab.waitInFrame(agentOrigin, `(async function(){
		try {
			var tok = '';
			var scripts = document.querySelectorAll('script');
			for (var i = 0; i < scripts.length; i++) {
				var m = (scripts[i].textContent || '').match(/csrfToken:"([0-9a-f]{64})"/);
				if (m) { tok = m[1]; break; }
			}
			var res = await fetch('/api/auth/logout', {
				method: 'POST',
				headers: {'X-Hermes-CSRF-Token': tok},
				credentials: 'same-origin'
			});
			if (res.status !== 204) return 'STATUS:' + res.status;
			return true;
		} catch (e) { return 'ERR:' + e.message; }
	})()`, "hermes logout neutralized 204", 30*time.Second)
	// CDP-level: the logout response record is the proxy's local 204, with no
	// Set-Cookie (the upstream cookie clears never reach the browser).
	logoutResp, ok := tab.waitForResponse(func(r responseRecord) bool {
		return strings.HasPrefix(r.URL, agentOrigin) && strings.Contains(r.URL, "/api/auth/logout") && r.Status == 204
	}, 10*time.Second)
	if !ok {
		t.Fatal("no 204 response recorded for POST /api/auth/logout — the proxy's local neutralization did not answer")
	}
	if vals := headerValues(logoutResp, "set-cookie"); len(vals) > 0 {
		t.Fatalf("the neutralized logout response carried set-cookie %v", vals)
	}
	tab.ensureNoBrowserCredentialsPrompt(hermesSessionCookie)
	tab.shot("e04-logout-neutralized")

	// Leave the route through the fixed LEFT sidebar (hover-expanded, then
	// nav link + normal shell restore), then RE-ENTER: the proxy jar survived
	// the neutralized logout, so the framed UI must load again with NO login
	// form.
	tab.call(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';f.__keep='marker';return 'OK';})()`, "e-expando-1")
	tab.hoverSelector("#sidebar", "e-rail-leave")
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-260)<0.5`, "assistant sidebar hover-expanded (leave)", 5*time.Second)
	tab.call(`(function(){var a=document.querySelector('#sidebar-nav a[href="#/"]');if(!a)return 'NOLINK';a.click();return 'OK';})()`, "e-drawer-sandboxes-leave")
	tab.parkPointerAway()
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash (after logout)", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&document.getElementById('sandbox-settings-button')===null&&!document.getElementById('assistant-frame');})()`, "normal shell restored (after logout)", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost leaving the assistant after logout (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()

	// Re-enter through the dashboard's Open assistant.
	tab.setAgentOrigin(sb.AgentWebPort)
	tab.call(`jsClick('a.btn-open')`, "e-reopen-assistant")
	tab.waitExpr(`location.hash === '#/s/`+sb.ID+`/assistant'`, "assistant hash (re-entry)", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost re-entering the assistant (%q)", got)
	}
	// The re-entered frame is the REAL Hermes UI again — no login screen
	// (the proxy reused its server jar; nothing upstream was logged out).
	tab.waitInFrame(agentOrigin, `(function(){
		if (document.getElementById('login-form')) return 'NO:login-form';
		if (!document.getElementById('appTitlebarTitle')) return 'NOTITLEBAR';
		if (!document.getElementById('panelChat')) return 'NOPANELCHAT';
		if (!document.getElementById('msg')) return 'NOCOMPOSER';
		return true;
	})()`, "hermes UI ready after logout", 90*time.Second)
	tab.ensureNoBrowserCredentialsPrompt(hermesSessionCookie)
	tab.shot("e05-reentered-after-logout")

	// --------------------- SSE through the proxy --------------------------
	// Carry-over (spike 0.2 §8): the idle load opens no stream, so drive an
	// authenticated SSE stream from the frame: GET /api/sessions/events must
	// answer 200 text/event-stream through the proxy, and the FIRST event
	// must be observed on that open stream. The trigger is a session
	// mutation: the spike-recorded POST /api/session/new provably publishes
	// NOTHING to the session-events bus without worktree info (run-2
	// NOEVENT evidence), while the pinned tag's handle_post publishes
	// session_list_changed on POST /api/session/delete (routes.py — verified
	// from the pinned v0.52.735 source, the same authority the spike's
	// route facts rest on). So: create a throwaway session, open the stream,
	// delete the throwaway session, and read the first event off the open
	// stream.
	tab.waitInFrame(agentOrigin, `(async function(){
		try {
			var tok = '';
			var scripts = document.querySelectorAll('script');
			for (var i = 0; i < scripts.length; i++) {
				var m = (scripts[i].textContent || '').match(/csrfToken:"([0-9a-f]{64})"/);
				if (m) { tok = m[1]; break; }
			}
			if (!/^[0-9a-f]{64}$/.test(tok)) return 'NOTOKEN';
			var created = await fetch('/api/session/new', {
				method: 'POST',
				headers: {'Content-Type': 'application/json', 'X-Hermes-CSRF-Token': tok},
				body: '{}',
				credentials: 'same-origin'
			});
			if (created.status < 200 || created.status > 299) return 'STATUS:' + created.status;
			var sid = '';
			try {
				var cj = await created.json();
				sid = (cj.session && (cj.session.session_id || cj.session.id)) || '';
			} catch (e) {}
			if (!sid) return 'NOSID';
			var res = await fetch('/api/sessions/events', {credentials:'same-origin'});
			var ct = res.headers.get('content-type') || '';
			if (res.status !== 200) return 'STATUS:' + res.status;
			if (ct.indexOf('text/event-stream') !== 0) return 'CTYPE:' + ct;
			var del = await fetch('/api/session/delete', {
				method: 'POST',
				headers: {'Content-Type': 'application/json', 'X-Hermes-CSRF-Token': tok},
				body: JSON.stringify({session_id: sid}),
				credentials: 'same-origin'
			});
			if (del.status < 200 || del.status > 299) return 'DEL:' + del.status;
			var reader = res.body.getReader();
			var dec = new TextDecoder();
			var text = '';
			var deadline = Date.now() + 20000;
			while (text.indexOf('event:') < 0 && Date.now() < deadline) {
				var winner = await Promise.race([
					reader.read(),
					new Promise(function(r){ setTimeout(function(){ r('TICK'); }, 500); })
				]);
				if (winner === 'TICK') continue;
				if (winner.done) break;
				text += dec.decode(winner.value, {stream: true});
			}
			try { reader.cancel(); } catch (e) {}
			if (text.indexOf('event:') < 0) return 'NOEVENT';
			return true;
		} catch (e) { return 'ERR:' + e.message; }
	})()`, "hermes SSE first event", 60*time.Second)
	// CDP-level: the stream response itself is recorded as 200 text/event-stream.
	if _, ok := tab.waitForResponse(func(r responseRecord) bool {
		return strings.HasPrefix(r.URL, agentOrigin) && strings.Contains(r.URL, "/api/sessions/events") &&
			r.Status == 200 && strings.HasPrefix(r.MIMEType, "text/event-stream")
	}, 10*time.Second); !ok {
		t.Fatal("no 200 text/event-stream response recorded for /api/sessions/events through the proxy")
	}
	tab.shot("e06-sse-through-proxy")

	// --------------------- sidebar fold/expand live check -----------------
	// Hover-expanding the fixed left sidebar must NOT unmount the iframe (live):
	// the expando marker on the frame node survives it, the frame shrinks in
	// flow beside the sidebar, and no NEW document response arrives while it
	// is open.
	docCount := func() int {
		n := 0
		for _, r := range tab.responseFor(agentOrigin, "") {
			if r.URL == agentOrigin+"/" {
				n++
			}
		}
		return n
	}
	tab.call(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';f.__keep='marker';return 'OK';})()`, "e-expando-2")
	docBefore := docCount()
	tab.hoverSelector("#sidebar", "e-rail-hover")
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-260)<0.5&&!!fr&&Math.abs(fr.left-260)<=2;})()`, "assistant sidebar hover-expanded (expando)", 5*time.Second)
	drawerState := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var main=document.querySelector('.app-main');var bd=document.getElementById('home-drawer-backdrop');var f=document.getElementById('assistant-frame');var item=sb.querySelector('#sidebar-sandboxes .sidebar-sandbox-item.is-active');var g=document.getElementById('sandbox-settings-button');var r=sb.getBoundingClientRect();var fr=f?f.getBoundingClientRect():null;return [String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),getComputedStyle(sb).visibility,bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',String(main.hasAttribute('inert')),f?(f.__keep==='marker'?'marker-kept':'marker-lost'):'NOFRAME',String(Math.round(r.width)),fr&&Math.abs(Math.round(fr.left)-Math.round(r.left))<=2?'frame-beside-sidebar':'frame-covered',item&&item.contains(g)?'gear-in-row':'gear-missing',getComputedStyle(sb.querySelector('.wordmark-text')).display==='none'?'text-hidden':'text-shown',getComputedStyle(sb.querySelector('#sidebar-nav')).display==='none'?'nav-hidden':'nav-shown'].join('|');})()`)
	if want := "false|null|visible|bd-hidden|false|marker-kept|260|frame-beside-sidebar|gear-in-row|text-shown|nav-shown"; drawerState != want {
		t.Fatalf("hover-expanded assistant sidebar state = %q, want %q", drawerState, want)
	}
	if got := docCount(); got != docBefore {
		t.Fatalf("expanding the sidebar reloaded the iframe document (document responses %d -> %d)", docBefore, got)
	}
	tab.settle(2 * time.Second)
	tab.shot("e07-sidebar-expanded-over-frame")

	// Moving the pointer away folds the sidebar back to the 56px left rail.
	tab.parkPointerAway()
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-56)<0.5`, "assistant sidebar hover-folded (Hermes)", 5*time.Second)
	foldedState := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var main=document.querySelector('.app-main');var bd=document.getElementById('home-drawer-backdrop');return [String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',String(main.hasAttribute('inert')),String(Math.round(sb.getBoundingClientRect().width)),getComputedStyle(sb.querySelector('.wordmark-text')).display==='none'?'text-hidden':'text-shown'].join('|');})()`)
	if want := "false|null|bd-hidden|false|56|text-hidden"; foldedState != want {
		t.Fatalf("hover-folded assistant sidebar state = %q, want %q", foldedState, want)
	}

	// Hover open again, then the expanded Sandboxes link restores the normal shell.
	tab.hoverSelector("#sidebar", "e-rail-hover-final")
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-260)<0.5`, "assistant sidebar hover-expanded (final)", 5*time.Second)
	tab.call(`(function(){var a=document.querySelector('#sidebar-nav a[href="#/"]');if(!a)return 'NOLINK';a.click();return 'OK';})()`, "e-drawer-sandboxes")
	tab.parkPointerAway()
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash (final)", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&document.getElementById('sandbox-settings-button')===null&&!document.getElementById('assistant-frame');})()`, "normal shell restored (final)", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost on the final way home (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()
	tab.shot("e08-shell-restored")

	// ------------------------------ finish --------------------------------
	tab.checkNoDialogs()
	tab.shot("e09-final")
	// The VM dies with the fixture via the deferred teardown above (stop the
	// sandbox, stop the daemon group, kill anything naming the state dir).
}
