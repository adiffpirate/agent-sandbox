// mobile_review_test.go — the MOBILE REVIEW rig's evidence harness (not an
// acceptance pin): drives an EXTERNAL panel (the /tmp/opencode/mobile-rig
// daemon on :7678 with two REAL VMs — OpenCode + Hermes — booted from the
// built golden) at phone viewports and writes one screenshot per surface,
// so review rounds can audit the mobile UI — including the framed agent
// UIs — without booting VMs from this module.
//
// Gated twice: ASB_BROWSER_E2E=1 AND ASB_MOBILE_PANEL_URL set. It never
// seeds a fixture, never POSTs a sandbox verb: read-only navigation plus the
// drawer/sheet opens. The air-gap policy and the JS-dialog tripwire run
// exactly like every other scenario (the agent origin is opted in ONLY while
// an assistant route is framed).
//
// Env:
//
//	ASB_MOBILE_PANEL_URL  panel base URL, e.g. http://127.0.0.1:7678
//	ASB_MOBILE_PASS       the rig's household passphrase
//	ASB_SHOTS_DIR         screenshot root (default /tmp/opencode/browser-shots)
//	ASB_SHOTS_RUNID       run-id subdir (default: TestMain's UTC stamp)
package browser

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"
)

type mobileRow struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Agent        string `json:"agent"`
	Status       string `json:"status"`
	AgentWebPort int    `json:"agentWebPort"`
}

