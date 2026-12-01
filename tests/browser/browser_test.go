// Scenario files for the web panel browser e2e (Plan C Task 10, decision 10).
//
// Ordering contract (controller runs the whole suite in ONE process, no
// -run filtering of (b)/(c) apart):
//
//	(a) TestFirstRunSetup      — VM-free  (I run it myself)
//	(b) TestCreateWizardLive   — boots ONE 4 GB sandbox VM (compile-only here)
//	(c) TestSandboxPageFlows   — drives (b)'s still-running sandbox (same fixture, same process)
//	(d) TestServerPageFlows    — VM-free  (I run it myself)
//
// Go runs tests in source order, so (b) seeds the package-level vmFixture +
// vmSandboxID that (c) requires; (c) fails loudly if it was run without (b).
// The shared VM fixture is torn down by TestMain, after the last scenario.
//
// VM-free scenarios NEVER seed a golden image and never POST a sandbox verb,
// so no VM can boot from them — the acceptance runs (a)/(d) stay safe on a
// memory-tight host.
package browser

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	vmPass        = "household-e2e-wizard-pass"
	wizardSandbox = "e2e-browser"
	// xssFileName is THE file-name XSS pin: guest-authored names must render
	// as text (the dialog trap in helpers.go fires if any alert() runs, and
	// the img-count check proves no node was parsed).
	xssFileName = `<img src=x onerror=alert(1)>.png`
)

// Shared between (b) and (c) — same process only, by design.
var (
	vmFixture   *fixture
	vmSandboxID string
)

func TestMain(m *testing.M) {
	if !enabled() {
		fmt.Println("browser e2e SKIPPED: set ASB_BROWSER_E2E=1 to run this suite (see tests/browser/README.md).")
		fmt.Println("VM scenarios (b)/(c) additionally need ASB_GOLDEN_FROM=<built state dir> and MemAvailable >= 5500 MB.")
		os.Exit(0)
	}
	bin, err := buildDaemon()
	if err != nil {
		fmt.Fprintln(os.Stderr, "browser e2e: building agentsandboxd failed:", err)
		os.Exit(1)
	}
	daemonBinary = bin
	runID = time.Now().UTC().Format("20060102-150405Z")
	// Teardown is deferred, not inline: a test panic must not leave a
	// running 4 GB VM plus its fixture dir behind (the t.Cleanup safety
	// net in (b) fires on panic/failure inside the test, since Go >=1.14
	// runs cleanups even when a test panics; this catches a fixture that
	// outlived a clean-but-failed run).
	code := func() int {
		defer func() {
			if vmFixture != nil {
				fmt.Println("browser e2e: tearing down the shared VM fixture")
				vmFixture.teardown()
				vmFixture = nil
			}
			_ = os.RemoveAll(filepath.Dir(daemonBinary))
		}()
		return m.Run()
	}()
	os.Exit(code)
}

// ------------------------- (a) first-run setup ---------------------------

// TestFirstRunSetup walks the whole first-boot story on a cold daemon:
// sign-in screen (with its honest "Set up this server" door) → the setup
// screen's model endpoint against the stub → passphrase set → the This-server
// checklist with its three honest states (no golden image, live model probe,
// passphrase done). Every http(s) request the page made must have stayed on
// the panel origin (the air-gap rule).
func TestFirstRunSetup(t *testing.T) {
	gate(t)
	fix := startFixture(t, "first-run", nil) // cold: no config.json, no passphrase, no golden
	defer fix.teardown()

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	tab.navigate(fix.baseURL + "/")
	// The guest sign-in screen. On a COLD first visit (no cookie ever) the
	// panel shows its plain entry copy — nothing has "ended" — and the
	// "The session ended. Sign in again." line is pinned ABSENT (it may
	// only appear after a session this visit actually died). Pinned both
	// ways, plus the first-run entry link below the note that the rest of
	// the scenario walks through.
	tab.wantText("Setting up this server for the first time?", "a-signin-screen")
	tab.wantText("This is the home-server panel. Enter the household passphrase.", "a-cold-note")
	tab.wantAbsent("The session ended. Sign in again.", "a-cold-no-ended-note", 3*time.Second)
	tab.shot("a01-signin")
	tab.shot("cold-signin")

	// Task 2's behavior: a guest lands on SIGN-IN first; the setup screen is
	// reached through its own link.
	tab.clickText("a", "Set up this server", "a-to-setup")
	tab.wantText("Nothing is configured on this server yet.", "a-first-run-screen")
	tab.shot("a02-first-run")

	tab.setField("Host", "127.0.0.1")
	tab.setField("Port", strconv.Itoa(fix.stubPort))
	tab.setField("API key (optional)", "test-key")
	tab.shot("a03-first-run-filled")
	tab.clickText("button", "Test connection", "a-test-connection")
	// first-run.js's own honest green sentence (save-then-probe):
	tab.wantTextTimeout("Reached the model endpoint.", "a-model-reached", 30*time.Second)
	tab.shot("a04-model-reached")

	tab.setField("Household passphrase", "household-e2e-first-run")
	tab.setField("Repeat passphrase", "household-e2e-first-run")
	tab.shot("a05-passphrase-entered")
	tab.clickText("button", "Set passphrase", "a-set-passphrase")

	// afterSetup lands on #/server — the checklist. Cards render top-down.
	tab.wantTextTimeout("System image", "a-land-checklist", 30*time.Second)
	if got := tab.jsStr(`norm(document.querySelector('.srv-title') ? document.querySelector('.srv-title').textContent : '')`); got != "This server" {
		t.Fatalf("first-run did not land on the This-server page (h1: %q)", got)
	}
	// System image card: the honest absent-golden state (nothing was seeded).
	tab.wantText("No system image yet — a sandbox cannot start until one is built. A build takes 15–25 minutes.", "a-golden-honest")
	// The model card's live probe answers against the stub: 2 canned models.
	tab.wantTextTimeout("Answers · 2 models listed.", "a-model-probe", 30*time.Second)
	// The checklist dots: system image hollow (not set), passphrase filled.
	if ok := tab.js(`(function(){var c=cardByTitle('System image');var d=c&&c.querySelector('.status-dot');return d?d.classList.contains('is-stopped'):false;})()`); ok != true {
		t.Fatal(`System image card is not showing the hollow "not yet built" dot`)
	}
	if ok := tab.js(`(function(){var c=cardByTitle('Household passphrase');var d=c&&c.querySelector('.status-dot');return d?d.classList.contains('is-live'):false;})()`); ok != true {
		t.Fatal(`Household passphrase card is not showing the done dot`)
	}
	tab.wantText("The one password for this page", "a-passphrase-card")
	tab.shot("a06-checklist")

	// (a) is the full first-run render: the air-gap pin and the JS-dialog
	// tripwire ride every scenario, not just (c).
	tab.checkAirGap()
	tab.checkNoDialogs()
}

