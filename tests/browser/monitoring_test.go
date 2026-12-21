// monitoring_test.go — TestMonitoringPage: the VM-free browser acceptance
// scenario for the Monitoring destination, its chart/health/retention
// surfaces, and the sandbox Usage card + history modal.
//
// Fixture: seeded fake alpha (running sleep process whose /proc cmdline
// satisfies vm.Running) + stopped beta + a deterministic
// <stateDir>/monitoring/samples.jsonl history (10 samples ending 5s before
// now, one omitted host CPU sample to pin the chart gap, last sample values
// pinned exactly). No VM ever boots and no sandbox lifecycle verb is POSTed.
package browser

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"
)

const monitoringPass = "household-e2e-monitoring-pass"

// writeMonitoringFixture writes the deterministic resource-history fixture
// consumed by the daemon monitor at startup (and by the visual gallery).
func writeMonitoringFixture(t *testing.T, stateDir, alphaID, betaID string) {
	t.Helper()
	const (
		giB       = int64(1024 * 1024 * 1024)
		sampleCnt = 10
	)
	now := time.Now()
	var lines []byte
	for i := 0; i < sampleCnt; i++ {
		// Oldest first; the last sample is 5s before now.
		age := time.Duration(sampleCnt-1-i)*10*time.Second + 5*time.Second
		ts := now.Add(-age).Unix()
		host := map[string]any{
			"memUsedBytes":      6 * giB,
			"memTotalBytes":     16 * giB,
			"memAvailableBytes": 10 * giB,
			"diskUsedBytes":     40 * giB,
			"diskTotalBytes":    100 * giB,
			"diskFreeBytes":     60 * giB,
			"load1":             0.42,
			"load5":             0.31,
			"load15":            0.25,
		}
		// The 5th-from-last sample omits host cpuPct: the CPU chart must
		// break into two path segments (a gap, never a zero).
		if i != 5 {
			host["cpuPct"] = 20
		}
		sample := map[string]any{
			"t":    ts,
			"host": host,
			"sandboxes": map[string]any{
				alphaID: map[string]any{
					"running":   true,
					"cpuPct":    12,
					"memBytes":  2 * giB,
					"diskBytes": 3 * giB,
				},
				betaID: map[string]any{
					"running":   false,
					"cpuPct":    0,
					"memBytes":  0,
					"diskBytes": 1 * giB,
				},
			},
		}
		raw, err := json.Marshal(sample)
		if err != nil {
			t.Fatalf("marshal monitoring fixture sample: %v", err)
		}
		lines = append(lines, raw...)
		lines = append(lines, '\n')
	}
	dir := filepath.Join(stateDir, "monitoring")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatalf("mkdir monitoring fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "samples.jsonl"), lines, 0600); err != nil {
		t.Fatalf("write monitoring fixture: %v", err)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func retentionOnDisk(stateDir string) int {
	raw, err := os.ReadFile(filepath.Join(stateDir, "config.json"))
	if err != nil {
		return -1
	}
	var doc struct {
		Days int `json:"monitoring_retention_days"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return -1
	}
	return doc.Days
}

func TestMonitoringPage(t *testing.T) {
	gate(t)

	var seed *fakeSandboxSeed
	fix := startFixtureWithOptions(t, "monitoring", &modelCfg{}, fixtureOptions{
		BeforeDaemon: func(stateDir string, panelPort int) error {
			s, err := seedFakeSandboxes(t, stateDir)
			if err != nil {
				return err
			}
			writeMonitoringFixture(t, stateDir, s.Alpha.ID, s.Beta.ID)
			seed = s
			return nil
		},
	})
	defer fix.teardown()
	defer seed.cleanup()
	fix.bootstrapPassphrase(t, monitoringPass)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	// ------------------------------ sign in --------------------------------
	tab.navigate(fix.baseURL + "/")
	tab.signInUI(monitoringPass)
	tab.waitForShellAuthed("true")
	tab.wantText("Your sandboxes", "m-dashboard")

	// ------------------------------ navigation -----------------------------
	nav := tab.jsStr(`(function(){var a=document.querySelector('a.nav-link[href="#/monitoring"]');if(!a)return 'NOLINK';var order=Array.from(document.querySelectorAll('#sidebar-nav > a.nav-link')).map(function(x){return x.getAttribute('href');}).join(',');return norm(a.textContent)+'|'+String(a.closest('#sidebar-nav')!==null)+'|'+order;})()`)
	if nav != "Monitoring|true|#/,#/monitoring,#/server" {
		t.Fatalf("monitoring nav = %q, want Monitoring in sidebar between Sandboxes and System Settings", nav)
	}
	tab.clickText(`a.nav-link[href="#/monitoring"]`, "Monitoring", "m-nav-monitoring")
	tab.waitExpr(`location.hash === "#/monitoring"`, "monitoring hash", 10*time.Second)
	tab.waitExpr(`(function(){var h=document.querySelector('h1.srv-title');return !!(h&&norm(h.textContent)==='Monitoring');})()`, "monitoring heading", 20*time.Second)
	if got := tab.jsStr(activeNavExpr("#/monitoring")); got != "active|page" {
		t.Fatalf("monitoring nav active marker = %q, want active|page", got)
	}
	if got := tab.jsStr(`norm(document.getElementById('context-title').textContent)`); got != "Monitoring" {
		t.Fatalf("monitoring context title = %q, want Monitoring", got)
	}

	// --------------------- health + server values + charts ------------------
	tab.waitExpr(`document.querySelectorAll('.monitor-server svg.chart-svg').length === 3`, "server charts", 20*time.Second)
	tab.waitExpr(`document.querySelectorAll('section.monitor-sandbox').length === 2`, "sandbox cards", 20*time.Second)
	tab.waitExpr(`(function(){var t=norm(document.body.innerText);return t.indexOf('Healthy')>=0 && t.indexOf('20%')>=0 && t.indexOf('6.0 GB of 16 GB')>=0 && t.indexOf('40 GB of 100 GB')>=0 && t.indexOf('0.42')>=0;})()`, "health and server values", 20*time.Second)

	chartInfo := tab.jsStr(`(function(){var s=all('.monitor-server svg.chart-svg');var bad=s.filter(function(x){var l=norm(x.getAttribute('aria-label'));return x.getAttribute('role')!=='img'||!l||l.indexOf(': ') < 0||l.indexOf(' to ') < 0||l.indexOf(', latest ') < 0;});var cpu=document.querySelector('.monitor-server svg[aria-label^="CPU % history"]');var mem=document.querySelector('.monitor-server svg[aria-label^="Memory usage % history"]');var disk=document.querySelector('.monitor-server svg[aria-label^="Disk usage % history"]');function paths(n){return n?n.querySelectorAll('path.chart-line').length:-1;}var xlabels=cpu?Array.from(cpu.querySelectorAll('text.chart-x-label')).filter(function(t){return norm(t.textContent).length>0;}).length:-1;return s.length+'|'+bad.length+'|'+paths(cpu)+'|'+paths(mem)+'|'+paths(disk)+'|'+xlabels;})()`)
	if chartInfo != "3|0|2|1|1|2" {
		t.Fatalf("server chart contract = %q, want 3 charts, 0 bad aria summaries, CPU gap split 2 paths, memory 1, disk 1, 2 time-axis labels", chartInfo)
	}
	if got := tab.jsStr(`all('section.monitor-sandbox').map(function(c){var s=c.querySelector('svg.chart-svg');return s?norm(s.getAttribute('aria-label')).split(':')[0]:'NO';}).join('|')`); got != "alpha CPU % history|beta CPU % history" {
		t.Fatalf("sandbox chart aria labels = %q, want per-sandbox identity prefixes", got)
	}

	rows := tab.jsStr(`(function(){return all('section.monitor-sandbox').map(function(c){var n=c.querySelector('.monitor-sandbox-name');var st=c.querySelector('.monitor-sandbox-status');var nums=Array.from(c.querySelectorAll('.monitor-value-number')).map(function(x){return norm(x.textContent);}).join(',');return [c.getAttribute('data-sandbox-id'),norm(n?n.textContent:''),n?n.getAttribute('href'):'',norm(st?st.textContent:''),nums,String(c.querySelectorAll('svg.chart-svg').length)].join('|');}).join(';');})()`)
	wantRows := fmt.Sprintf("%s|alpha|#/s/%s|Running|12%%,2.0 GB,3.0 GB|3;%s|beta|#/s/%s|Stopped|\u2014,\u2014,1.0 GB|3",
		alphaID, alphaID, betaID, betaID)
	if rows != wantRows {
		t.Fatalf("sandbox monitoring rows = %q, want %q", rows, wantRows)
	}
	tab.shot("mon01-monitoring")

	// --------------------- sandbox Usage card + modal -----------------------
	tab.clickText("a.monitor-sandbox-name", "alpha", "m-alpha-open")
	tab.waitExpr(fmt.Sprintf(`location.hash === "#/s/%s"`, alphaID), "alpha sandbox hash", 10*time.Second)
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='alpha');})()`, "alpha sandbox header", 20*time.Second)
	tab.waitExpr(`(function(){var cs=all('.mgmt .card-title').map(function(x){return norm(x.textContent);});var a=cs.indexOf('Add-ons'),u=cs.indexOf('Usage'),f=cs.indexOf('Files \u00b7 Activity & logs');return a>=0&&u>a&&f>u;})()`, "Usage card order", 20*time.Second)
	tab.wantText("CPU 12% \u00b7 Memory 2.0 GB \u00b7 Disk 3.0 GB", "m-usage-desc")

	tab.cardAction("Usage", "View history", "m-usage-open")
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');return !!(m&&norm(m.querySelector('.card-title').textContent)==='Usage');})()`, "Usage modal", 15*time.Second)
	tab.waitExpr(`document.querySelectorAll('.usage-charts svg.chart-svg').length === 3`, "Usage modal charts", 15*time.Second)
	tab.waitExpr(`(function(){var t=norm(document.querySelector('.usage-current').textContent);return t.indexOf('CPU 12%')>=0;})()`, "Usage modal current", 15*time.Second)
	if got := tab.jsStr(`Array.from(document.querySelectorAll('.usage-charts .monitor-chart-caption')).map(function(n){return norm(n.textContent);}).join('|')`); got != "CPU %|Memory|Disk" {
		t.Fatalf("Usage modal chart captions = %q, want CPU %%|Memory|Disk", got)
	}
	if got := tab.jsStr(`(function(){var s=document.querySelector('.usage-charts svg.chart-svg');var l=s?norm(s.getAttribute('aria-label')):'';return l.indexOf('alpha CPU % history: ')===0?'OK':'BAD:'+l;})()`); got != "OK" {
		t.Fatalf("Usage modal chart aria label = %q, want alpha-prefixed summary", got)
	}
	tab.clickText(".modal .range-chip", "30 days", "m-usage-range-30d")
	waitUntil(t, 10*time.Second, "modal 30d request", func() bool {
		return tab.requestCount("/api/monitor?window=30d") >= 1
	})
	tab.shot("mon02-usage-modal")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "Usage modal closed by Escape", 10*time.Second)

	tab.cardAction("Usage", "View history", "m-usage-reopen")
	tab.waitExpr(`!!document.querySelector('.modal')`, "Usage modal reopened", 10*time.Second)
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "m-route-home")
	tab.waitExpr(`!document.querySelector('.modal-backdrop') && location.hash === '#/'`, "Usage modal closed on route change", 10*time.Second)

	// --------------------- back to Monitoring: range + retention ------------
	tab.clickText(`a.nav-link[href="#/monitoring"]`, "Monitoring", "m-nav-monitoring-2")
	tab.waitExpr(`document.querySelectorAll('.monitor-server svg.chart-svg').length === 3`, "monitor charts again", 20*time.Second)

	tab.clickText(".range-chip", "7 days", "m-range-7d")
	waitUntil(t, 10*time.Second, "7d monitor request", func() bool {
		return tab.requestCount("/api/monitor?window=7d") >= 1
	})
	if got := tab.jsStr(`(function(){var c=document.querySelector('.range-chip.is-active');return (c?norm(c.textContent):'NONE')+'|'+String(c?c.getAttribute('aria-pressed'):'')+'|'+document.querySelectorAll('.range-chip.is-active').length;})()`); got != "7 days|true|1" {
		t.Fatalf("active range chip = %q, want 7 days|true|1", got)
	}

	// Preset round trip: 7 -> 15 -> 7.
	tab.setField("Keep history", "15")
	tab.call(`jsClick('.retention-save')`, "m-retention-save-15")
	waitUntil(t, 10*time.Second, "retention 15 persisted", func() bool {
		return retentionOnDisk(fix.stateDir) == 15
	})
	tab.wantText("History is kept for 15 days.", "m-retention-note-15")
	tab.setField("Keep history", "7")
	tab.call(`jsClick('.retention-save')`, "m-retention-save-7")
	waitUntil(t, 10*time.Second, "retention 7 restored", func() bool {
		return retentionOnDisk(fix.stateDir) == 7
	})
	tab.wantText("History is kept for 7 days.", "m-retention-note-7")

	// Custom refusal (999) + valid custom (5) + restore 7.
	tab.setField("Keep history", "custom")
	tab.waitExpr(`!document.querySelector('.retention-custom').closest('label').hidden`, "custom days visible", 10*time.Second)
	tab.setField("Custom days", "999")
	tab.call(`jsClick('.retention-save')`, "m-retention-custom-invalid")
	tab.wantText("Keep history must be a whole number of days between 1 and 365.", "m-retention-invalid")
	if got := retentionOnDisk(fix.stateDir); got != 7 {
		t.Fatalf("retention on disk after invalid custom = %d, want unchanged 7", got)
	}
	tab.setField("Custom days", "5")
	tab.call(`jsClick('.retention-save')`, "m-retention-custom-5")
	waitUntil(t, 10*time.Second, "retention 5 persisted", func() bool {
		return retentionOnDisk(fix.stateDir) == 5
	})
	tab.wantText("History is kept for 5 days.", "m-retention-note-5")
	tab.setField("Keep history", "7")
	tab.call(`jsClick('.retention-save')`, "m-retention-save-7b")
	waitUntil(t, 10*time.Second, "retention 7 restored after custom", func() bool {
		return retentionOnDisk(fix.stateDir) == 7
	})
	tab.wantText("History is kept for 7 days.", "m-retention-note-7b")

	// 10s poll must not clobber a typed custom draft.
	tab.setField("Keep history", "custom")
	tab.setField("Custom days", "12")
	before := tab.requestCount("/api/monitor?window=")
	waitUntil(t, 15*time.Second, "10s monitor poll", func() bool {
		return tab.requestCount("/api/monitor?window=") > before
	})
	if got := tab.jsStr(`(function(){return fieldValue('Keep history')+'|'+fieldValue('Custom days');})()`); got != "custom|12" {
		t.Fatalf("poll clobbered custom retention draft: %q, want custom|12", got)
	}
	tab.setField("Keep history", "7")

	// ------------------------------ phone 390x844 ----------------------------
	tab.setViewport(390, 844)
	tab.waitExpr(`document.querySelectorAll('.monitor-server svg.chart-svg').length === 3`, "phone monitor charts", 20*time.Second)
	if got := tab.jsStr(`(function(){return String(document.documentElement.scrollWidth <= window.innerWidth + 1);})()`); got != "true" {
		t.Fatalf("monitoring page overflows horizontally at 390px: %s", got)
	}
	if got := tab.jsStr(`(function(){var c=document.querySelector('.monitor-controls');if(!c)return 'NOCONTROLS';var r=c.getBoundingClientRect();return (r.width>0&&r.height>0)?'VISIBLE':'HIDDEN';})()`); got != "VISIBLE" {
		t.Fatalf("monitoring controls not visible on phone: %s", got)
	}
	tab.shot("mon03-monitoring-phone")

	// ------------------------------ final traps ------------------------------
	tab.checkAirGap()
	tab.checkNoDialogs()
}