// mobileState signs in with a cookie-jar client and reads the live state —
// the sandbox ids/ports the shots walk are discovered, never hardcoded.
func mobileState(t *testing.T, base, pass string) []mobileRow {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	client := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	post := func(path, body string) {
		req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("request %s: %v", path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "fetch")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
	}
	post("/api/session", fmt.Sprintf(`{"passphrase":%q}`, pass))
	resp, err := client.Get(base + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state: %v", err)
	}
	defer resp.Body.Close()
	var st struct {
		Sandboxes []mobileRow `json:"sandboxes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return st.Sandboxes
}

func TestMobileReviewShots(t *testing.T) {
	gate(t)
	base := os.Getenv("ASB_MOBILE_PANEL_URL")
	if base == "" {
		t.Skip("mobile review rig: set ASB_MOBILE_PANEL_URL (see the file header)")
	}
	pass := os.Getenv("ASB_MOBILE_PASS")
	if pass == "" {
		pass = "rig-pass-2026"
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse panel URL %q: %v", base, err)
	}
	host := u.Host

	rows := mobileState(t, base, pass)
	var framed []mobileRow
	for _, r := range rows {
		if r.Status == "on" && r.AgentWebPort > 0 {
			framed = append(framed, r)
		}
	}
	if len(framed) == 0 {
		t.Fatalf("no running sandbox with an agent web port on %s — boot the rig first", base)
	}
	t.Logf("review rig %s: %d running sandbox(es)", base, len(framed))

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, host)
	defer tab.cancelTab()

	tab.navigate(base + "/")
	tab.signInUI(pass)

	// ------------------------------ 390x844 --------------------------------
	tab.setViewport(390, 844)
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar-toggle')).display !== 'none'`, "phone chrome", 10*time.Second)
	// Let the desktop→phone chrome transition finish before measuring: a
	// mid-slide drawer in an evidence shot is a harness artifact, not UI.
	tab.settle(700 * time.Millisecond)
	tab.shot("r01-dashboard-phone")

	tab.call(`jsClick('#sidebar-toggle')`, "r02-drawer-open")
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, "r02-drawer", 10*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.shot("r02-drawer-phone")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "r02-drawer-closed", 10*time.Second)
	// The class flips synchronously; the sheet still slides for ~260ms. Let
	// the rest state land before the next shot.
	tab.settle(400 * time.Millisecond)

	tab.call(`(function(){location.hash='#/server';return 'OK';})()`, "r03-server")
	tab.wantText("System image", "r03-server-page")
	tab.shot("r03-server-phone")

	tab.call(`(function(){location.hash='#/monitoring';return 'OK';})()`, "r04-monitoring")
	tab.waitExpr(`document.querySelectorAll('.monitor-server svg.chart-svg').length===3`, "r04-charts", 20*time.Second)
	tab.shot("r04-monitoring-phone")

	// One framed assistant per running sandbox: the strip, then the
	// tap-opened top sheet (a tap on the strip's EMPTY area — the whole
	// surface is the door), then Escape back to the strip.
	for i, sb := range framed {
		if i > 1 {
			break // two agents is the review contract (opencode + hermes)
		}
		tab.setAgentOrigin(sb.AgentWebPort)
		tab.call(fmt.Sprintf(`(function(){location.hash='#/s/%s/assistant';return 'OK';})()`, sb.ID), "r-assistant-enter-"+sb.ID)
		tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "r-assistant-loaded-"+sb.ID, 60*time.Second)
		tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var r=sb.getBoundingClientRect();return Math.abs(r.height-48)<=1&&Math.abs(r.width-window.innerWidth)<=2;})()`, "r-assistant-strip-"+sb.ID, 10*time.Second)
		tab.settle(1500 * time.Millisecond)
		tab.shot(fmt.Sprintf("r0%d-assistant-%s-strip-phone", 5+i, sb.Agent))
		// Best-effort: open the first session INSIDE the framed agent UI so the
		// next shot evidences the composer's geometry, not just an empty
		// state. The in-frame eval runs in an isolated world (DOM reads and
		// element.click() work); an agent whose UI has no session row simply
		// keeps whatever view it had — the shot stays honest either way.
		agentPrefix := fmt.Sprintf("http://%s:%d", strings.Split(host, ":")[0], sb.AgentWebPort)
		if v, err := tab.inFrame(agentPrefix, `(function(){
			var all=document.querySelectorAll('*');
			for(var i=0;i<all.length;i++){
				var el=all[i];
				if(el.children.length===0 && (el.textContent||'').trim()==='New session'){ el.click(); return 'clicked:'+el.tagName; }
			}
			return 'none';
		})()`); err == nil {
			t.Logf("open-first-session %s: %v", sb.Agent, v)
		}
		// Wait for the composer to MOUNT before shooting the chat view: a
		// fixed settle races the agent UI's boot and can capture a blank
		// session body (review round 3 polish #1). Non-fatal polling — an
		// agent UI without a composer simply keeps whatever view it had.
		composerDeadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(composerDeadline) {
			if v, err := tab.inFrame(agentPrefix, `(function(){
				return !!(document.querySelector('textarea') ||
					document.querySelector('[contenteditable="true"]') ||
					document.querySelector('input[placeholder*="Ask"]'));
			})()`); err == nil && v == true {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		tab.settle(800 * time.Millisecond)
		tab.shot(fmt.Sprintf("r0%d-assistant-%s-chat-phone", 5+i, sb.Agent))
		tab.call(`(function(){var s=document.getElementById('sidebar');s.dispatchEvent(new MouseEvent('click',{bubbles:true,cancelable:true}));return 'OK';})()`, "r-sheet-open-"+sb.ID)
		tab.waitExpr(`document.getElementById('app').classList.contains('drawer-open')`, "r-sheet-"+sb.ID, 10*time.Second)
		tab.settle(700 * time.Millisecond)
		tab.shot(fmt.Sprintf("r0%d-assistant-%s-sheet-phone", 5+i, sb.Agent))
		tab.pressKey(kb.Escape)
		tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "r-sheet-closed-"+sb.ID, 10*time.Second)
		tab.call(`(function(){location.hash='#/';return 'OK';})()`, "r-assistant-leave-"+sb.ID)
		tab.waitExpr(`location.hash==='#/'`, "r-dashboard-"+sb.ID, 20*time.Second)
		tab.clearAgentOrigin()
	}

	tab.call(`jsClick('#command-trigger')`, "r07-palette-open")
	tab.waitExpr(`!document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "r07-palette", 10*time.Second)
	// Let the palette's entrance animation finish: a mid-fade sheet in an
	// evidence shot reads as a transparency bug.
	tab.settle(500 * time.Millisecond)
	tab.shot("r07-palette-phone")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "r07-palette-closed", 10*time.Second)

	// ------------------------- smaller / wider phones -----------------------
	tab.setViewport(360, 740)
	tab.settle(400 * time.Millisecond)
	tab.shot("r08-dashboard-360")
	// 360 chip-row evidence (review round 2: the five-chip row had to fit the
	// smallest phones' container, not just 390 — the ≤400px step-down is
	// verified here, not just by arithmetic).
	tab.call(`(function(){location.hash='#/monitoring';return 'OK';})()`, "r-360-monitoring")
	tab.waitExpr(`document.querySelectorAll('.range-chip').length===5`, "r-360-chips", 20*time.Second)
	tab.settle(500 * time.Millisecond)
	tab.shot("r08b-monitoring-360")
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "r-360-monitoring-back")
	tab.waitExpr(`location.hash==='#/'`, "r-360-back", 20*time.Second)
	if len(framed) > 0 {
		sb := framed[0]
		tab.setAgentOrigin(sb.AgentWebPort)
		tab.call(fmt.Sprintf(`(function(){location.hash='#/s/%s/assistant';return 'OK';})()`, sb.ID), "r-360-assistant")
		tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "r-360-loaded", 60*time.Second)
		tab.settle(1200 * time.Millisecond)
		tab.shot("r09-assistant-360")
		tab.call(`(function(){location.hash='#/';return 'OK';})()`, "r-360-leave")
		tab.waitExpr(`location.hash==='#/'`, "r-360-dashboard", 20*time.Second)
		tab.clearAgentOrigin()
	}

	tab.setViewport(412, 915)
	tab.settle(400 * time.Millisecond)
	tab.shot("r10-dashboard-412")
	if len(framed) > 1 {
		sb := framed[1]
		tab.setAgentOrigin(sb.AgentWebPort)
		tab.call(fmt.Sprintf(`(function(){location.hash='#/s/%s/assistant';return 'OK';})()`, sb.ID), "r-412-assistant")
		tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "r-412-loaded", 60*time.Second)
		tab.settle(1200 * time.Millisecond)
		tab.shot("r11-assistant-412")
		tab.call(`(function(){location.hash='#/';return 'OK';})()`, "r-412-leave")
		tab.waitExpr(`location.hash==='#/'`, "r-412-dashboard", 20*time.Second)
		tab.clearAgentOrigin()
	}

	// Landscape phone (review round 3 polish #2): the ≤899px breakpoint also
	// covers landscape phones and small tablets — capture the strip + framed
	// agent there so the evidence set matches the breakpoint story.
	tab.setViewport(844, 390)
	tab.settle(600 * time.Millisecond)
	tab.shot("r12-dashboard-landscape")
	if len(framed) > 0 {
		sb := framed[0]
		tab.setAgentOrigin(sb.AgentWebPort)
		tab.call(fmt.Sprintf(`(function(){location.hash='#/s/%s/assistant';return 'OK';})()`, sb.ID), "r-landscape-assistant")
		tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "r-landscape-loaded", 60*time.Second)
		tab.settle(1200 * time.Millisecond)
		tab.shot("r13-assistant-landscape")
		tab.call(`(function(){location.hash='#/';return 'OK';})()`, "r-landscape-leave")
		tab.waitExpr(`location.hash==='#/'`, "r-landscape-dashboard", 20*time.Second)
		tab.clearAgentOrigin()
	}

	tab.setViewport(390, 844)
	tab.settle(1 * time.Second)
	tab.checkAirGap()
	tab.checkNoDialogs()
}