// ----------------------- (b) create wizard, live VM ----------------------

// TestCreateWizardLive is VM-bound: it creates one 4 GB OpenCode sandbox for
// real (golden image hardlinked in from ASB_GOLDEN_FROM). It doubles as the
// reload-resilience pin: reload the page mid-create, land on the dashboard,
// and the job chip "Setting up…" re-attaches purely from state.jobs.
//
// Self-gates before touching anything expensive: MemAvailable and the
// golden seed — both fail loudly, naming the cause, never a soft skip.
func TestCreateWizardLive(t *testing.T) {
	gate(t)
	mb, err := memAvailableMB()
	if err != nil {
		t.Fatalf("read MemAvailable: %v", err)
	}
	if mb < vmMemFloorMB {
		t.Fatalf("MemAvailable %d MB < %d — controller must free host memory before VM scenarios", mb, vmMemFloorMB)
	}

	// The wizard needs the endpoint before the page asks for its model list,
	// so this fixture pre-writes config.json (the only scenario class that
	// needs it before boot).
	fix := startFixture(t, "wizard", &modelCfg{key: "test-key"})
	vmFixture = fix // survives this test for (c); TestMain tears it down
	// Safety net: if (b) fails or panics, (c) cannot proceed and the shared
	// fixture must not outlive the run (a live 4 GB VM otherwise). Go
	// >= 1.14 runs t.Cleanup even when a test panics — this reaps the VM
	// before the process dies; the TestMain defer covers clean-but-failed.
	t.Cleanup(func() {
		if t.Failed() && vmFixture != nil {
			fmt.Println("browser e2e: scenario (b) failed — tearing down the shared VM fixture now")
			vmFixture.teardown()
			vmFixture = nil
			vmSandboxID = ""
		}
	})
	seedGolden(t, fix.stateDir)
	fix.bootstrapPassphrase(t, vmPass)
	fix.clientSignIn(t) // the Go-side polling session (the browser has its own)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	tab.navigate(fix.baseURL + "/")
	tab.signInUI(vmPass)
	tab.wantText("No sandboxes yet.", "b-dashboard-empty")
	tab.shot("b01-dashboard-empty")

	tab.clickText("a", "+ New sandbox", "b-open-wizard")
	tab.wantText("Step 1 of 5 — Name", "b-step1")

	// XSS pin at the name gate: the slug rules refuse the injection inline.
	tab.setField("Sandbox name", "<img src=x>")
	tab.clickText("button", "Next", "b-step1-next-xss")
	tab.wantText("Use letters, digits, spaces or hyphens, and a letter or digit at each end.", "b-name-refused")
	if n := tab.js(`document.querySelectorAll('img').length`); fmt.Sprint(n) != "0" {
		t.Fatalf("an <img> node was parsed while typing the injection name (count %v)", n)
	}
	tab.shot("b02-name-refused")

	tab.setField("Sandbox name", wizardSandbox)
	tab.clickText("button", "Next", "b-step1-next")
	tab.wantText("Step 2 of 5 — Pick your assistant", "b-step2")
	tab.wantText("A coding agent made for software development.", "b-step2-copy")
	tab.pickTile("OpenCode")
	tab.shot("b03-assistant")
	tab.clickText("button", "Next", "b-step2-next")

	tab.wantText("Step 3 of 5 — Internet", "b-step3")
	tab.wantText("Nothing but the model (default)", "b-step3-copy")
	tab.pickTile("Nothing but the model (default)")
	tab.shot("b04-internet")
	tab.clickText("button", "Next", "b-step3-next")

	tab.wantText("Step 4 of 5 — Sizing", "b-step4")
	tab.wantText("4 GB · suits most work", "b-step4-tile")
	tab.pickTile("Standard")
	// The model select reads the live endpoint probe: both stub models show.
	deadline := time.Now().Add(30 * time.Second)
	for {
		v, err := tab.jsErr(`(function(){var o=fieldOptionLabels('Model');return o?o:[];})()`)
		if err == nil {
			if opts, ok := v.([]any); ok && len(opts) == 2 {
				break
			}
		}
		if time.Now().After(deadline) {
			b, _ := tab.jsErr(`(function(){var o=fieldOptionLabels('Model');return JSON.stringify(o);})()`)
			t.Fatalf("the model select never offered the 2 stub models (got %v)", b)
		}
		time.Sleep(300 * time.Millisecond)
	}
	if got := tab.jsStr(`JSON.stringify(fieldOptionLabels('Model'))`); !strings.Contains(got, stubModelA) || !strings.Contains(got, stubModelB) {
		t.Fatalf("model select options: %s", got)
	}
	tab.setField("Model", stubModelB)
	if got := tab.jsStr(`fieldValue('Model')`); got != stubModelB {
		t.Fatalf("model select did not take %s (value %q)", stubModelB, got)
	}
	if got := tab.jsStr(`fieldValue('Folder writes')`); got != "rw" {
		t.Fatalf("folder writes default = %q, want rw (assistant may change files)", got)
	}
	tab.shot("b05-sizing")
	tab.clickText("button", "Next", "b-step4-next")

	tab.wantText("Step 5 of 5 — Add-ons", "b-step5")
	tab.wantText("Nothing needed here? Leave everything off — you can add add-ons later from the sandbox page.", "b-step5-copy")
	if got := tab.jsStr(`(function(){var p=document.querySelector('button.pill');return p?norm(p.textContent):'';})()`); got != "Off ▾" {
		t.Fatalf("docker add-on pill = %q, want %q", got, "Off ▾")
	}
	tab.shot("b06-addons")
	tab.clickText("button", "Create sandbox", "b-create")

	// The in-view progress phase (same-view long-action pattern).
	tab.wantTextTimeout("Creating "+wizardSandbox, "b-progress-header", 30*time.Second)
	tab.wantTextTimeout("Usually takes under a minute. You can leave this page; it keeps working.", "b-progress-caption", 10*time.Second)
	tab.shot("b07-progress")

	// Reload-resilience pin (decision 2): reload mid-job, then land on the
	// dashboard — the chip re-attaches purely from state.jobs.
	tab.reload()
	tab.navigate(fix.baseURL + "#/")
	tab.wantTextTimeout("Setting up", "b-reload-chip", 30*time.Second)
	tab.shot("b08-reload-chip")

	// Go-side truth: wait for the create job to land RUNNING (8 min cap).
	sb := fix.waitSandboxStatus(t, wizardSandbox, "on", 8*time.Minute)
	vmSandboxID = sb.ID

	// The dashboard card: RUNNING + the oversized Open assistant (NOT
	// clicked — the agent UI on port 9090+slot is out of scope here).
	tab.wantTextTimeout("RUNNING · opencode", "b-card-running", 3*time.Minute)
	tab.wantText("Open assistant", "b-open-assistant")
	tab.shot("b09-card-running")

	// The sandbox stays running on purpose: scenario (c) drives it.
	tab.checkAirGap()
	tab.checkNoDialogs()
}