// TestMonitoringPageEmpty pins the honest empty/no-history states on a fresh
// VM-free fixture (no sandboxes, no history): the daemon's linked monitor
// interval is long enough that no first sample arrives during the scenario.
func TestMonitoringPageEmpty(t *testing.T) {
	gate(t)
	fix := startFixtureWithOptions(t, "monitoring-empty", &modelCfg{}, fixtureOptions{})
	defer fix.teardown()
	fix.bootstrapPassphrase(t, monitoringPass)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	tab.navigate(fix.baseURL + "/")
	tab.signInUI(monitoringPass)
	tab.waitForShellAuthed("true")
	tab.clickText(`a.nav-link[href="#/monitoring"]`, "Monitoring", "me-nav-monitoring")
	tab.waitExpr(`location.hash === "#/monitoring"`, "empty monitoring hash", 10*time.Second)
	tab.waitExpr(`(function(){var t=norm(document.body.innerText);return t.indexOf('Collecting the first sample\u2026')>=0 && t.indexOf('No sandboxes yet.')>=0;})()`, "monitoring empty states", 20*time.Second)
	if got := tab.jsStr(`Array.from(document.querySelectorAll('.monitor-server .monitor-value-number')).map(function(n){return norm(n.textContent);}).join(',')`); got != "\u2014,\u2014,\u2014,\u2014" {
		t.Fatalf("empty server values = %q, want all em dashes", got)
	}
	if got := tab.jsStr(`(function(){var e=all('.monitor-server .chart-empty');if(e.length!==3)return 'COUNT:'+e.length;return e.every(function(x){return norm(x.textContent)==='No history in this range.';})?'OK':'BAD';})()`); got != "OK" {
		t.Fatalf("empty chart states = %q, want 3 honest empty lines", got)
	}
	if got := tab.jsStr(`String(all('section.monitor-sandbox').length)`); got != "0" {
		t.Fatalf("empty fixture rendered %s sandbox cards, want 0", got)
	}
	tab.shot("mon04-monitoring-empty")
	tab.checkAirGap()
	tab.checkNoDialogs()
}