// ----------------------- (c) sandbox page flows --------------------------

// TestSandboxPageFlows must run in the SAME PROCESS after (b) (see the file
// header): it drives the sandbox (b) created. The header Restart verb
// (running-only) early in the walk, password reveal/hide, the file name XSS
// pin end-to-end, download href encoding, delete-confirm copy, the log
// tails, and the Stop/Start verbs through their verbatim modals.
func TestSandboxPageFlows(t *testing.T) {
	gate(t)
	if vmFixture == nil || vmSandboxID == "" {
		t.Fatalf("scenario (c) requires scenario (b) in the same process (order a,b,c,d — run the suite without a -run filter that drops (b))")
	}
	fix := vmFixture
	fix.clientSignIn(t) // the Go polling session may be new to this test

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	tab.navigate(fix.baseURL + "/")
	tab.signInUI(vmPass)
	tab.wantText("RUNNING · opencode", "c-card-running-seen")
	// Enter the sandbox page via the dashboard card's name link.
	tab.clickTextLike("a", wizardSandbox, "c-open-card")
	tab.wantTextTimeout("Stop sandbox", "c-sandbox-page", 30*time.Second)
	tab.shot("c01-sandbox-page")

	// Restart (task 11): the header's outline verb, rendered ONLY while the
	// sandbox runs (a stopped sandbox has Start, not Restart). Pin the
	// honest title attribute and the outline variant BEFORE the click,
	// click it, and watch the job strip narrate the bounce ("Restarting
	// e2e-browser…" — the same Stop+Run job a settings PATCH rides). Then
	// wait for RUNNING through state truth (Go poll: status on AND no live
	// job for the sandbox; typically ~1–2 min, bounded like the dashboard
	// Start wait), and pin the page header back to RUNNING with the strip
	// gone. Clicking early — before the files flow — keeps the bounce off
	// the critical path of every later step.
	if got := tab.jsStr(`(function(){var b=matchEl(Array.from(document.querySelectorAll('.sb-head button')),'Restart',false);return b?b.className+'|'+String(b.getAttribute('title')):'NOBTN';})()`); !strings.Contains(got, "btn-outline") || !strings.Contains(got, "Restarts the assistant. Nothing is lost.") {
		t.Fatalf(`the header Restart verb is missing or wrong (class|title = %q, want btn-outline + "Restarts the assistant. Nothing is lost.")`, got)
	}
	tab.clickText("button", "Restart", "c-restart-click")
	tab.wantTextTimeout("Restarting "+wizardSandbox+"…", "c-restart-strip", 30*time.Second)
	fix.waitSandboxStatus(t, wizardSandbox, "on", 3*time.Minute)
	restartBackDeadline := time.Now().Add(30 * time.Second)
	for {
		if ok := tab.js(`(function(){var s=document.querySelector('.sb-status.is-running');return !!(s&&norm(s.textContent)==='RUNNING')&&!document.querySelector('.job-strip');})()`); ok == true {
			break
		}
		if time.Now().After(restartBackDeadline) {
			tab.shot("FAILED-c-restart-back")
			t.Fatal(`the sandbox page header never showed RUNNING again after the restart job finished`)
		}
		time.Sleep(500 * time.Millisecond)
	}
	tab.shot("c01b-restarted")

	// Ready gate for every cardAction below: "Docker: off" only renders
	// once the DETAIL DTO has arrived (the thin state row has no addons).
	// Without this wait, cardClick can land on the first paint where the
	// view disabled every verb (busy || !ready) — a disabled button is a
	// silent no-op for el.click() (run 7 failure; cardClick now reports
	// DISABLED instead).
	tab.wantTextTimeout("Docker: off", "c-detail-ready", 30*time.Second)

	// Password card: Reveal shows a real mono value, Hide re-blurs.
	if txt := tab.jsStr(`cardText('Password')`); !strings.Contains(txt, "••••••••••••") {
		t.Fatalf("password card starts as %q, want the dotted blur", txt)
	}
	tab.cardAction("Password", "Reveal", "c-reveal")
	revealed := ""
	deadline := time.Now().Add(15 * time.Second)
	for {
		revealed = tab.jsStr(`(function(){var c=cardByTitle('Password');var d=c&&c.querySelector('.card-desc, .mono-value');return d?norm(d.textContent):'';})()`)
		if revealed != "" && !strings.Contains(revealed, "•") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Reveal never showed the password (card text stayed %q)", revealed)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(revealed) < 4 {
		t.Fatalf("revealed password looks too short: %q", revealed)
	}
	// NOTE: this screenshot contains a generated (throwaway-VM) password by
	// design — the fixture dies with the run. See the task report.
	tab.shot("c02-password-revealed")
	tab.cardAction("Password", "Hide", "c-hide")
	tab.wantTextTimeout("••••••••••••", "c-hidden-again", 10*time.Second)

	// Files: the literal XSS name must upload, LIST AS TEXT, download by
	// encoded href, and delete behind a confirm that names it.
	tab.cardAction("Files · Activity & logs", "Open", "c-open-files")
	tab.wantTextTimeout("Upload", "c-files-toolbar", 30*time.Second)
	tmp := t.TempDir()
	filePath := filepath.Join(tmp, xssFileName)
	if err := os.WriteFile(filePath, []byte("asb task-10 xss pin bytes\n"), 0600); err != nil {
		t.Fatalf("write upload file: %v", err)
	}
	tab.setUploadFiles(`input[type=file]`, []string{filePath})
	tab.wantTextTimeout("Uploaded "+xssFileName+".", "c-upload-note", 30*time.Second)
	if ok := tab.js(fmt.Sprintf(`all('.file-name').some(function(n){return n.textContent === %s;})`, q(xssFileName))); ok != true {
		b, _ := tab.jsErr(`all('.file-name').map(function(n){return n.textContent;}).join('|')`)
		t.Fatalf("the listing does not carry the literal name as a text node (names: %v)", b)
	}
	// The XSS pin's teeth: no <img> node was ever parsed, and no dialog fired.
	if n := tab.js(`document.querySelectorAll('img').length`); fmt.Sprint(n) != "0" {
		t.Fatalf("the file name parsed as markup: %d <img> nodes on the files page", n)
	}
	tab.checkNoDialogs()
	tab.shot("c03-xss-file-listed")

	// Download href: the WHOLE rel path rides as one form-urlencoded value
	// (URLSearchParams semantics — spaces as +, punctuation percented).
	href := tab.jsStr(`(function(){var a=document.querySelector('a[download]');return a?a.getAttribute('href'):null;})()`)
	wantQuery := "path=" + formEncodeQueryValue(xssFileName)
	if !strings.Contains(href, wantQuery) {
		t.Fatalf("download href %q does not carry the encoded name (%s)", href, wantQuery)
	}
	if !strings.Contains(href, "/files/content?") {
		t.Fatalf("download href %q is not the content route", href)
	}
	tab.shot("c04-download-href")

	// Delete: the confirm modal names the file verbatim (textContent).
	tab.clickText("button", "Delete", "c-open-delete-modal")
	tab.wantTextTimeout("Removes "+xssFileName+" from the folder. This cannot be undone.", "c-delete-modal", 10*time.Second)
	tab.shot("c05-delete-modal")
	tab.modalClick("Delete", "c-confirm-delete")
	tab.wantTextTimeout("Nothing here yet. Upload a file to share it with the assistant.", "c-listing-empty", 30*time.Second)
	tab.shot("c06-listing-empty")

	// Logs: the boot console must be there and non-trivial; Refresh is a
	// real pin — the request audit proves the click re-fetched
	// GET .../logs (a second matching request lands within 3 s; the view's
	// 10 s auto-refresh is the only other source of that URL, so a hit in
	// this window is button-driven).
	tab.clickText("a", "Activity & logs", "c-open-logs")
	tab.wantTextTimeout("System startup", "c-log-tab", 30*time.Second)
	tabs := tab.js(`document.querySelectorAll('.log-tab').length`)
	if fmt.Sprint(tabs) == "0" {
		t.Fatal("no log tabs rendered")
	}
	if n := tab.js(`(function(){var b=document.querySelector('.logs-tail');return b?b.textContent.length:0;})()`); !(n.(float64) > 50) {
		t.Fatalf("boot console log length = %v, want > 50", n)
	}
	tab.shot("c07-logs")
	beforeLogsGETs := tab.requestCount("/logs")
	tab.clickText("button", "Refresh", "c-logs-refresh")
	refreshDeadline := time.Now().Add(3 * time.Second)
	for tab.requestCount("/logs") < beforeLogsGETs+1 {
		if time.Now().After(refreshDeadline) {
			tab.shot("FAILED-c-logs-refresh")
			t.Fatalf("Refresh issued no second GET .../logs (count stayed %d; audit had %d requests)",
				beforeLogsGETs, tab.requestCount(""))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if n := tab.js(`(function(){var b=document.querySelector('.logs-tail');return b?b.textContent.length:0;})()`); !(n.(float64) > 50) {
		t.Fatalf("after Refresh, boot console log length = %v, want > 50", n)
	}
	tab.shot("c08-logs-refreshed")

	// Home-backup restore (spec: home backups are "restorable from the
	// sandbox page"). Seed two honest archives where the homeBackups route
	// reads them (stateDir/instances/<id>/home-backups/<stamp>.tar.gz —
	// exact PathsFor shape; bytes are irrelevant, the pin is the LISTING
	// and the gate). Then, with the sandbox RUNNING, pin: both names render
	// as text, newest first (the handler's reverse sort reaches the DOM),
	// the honest stop-first gate note shows, and — the pin the first cut
	// shipped INVERTED and unexercised — choosing a radio does NOT arm
	// Restore while running (the route 409s a live sandbox). Restore is
	// never clicked here; the armed side is pinned at the very end of (c),
	// after the final stop. The empty-state literal from the first cut
	// cannot coexist with seeded files on this sandbox — that copy stays
	// reviewer-read; listing + gate polarity is the live pin.
	olderBackup := "2026-01-02T15-04-05Z.tar.gz"
	newerBackup := "2026-01-02T15-04-06Z.tar.gz"
	hbDir := filepath.Join(fix.stateDir, "instances", vmSandboxID, "home-backups")
	if err := os.MkdirAll(hbDir, 0700); err != nil {
		t.Fatalf("seed home-backups dir: %v", err)
	}
	for _, name := range []string{olderBackup, newerBackup} {
		if err := os.WriteFile(filepath.Join(hbDir, name), []byte("asb e2e home-backup seed\n"), 0600); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	tab.call(`jsClick('.back-link')`, "c-back-for-restore")
	tab.wantTextTimeout("Stop sandbox", "c-at-sandbox-page", 30*time.Second)
	tab.wantTextTimeout("Docker: off", "c-restore-detail-ready", 30*time.Second)
	tab.cardAction("Reset to clean state", "Restore a backup", "c-open-restore-modal")
	tab.wantTextTimeout(newerBackup, "c-restore-list-newer", 10*time.Second)
	tab.wantTextTimeout(olderBackup, "c-restore-list-older", 10*time.Second)
	if ok := tab.js(fmt.Sprintf(`(function(){var m=document.querySelector('.modal');var ls=m?Array.from(m.querySelectorAll('.img-row span')).map(function(s){return norm(s.textContent);}):[];return ls.length===2&&ls[0]===%s&&ls[1]===%s;})()`, q(newerBackup), q(olderBackup))); ok != true {
		listed := tab.jsStr(`Array.from(document.querySelectorAll('.modal .img-row span')).map(function(s){return s.textContent;}).join('|')`)
		t.Fatalf("the restore modal does not list %s then %s as text (rows: %q)", newerBackup, olderBackup, listed)
	}
	tab.wantTextTimeout("Stop the sandbox before restoring.", "c-restore-stop-note", 10*time.Second)
	if dis := tab.jsStr(`(function(){var m=document.querySelector('.modal');var b=m?matchEl(Array.from(m.querySelectorAll('button')),'Restore',false):null;return b?String(b.disabled):'NOBTN';})()`); dis != "true" {
		t.Fatalf(`Restore is not disabled before any choice while the sandbox runs (disabled=%q, want "true")`, dis)
	}
	tab.call(`(function(){document.querySelector('.modal .img-row input[type=radio]').click();return 'OK';})()`, "c-choose-while-running")
	if dis := tab.jsStr(`(function(){var m=document.querySelector('.modal');var b=m?matchEl(Array.from(m.querySelectorAll('button')),'Restore',false):null;return b?String(b.disabled):'NOBTN';})()`); dis != "true" {
		tab.shot("FAILED-c-restore-gate-running")
		t.Fatalf(`choosing a backup armed Restore WHILE THE SANDBOX RUNS (disabled=%q, want "true" — the route 409s a live restore)`, dis)
	}
	tab.shot("c08b-restore-gated-running")
	tab.modalClick("Cancel", "c-close-restore-modal")
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-restore-modal-open")
			t.Fatal("the restore modal did not close on Cancel")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Stop through the amber card's verbatim modal. (No back-click here:
	// the restore step above ended on the sandbox page, not the logs page.)
	tab.wantText("The assistant goes offline. Nothing is lost.", "c-stop-card-copy")
	tab.cardAction("Stop sandbox", "Stop", "c-open-stop-modal")
	if cls := tab.jsStr(`modalClass()`); !strings.Contains(cls, "card-amber") {
		t.Fatalf("stop modal is not the amber card variant (class %q)", cls)
	}
	tab.shot("c09-stop-modal")
	tab.modalClick("Stop", "c-confirm-stop")
	tab.wantTextTimeout("Stopping "+wizardSandbox, "c-stop-strip", 30*time.Second)
	fix.waitSandboxStatus(t, wizardSandbox, "off", 3*time.Minute)
	tab.wantTextTimeout("STOPPED", "c-page-stopped", 30*time.Second)
	tab.shot("c10-stopped")

	// Start again from the DASHBOARD (Start lives there), then pin RUNNING.
	tab.navigate(fix.baseURL + "#/")
	tab.wantTextTimeout("STOPPED · opencode", "c-dash-stopped", 30*time.Second)
	tab.shot("c11-dash-stopped")
	tab.clickText("button", "Start", "c-dash-start")
	tab.wantTextTimeout("Starting", "c-start-chip", 30*time.Second)
	fix.waitSandboxStatus(t, wizardSandbox, "on", 5*time.Minute)
	tab.wantTextTimeout("RUNNING · opencode", "c-running-again", 2*time.Minute)
	tab.shot("c12-started-again")

	// Final stop (teardown hygiene, not a UI pin — the Stop verb was pinned
	// through its modal above): Go-side job, then the dashboard proves it.
	if err := fix.postJobQuiet("/api/sandboxes/"+url.PathEscape(vmSandboxID)+"/stop", nil, 3*time.Minute); err != nil {
		t.Errorf("final stop: %v", err)
	}
	tab.reload()
	tab.wantTextTimeout("STOPPED · opencode", "c-final-stopped", 30*time.Second)
	tab.shot("c13-final-stopped")

	// Restore gate, LEGAL side: with the sandbox stopped (as it is now —
	// that final stop doubles as this setup), entering the sandbox page and
	// choosing a seeded backup ARMS Restore. It is then cancelled, NEVER
	// clicked: a live restore would boot a VM, which this scenario is not
	// authorized to do — enabling is the pin, exercising the verb is not.
	tab.navigate(fix.baseURL + "#/s/" + url.PathEscape(vmSandboxID))
	tab.wantTextTimeout("Restore a backup", "c-restore-page-reentered", 30*time.Second)
	tab.wantTextTimeout("Docker: off", "c-armed-detail-ready", 30*time.Second)
	tab.cardAction("Reset to clean state", "Restore a backup", "c-open-restore-armed-modal")
	tab.wantTextTimeout(newerBackup, "c-restore-list-armed", 10*time.Second)
	if dis := tab.jsStr(`(function(){var m=document.querySelector('.modal');var b=m?matchEl(Array.from(m.querySelectorAll('button')),'Restore',false):null;return b?String(b.disabled):'NOBTN';})()`); dis != "true" {
		t.Fatalf(`Restore should start disabled (no choice yet) even when stopped (disabled=%q)`, dis)
	}
	tab.call(`(function(){document.querySelector('.modal .img-row input[type=radio]').click();return 'OK';})()`, "c-choose-while-stopped")
	if dis := tab.jsStr(`(function(){var m=document.querySelector('.modal');var b=m?matchEl(Array.from(m.querySelectorAll('button')),'Restore',false):null;return b?String(b.disabled):'NOBTN';})()`); dis != "false" {
		tab.shot("FAILED-c-restore-armed")
		t.Fatalf(`Restore stayed disabled with the sandbox STOPPED and a backup chosen (disabled=%q, want "false")`, dis)
	}
	tab.shot("c14-restore-armed")
	tab.modalClick("Cancel", "c-close-restore-armed-modal")
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-restore-armed-modal-open")
			t.Fatal("the armed restore modal did not close on Cancel")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Site-whitelist URL tolerance (e694fd9 + b96db6a): the "Only these
	// sites" editor reduces PASTED WEB ADDRESSES to the bare host it saves,
	// because hostproxy is_allowed matches an entry as itself-or-suffix
	// (internal/net/hostproxy.go) — "https://www.bbc.co.uk/news/" must be
	// saved as exactly "bbc.co.uk" (www stripped, path/query gone). The
	// modal is CANCELLED at the end, never Saved: the draft would PATCH
	// live settings. Chips are read from the modal's own DOM (.modal scope:
	// the Internet card itself can render .chip-item once domains exist)
	// via each chip's FIRST text node — the × button is a child, not the
	// label.
	tab.cardAction("Internet access", "Change", "c-open-internet-modal")
	tab.wantText("Nothing is deleted when the internet option changes.", "c-internet-modal")
	// The modal's tiles ARE the wizard's label.wiz-tile/.tile-title
	// (columns=true only swaps the container class), so pickTile fits as-is.
	tab.pickTile("Only these sites")
	tab.wantText("+ add site", "c-sites-editor-mounted")
	chipsJS := `(function(){return JSON.stringify(all('.modal .chip-item').map(function(c){var n=c.firstChild;return norm(n?n.textContent:'');}));})()`
	wantChips := func(want, slug string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; {
			got := tab.jsStr(chipsJS)
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				tab.shot("FAILED-" + slug)
				t.Fatalf("modal chip list = %s, want exactly %s", got, want)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	tab.setField("Site address", "https://www.bbc.co.uk/news/")
	tab.modalClick("+ add site", "c-add-bbc")
	wantChips(`["bbc.co.uk"]`, "c-chips-bbc") // www STRIPPED, path gone

	tab.setField("Site address", "example.com/path?x=1")
	tab.modalClick("+ add site", "c-add-example-path")
	wantChips(`["bbc.co.uk","example.com"]`, "c-chips-two") // path/query cut

	tab.setField("Site address", "https://example.com")
	tab.modalClick("+ add site", "c-add-example-dup")
	// Dedup speaks on the EXTRACTED value: the bare re-paste collides with
	// the saved "example.com" chip.
	tab.wantText("That site is already on the list.", "c-add-dup-refused")
	wantChips(`["bbc.co.uk","example.com"]`, "c-chips-dup-unchanged")

	tab.setField("Site address", "not a site")
	tab.modalClick("+ add site", "c-add-invalid")
	// The refusal for a SPACED input is domainProblem's whitespace branch,
	// "That is not a site name. Try example.com." (the "does not look
	// like…" variant belongs to the no-dot branch — same refusal family,
	// this input lands on the first one).
	tab.wantText("That is not a site name. Try example.com.", "c-add-invalid-refused")
	wantChips(`["bbc.co.uk","example.com"]`, "c-chips-invalid-unchanged")

	// Blur-auto-add (the b96db6a deferred re-render path) is NOT pinned
	// live: setField writes the value programmatically, so the input never
	// has focus and no real blur fires; forcing synthetic FocusEvents would
	// pin the harness, not the browser. The blur path is reviewer-verified
	// only — the add-button path above is the live pin.
	tab.shot("c15-internet-url-chips")
	tab.modalClick("Cancel", "c-close-internet-modal")
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-internet-modal-open")
			t.Fatal("the internet modal did not close on Cancel")
		}
		time.Sleep(200 * time.Millisecond)
	}

	tab.checkNoDialogs() // the XSS tripwire across the whole (c) walk
	tab.checkAirGap()
}

// ------------------------ (d) server page flows --------------------------

// TestServerPageFlows pins the This-server page without any VM: the model
// card's Test answer, the Change modal's prefill (host/port echoed, key
// NEVER shipped back) and its two-step arm, the passphrase change round trip
// with its empirical copy ("this page stays signed in"), the in-page session
// surviving that rotation, the persisted theme toggle, and the dev-build
// honesty on the About card (no update check, no Install).
func TestServerPageFlows(t *testing.T) {
	gate(t)
	const pass = "household-e2e-server-pass"
	// config.json pre-written before boot: endpoint with a KEY set — that is
	// what the two-step arm pins. No golden, so no VM is possible here.
	fix := startFixture(t, "server", &modelCfg{key: "test-key"})
	defer fix.teardown()
	fix.bootstrapPassphrase(t, pass)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	tab.navigate(fix.baseURL + "/")
	tab.signInUI(pass)
	tab.wantText("No sandboxes yet.", "d-dashboard")
	tab.shot("d01-dashboard")
	tab.clickText("a", "This server", "d-nav-server")
	tab.wantTextTimeout("System image", "d-server-page", 30*time.Second)
	tab.shot("d02-server-page")

	// Model card: Test answers honestly against the stub; the card's probe
	// line shows the live model count.
	tab.cardAction("The model", "Test", "d-model-test")
	tab.wantTextTimeout("Reached the model endpoint.", "d-model-reached", 30*time.Second)
	tab.wantTextTimeout("Answers · 2 models listed.", "d-model-probe", 30*time.Second)
	tab.shot("d03-model-test")

	// Change modal: host/port prefilled from GET /api/server/model, key
	// blank (the panel never reads it back) + the honest empty-field note.
	tab.cardAction("The model", "Change", "d-model-change")
	tab.wantTextTimeout("The panel never reads the key back", "d-model-modal", 10*time.Second)
	if got := tab.jsStr(`fieldValue('Host')`); got != "127.0.0.1" {
		t.Fatalf(`modal Host prefill = %q, want "127.0.0.1"`, got)
	}
	if got := tab.jsStr(`fieldValue('Port')`); got != strconv.Itoa(fix.stubPort) {
		t.Fatalf("modal Port prefill = %q, want %d", got, fix.stubPort)
	}
	if got := tab.jsStr(`fieldValue('API key')`); got != "" {
		t.Fatalf(`modal API key = %q, want blank`, got)
	}
	tab.wantText("type it again to keep it", "d-model-keyset-note")
	tab.shot("d04-model-modal")

	// Two-step arm: with a key set and the field blank, one Save click only
	// ARMS with its honest sentence; the second confirms.
	tab.modalClick("Save", "d-save-arm")
	tab.wantTextTimeout("No key typed, and a key is set now. Saving clears it. Press Save again to confirm.", "d-model-armed", 10*time.Second)
	if cls := tab.jsStr(`modalClass()`); cls == "" {
		t.Fatal("the model modal closed on the arming click — it must stay open")
	}
	tab.shot("d05-model-armed")
	tab.modalClick("Save", "d-save-confirm")
	tab.wantTextTimeout("Model endpoint saved.", "d-model-saved", 20*time.Second)
	tab.shot("d06-model-saved")

	// Test still answers (the stub never checks the key) and the "key set"
	// chip is gone (the empty save cleared it — the honest semantics).
	tab.cardAction("The model", "Test", "d-model-test-again")
	tab.wantTextTimeout("Reached the model endpoint.", "d-model-reached-2", 30*time.Second)
	if txt := tab.jsStr(`cardText('The model')`); strings.Contains(txt, "key set") {
		t.Fatalf(`model card still claims "key set" after the empty save: %q`, txt)
	}

	// Passphrase round trip: orig → temp → orig, with the empirical card
	// sentence, and the browser's session survives WITHOUT re-login.
	tab.cardAction("Household passphrase", "Change", "d-pass-open")
	tab.wantTextTimeout("Everyone who knows it manages every sandbox on this server.", "d-pass-modal", 10*time.Second)
	tab.setField("Current passphrase", pass)
	tab.setField("New passphrase", "temp-pass-123")
	tab.setField("Repeat new passphrase", "temp-pass-123")
	tab.shot("d07-pass-modal")
	tab.modalClick("Change", "d-pass-change")
	tab.wantTextTimeout("Passphrase changed. This page stays signed in; every other browser has to sign in again.", "d-pass-changed", 20*time.Second)
	tab.shot("d08-pass-changed")

	tab.cardAction("Household passphrase", "Change", "d-pass-open-2")
	tab.setField("Current passphrase", "temp-pass-123")
	tab.setField("New passphrase", pass)
	tab.setField("Repeat new passphrase", pass)
	tab.modalClick("Change", "d-pass-change-back")
	tab.wantTextTimeout("Passphrase changed. This page stays signed in", "d-pass-restored", 20*time.Second)
	if status := tab.jsAsync(`fetch('/api/state',{credentials:'same-origin'}).then(function(r){return r.status;})`); fmt.Sprint(status) != "200" {
		t.Fatalf("GET /api/state after the passphrase round trip = %v (want 200 without re-login)", status)
	}
	tab.shot("d09-pass-roundtrip")

	// Theme toggle: cycle auto → light, survives a reload (the index.html
	// pre-apply), continue to dark + reload + localStorage.
	if got := tab.jsStr(`document.documentElement.getAttribute('data-theme') || 'auto'`); got != "auto" {
		t.Fatalf(`initial data-theme = %q, want auto`, got)
	}
	tab.call(`jsClick('#theme-toggle')`, "d-theme-light")
	if got := tab.jsStr(`document.documentElement.getAttribute('data-theme')`); got != "light" {
		t.Fatalf(`data-theme after first toggle = %q, want light`, got)
	}
	if got := tab.jsStr(`localStorage.getItem('asb-theme') || ''`); got != "light" {
		t.Fatalf(`localStorage asb-theme = %q, want light`, got)
	}
	tab.reload()
	tab.wantTextTimeout("System image", "d-after-reload-light", 30*time.Second)
	if got := tab.jsStr(`document.documentElement.getAttribute('data-theme')`); got != "light" {
		t.Fatalf(`data-theme after reload = %q, want light (persistence failed)`, got)
	}
	tab.call(`jsClick('#theme-toggle')`, "d-theme-dark")
	tab.reload()
	tab.wantTextTimeout("System image", "d-after-reload-dark", 30*time.Second)
	if got := tab.jsStr(`document.documentElement.getAttribute('data-theme')`); got != "dark" {
		t.Fatalf(`data-theme = %q, want dark`, got)
	}
	if got := tab.jsStr(`localStorage.getItem('asb-theme') || ''`); got != "dark" {
		t.Fatalf(`localStorage asb-theme = %q, want dark`, got)
	}
	tab.shot("d10-theme-dark")

	// About & updates on a dev build: honest refusal, no Install offered.
	tab.wantTextTimeout("Development build — no update check.", "d-about-dev", 30*time.Second)
	if txt := tab.jsStr(`cardText('About & updates')`); !strings.Contains(txt, "app dev") {
		t.Fatalf("about card does not show the dev version: %q", txt)
	}
	if got := tab.jsStr(`(function(){var c=cardByTitle('About & updates');var b=matchEl(Array.from(c.querySelectorAll('button')),'Check for updates',false);return b?String(b.disabled):'NOBTN';})()`); got != "true" {
		t.Fatalf(`Check for updates button disabled = %q, want true on a dev build`, got)
	}
	if txt := tab.jsStr(`norm(document.body.innerText)`); strings.Contains(txt, "Install update") {
		t.Fatal("an Install update affordance appeared on a dev build")
	}
	tab.shot("d11-about-dev")

	tab.checkAirGap()
	tab.checkNoDialogs()
}

// formEncodeQueryValue reproduces what the panel's URLSearchParams does to
// the WHOLE rel path on the wire (the files.js encoding decision): spaces
// become +, everything outside the form-urlsafe set is percent-encoded.
func formEncodeQueryValue(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '*' || c == '-' || c == '.' || c == '_':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
