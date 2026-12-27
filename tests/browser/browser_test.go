// Scenario files for the web panel browser e2e (Plan C Task 10, decision
// 10; the Homebase scenarios arrived with Plan 2026-12-17, Tasks 4.2/4.3/4.4).
//
// Ordering contract (controller runs the whole suite in ONE process, no
// -run filtering of (b)/(c) apart):
//
//	(e0) TestAssistantHermesLive — boots ONE 4 GB Hermes VM of its OWN
//	                      (assistant_hermes_live_test.go sorts lexically
//	                      before this file, so Go runs it FIRST; it defers
//	                      fix.teardown() so the VM is gone before (b);
//	                      guarded: fails loudly if vmFixture is already up)
//	(a) TestFirstRunSetup      — VM-free  (I run it myself)
//	(b) TestCreateWizardLive   — boots ONE 4 GB sandbox VM (compile-only here)
//	(c) TestSandboxPageFlows   — drives (b)'s still-running sandbox (same fixture, same process);
//	                      includes the LIVE OpenCode assistant block
//	                      (Task 4.4: real UI through the real proxy, terminal
//	                      WS carry-over, hover-expanded sidebar over the live frame)
//	(d) TestServerPageFlows    — VM-free  (I run it myself)
//	(e) TestServerChromeAndDialogs — VM-free (card census + dialogs the (a)/(d) flows never opened)
//
// The Homebase scenarios live in their own files (homebase_assistant_test.go
// and homebase_palette_test.go) and run AFTER (a)-(e) in source order. They
// never touch the shared vmFixture, and NO real VM boots from them:
//
//	TestHomebaseAssistant — VM-free FAKE VM: a seeded fake qemu process (a
//	                         copied sleep whose /proc cmdline satisfies
//	                         vm.Running) + a stopped beta + a recording
//	                         loopback fake agent; the assistant route story
//	                         end-to-end (framing, proxy auth, fixed-left
//	                         sidebar rail, honest stopped/missing states,
//	                         daemon gate).
//	TestHomebasePalette   — VM-free: a seeded STOPPED beta (files only, no
//	                         process at all) drives the command palette, the
//	                         phone palette fit, and the shell's guest/authed
//	                         chrome. No VM, no agent origin.
//
// Go runs tests in source order, so (b) seeds the package-level vmFixture +
// vmSandboxID that (c) requires; (c) fails loudly if it was run without (b).
// The shared VM fixture is torn down by TestMain, after the last scenario.
// TestAssistantHermesLive owns its OWN fixture/VM and tears it down before
// (b) starts — the two 4 GB VMs never overlap.
//
// Run recipes — the VM-free subset, the full suite, the standalone
// TestAssistantHermesLive invocation, and the pure air-gap matcher tests
// (`go test ./airgap`, no browser gate) — live in tests/browser/README.md.
//
// VM-free scenarios NEVER seed a golden image and never POST a sandbox verb,
// so no VM can boot from them — the acceptance runs (a)/(d) and both
// Homebase scenarios stay safe on a memory-tight host.
package browser

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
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
	// Guest chrome contract (Task 3.1 shell): the minimal strip — wordmark +
	// theme toggle — stays visible for a signed-out visitor, and the footer
	// honesty sentence rides every normal page, guest included. The
	// auth-aware half (nav/primary hidden) is pinned below AND in (e).
	if got := tab.jsStr(guestChromeExpr()); got != "visible/visible" {
		t.Fatalf("guest chrome lost the wordmark/theme-toggle strip (%s)", got)
	}
	tab.wantText("This page speaks plain HTTP on your local network", "a-guest-footer-note")
	// The Homebase shell's guest half (Task 3.1, pinned here per Task 4.3):
	// the document title and the wordmark brand the minimal strip; the
	// auth-aware chrome — sidebar nav, the whole topbar (palette trigger
	// included), New sandbox — is HIDDEN for a signed-out visitor, not
	// merely inert (a link that goes nowhere is a fake affordance).
	if got := tab.jsStr(`document.title`); got != "Homebase" {
		t.Fatalf("document.title = %q, want Homebase", got)
	}
	if got := tab.jsStr(`(function(){var w=document.querySelector('a.wordmark');return w?norm(w.textContent):'NOWORDMARK';})()`); !strings.Contains(got, "Homebase") {
		t.Fatalf("guest wordmark = %q, want it to carry Homebase", got)
	}
	if got := tab.jsStr(navVisibilityExpr()); got != "hidden/hidden" {
		t.Fatalf("guest chrome hid nothing (sidebar-nav/new-sandbox: %s)", got)
	}
	// The trigger is guest-INVISIBLE in effect: the guest CSS hides #topbar
	// wholesale, so the trigger renders nothing (offsetParent null, no
	// client rects) even though its own display computes inline-flex.
	if got := tab.jsStr(commandTriggerVisibleExpr()); got == "visible" {
		t.Fatalf("guest command trigger is effectively visible (%s) — the topbar must be guest-hidden", got)
	}
	if got := tab.jsStr(`(function(){var t=document.getElementById('topbar');return t?getComputedStyle(t).display:'NOTOPBAR';})()`); got != "none" {
		t.Fatalf("guest topbar display = %q, want none", got)
	}
	// The REAL Ctrl+K as a guest: the palette's session gate refuses before
	// any UI shows — the backdrop stays hidden and the search never takes
	// focus. Focus is released first so the shortcut's typing-yield path
	// cannot be what does the refusing.
	tab.js(blurActiveExpr)
	tab.pressKey("k", "ctrl")
	if got := tab.jsStr(`String(document.getElementById('command-palette-backdrop').hasAttribute('hidden'))`); got != "true" {
		t.Fatal("the guest Ctrl+K opened the command palette (backdrop visible)")
	}
	if got := tab.jsStr(`String(document.activeElement===document.getElementById('command-palette-input'))`); got != "false" {
		t.Fatal("the guest Ctrl+K focused the palette input")
	}
	// The guest sign-in screen. On a COLD first visit (no cookie ever) the
	// panel shows its plain entry copy — nothing has "ended" — and the
	// "The session ended. Sign in again." line is pinned ABSENT (it may
	// only appear after a session this visit actually died). Pinned both
	// ways, plus the first-run entry link below the note that the rest of
	// the scenario walks through.
	tab.wantText("Setting up this server for the first time?", "a-signin-screen")
	tab.wantText("This is the home-server panel. Enter the household passphrase.", "a-cold-note")
	tab.wantAbsent("The session ended. Sign in again.", "a-cold-no-ended-note", 3*time.Second)
	// m1 (Task 9): the honesty footer must sit INSIDE the 1280x800 viewport
	// on the guest screens — a below-the-fold caveat is no caveat.
	if got := tab.jsStr(footerInViewportExpr()); got != "OK" {
		t.Fatalf("sign-in footer honesty line off-viewport (%s)", got)
	}
	tab.shot("a01-signin")
	tab.shot("cold-signin")

	// Task 9 review minor: the guest phone-overflow claim gets a PERMANENT
	// pin here (the old throwaway probe is gone, and the 390px overflow pin
	// in (e) only runs on authenticated pages). The sign-in screen must not
	// overflow horizontally at 390px; the first-run screen — the other guest
	// surface — gets the same check right after its door click, and the
	// desktop viewport returns for the footer-fit pin below.
	tab.setViewport(390, 844)
	if over := tab.jsStr(`String(document.documentElement.scrollWidth - document.documentElement.clientWidth)`); over != "0" {
		t.Fatalf("guest sign-in overflows horizontally at 390px by %s px", over)
	}

	// Task 2's behavior: a guest lands on SIGN-IN first; the setup screen is
	// reached through its own link.
	tab.clickText("a", "Set up this server", "a-to-setup")
	tab.wantText("Nothing is configured on this server yet.", "a-first-run-screen")
	if over := tab.jsStr(`String(document.documentElement.scrollWidth - document.documentElement.clientWidth)`); over != "0" {
		t.Fatalf("guest first-run overflows horizontally at 390px by %s px", over)
	}
	tab.setViewport(1280, 800)
	// The same m1 pin on the first-run screen: the whole setup surface AND
	// the footer honesty line fit the viewport, so a first-time operator can
	// see the passphrase requirement without discovering it by scrolling.
	if got := tab.jsStr(footerInViewportExpr()); got != "OK" {
		t.Fatalf("first-run footer honesty line off-viewport (%s)", got)
	}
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
	if got := tab.jsStr(`norm(document.querySelector('.srv-title') ? document.querySelector('.srv-title').textContent : '')`); got != "System Settings" {
		t.Fatalf("first-run did not land on the System Settings page (h1: %q)", got)
	}
	// The shell continuity pin: after the setup the visitor is AUTHED — the
	// auth-aware chrome is back (nav + primary action visible), the palette
	// trigger lives in the topbar again, and the System Settings nav link
	// carries the active marker for #/server.
	if got := tab.jsStr(navVisibilityExpr()); got != "visible/visible" {
		t.Fatalf("after setup the authed chrome did not return (sidebar-nav/new-sandbox: %s)", got)
	}
	if got := tab.jsStr(commandTriggerVisibleExpr()); got != "visible" {
		t.Fatalf("the command trigger did not return after the setup (%s)", got)
	}
	if got := tab.jsStr(activeNavExpr("#/server")); got != "active|page" {
		t.Fatalf("System Settings nav after setup = %q, want active|page", got)
	}
	// System image card: the honest absent-golden state (nothing was seeded).
	tab.wantText("No system image yet — a sandbox cannot start until one is built. A build takes 15–25 minutes.", "a-golden-honest")
	// Interim D-1: while no image exists the card's door says "Build" (the
	// first-build door); "Rebuild" is for once one does — presence-checked,
	// NEVER clicked (a build is 15-25 minutes).
	if ok := tab.js(`(function(){var c=cardByTitle('System image');return matchEl(Array.from(c.querySelectorAll('button')),'Build',false)?'YES':'NO';})()`); ok != "YES" {
		t.Fatalf("System image card has no Build button while no image exists (interim D-1)")
	}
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
// Web browse carry-over (plan 2026-12-02-searxng-web-pipe): step 5 toggles
// the web browse add-on ON on a MODEL-ONLY draft — the pipe is legal in
// every internet mode, so there is no interlock to pin any more (its pins
// are deleted with the rule). The step-5 desc string is pinned verbatim,
// and the wizard creates the box with the draft's mode untouched; (c)
// inherits a model-only box with web on and pins that.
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

	tab.clickText("button", "New sandbox", "b-open-wizard")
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
	// The Context window field: a number input, BLANK by default (blank =
	// "detect from the model server"), and it takes the manual override. The
	// helper line is pinned verbatim (wizard.js owns the honest sentence).
	if got := tab.jsStr(`(function(){var l=fieldNode('Context window');if(!l)return 'NOFIELD';var inp=l.querySelector('input');if(!inp)return 'NOINPUT';if(inp.type!=='number')return 'TYPE:'+inp.type;if(inp.value!=='')return 'DEFAULT:'+inp.value;return 'OK';})()`); got != "OK" {
		t.Fatalf("context window field = %s, want OK (a number input, blank by default)", got)
	}
	tab.wantText("Leave blank to detect it from the model server; 256000 is used when detection fails.", "b-context-help")
	tab.setField("Context window", "512000")
	if got := tab.jsStr(`fieldValue('Context window')`); got != "512000" {
		t.Fatalf("context window after set = %q, want 512000", got)
	}
	tab.shot("b05-sizing")
	tab.clickText("button", "Next", "b-step4-next")

	tab.wantText("Step 5 of 5 — Add-ons", "b-step5")
	tab.wantText("Nothing needed here? Leave everything off — you can add add-ons later from the sandbox page.", "b-step5-copy")
	if got := tab.jsStr(`(function(){var p=document.querySelector('button.pill');return p?norm(p.textContent)+'|'+String(p.getAttribute('aria-pressed')):'';})()`); got != "Off|false" {
		t.Fatalf("docker add-on pill = %q, want %q", got, "Off|false")
	}
	tab.shot("b06-addons")

	// Web browse ON from the step-5 row's pill — scoped to the addon-row
	// whose tile-title is "Web browse" (the docker row carries the other
	// .pill). The pipe era made the row a PLAIN {enabled} toggle: no
	// provider tiles, no interlock note, and the draft's internet mode
	// stays exactly where the user left it (model-only). The row's desc
	// sentence is pinned verbatim (wizard.js).
	tab.call(`(function(){var r=all('.addon-row').find(function(x){var t=x.querySelector('.tile-title');return t&&norm(t.textContent)==='Web browse';});if(!r)return 'NOROW:Web browse';var p=r.querySelector('button.pill');if(!p)return 'NOPILL';p.click();return 'OK';})()`, "b-web-pill-on")
	if got := tab.jsStr(`(function(){var r=all('.addon-row').find(function(x){var t=x.querySelector('.tile-title');return t&&norm(t.textContent)==='Web browse';});var p=r?r.querySelector('button.pill'):null;return p?norm(p.textContent)+'|'+String(p.getAttribute('aria-pressed')):'NOPILL';})()`); got != "On|true" {
		t.Fatalf(`web browse pill after the toggle = %q, want %q`, got, "On|true")
	}
	tab.wantText("Search the web and read pages — searches go through your own private web search (SearXNG), and pages are only fetched after showing up in a search.", "b-web-row-desc")
	// No provider tiles ever mount under the web row (the era's tiles are
	// gone): with docker off and web on, the step carries no tile elements
	// at all — the web row is a plain toggle.
	if n := tab.js(`all('label.wiz-tile').length`); fmt.Sprint(n) != "0" {
		t.Fatalf(`the web browse row mounted tiles (count %v); the pipe era's row is a plain toggle`, n)
	}
	tab.shot("b06b-wizard-web-on")

	// model-only + web ON creates: the create path accepts the pair (the
	// interlock that used to force sites mode is deleted — the pipe rides
	// the host, not the guest's egress), so Next from here goes straight
	// to Create with zero user domains and the draft still model-only.
	// (c) pins the inherited mode on the running box. The boot machinery
	// itself is e2e-pinned in tests/e2e/web_test.go — here the create only
	// has to succeed like before.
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
	// clicked here — scenario (c)'s live assistant block drives this card's
	// Open assistant through the session-gated agent proxy on 9090+slot).
	tab.wantTextTimeout("Running", "b-card-running", 3*time.Minute)
	tab.wantText("Open assistant", "b-open-assistant")
	tab.shot("b09-card-running")

	// The sandbox stays running on purpose: scenario (c) drives it.
	tab.checkAirGap()
	tab.checkNoDialogs()
}

// ----------------------- (c) sandbox page flows --------------------------

// TestSandboxPageFlows must run in the SAME PROCESS after (b) (see the file
// header): it drives the sandbox (b) created — a MODEL-ONLY box with the
// web browse add-on ON (the wizard's plain web pill on a model-only draft,
// no mode interlock any more) — so this walk also pins the web carry-over:
// the Add-ons card line "Docker: off · Web browse: on", the Add-ons modal's
// on-state (pill "On", NO provider tiles anywhere, plain "Save"), the
// Internet modal proving the mode stayed model-only (the pipe is legal in
// every mode) before the site-chip draft walk (chips are plain user chips
// now — the provider era's automatic vendor chip and its merge wiring are
// deleted),
// and the web-off toggle → live-box restart-job bounce + conditional
// restart note + card flip (2026-12-02 amended rule: a changed web row
// bounces a live sandbox; the next-start toast is stopped-box semantics
// only).
// Beyond that: the LIVE OpenCode assistant block (Task 4.4 — the sandbox
// page's Open assistant opens the real OpenCode UI through the real
// agentproxy: same-tab hash nav, autohide shell, exact iframe contract, the
// real UI mounted with no credential prompt, sanitized document headers
// (inline sha256 hash preserved + separate frame-ancestors policy), the
// fetch-streamed /api/event SSE channel, the terminal pane's WebSocket
// THROUGH the proxy (upgrade 101 — spike 0.1 carry-over), and the
// hover-expanded left sidebar over the live frame without unmounting it), then the header
// Restart verb (running-only) early in the walk,
// password reveal/hide, the file name XSS pin end-to-end, download href
// encoding, delete-confirm copy, the log tails, and the Stop/Start verbs
// through their verbatim modals.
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
	tab.wantText("Running", "c-card-running-seen")
	// Enter the sandbox page via the dashboard card's name link.
	tab.clickTextLike("a", wizardSandbox, "c-open-card")
	tab.wantTextTimeout("Stop sandbox", "c-sandbox-page", 30*time.Second)
	tab.shot("c01-sandbox-page")

	// The danger trio lives in its own separated group, never among the
	// everyday cards (Task 5 grouping; the README map pins it).
	if got := fmt.Sprint(tab.js(`all('.mgmt-danger .card-title').map(function(t){return norm(t.textContent);}).join('|')`)); got != "Stop sandbox|Reset to clean state|Delete sandbox" {
		t.Fatalf("danger group = %q, want Stop|Reset|Delete separated from the everyday cards", got)
	}

	// The Add-ons card line names BOTH add-ons (sandbox.js desc form), and
	// the web half is now a bare "on" — no label word, no catalog read to
	// wait for; the timeout only covers the card's post-job re-render.
	tab.wantTextTimeout("Docker: off · Web browse: on", "c-addons-web-on-early", 30*time.Second)

	// ------------------- live OpenCode assistant (Task 4.4) -----------------
	// The sandbox page's Open assistant opens the REAL OpenCode UI (2.2.7)
	// through the real agentproxy — the live half of the assistant story that
	// TestHomebaseAssistant pins against a FAKE agent:
	//
	//   - the .sb-head anchor is a same-tab hash route (D1), clicked here;
	//   - same tab, no reload, autohide shell, exact iframe contract;
	//   - the real UI mounts with NO credential prompt (no 401, no
	//     www-authenticate, no login path, no Set-Cookie anywhere);
	//   - the sanitized document headers: the inline sha256 script hash
	//     preserved, a SEPARATE added frame-ancestors <panelOrigin> policy,
	//     no X-Frame-Options (spike 0.1 §3/§9 caveat 1);
	//   - the real UI's fetch-streamed SSE channel /api/event answers
	//     200 text/event-stream through the proxy;
	//   - the carry-over pin (spike 0.1 §5/§9 caveat 3): opening the
	//     terminal pane creates the UI's lazy WebSocket THROUGH the proxy —
	//     upgrade 101 observed on the agent origin;
	//   - the fixed left sidebar expands on hover beside the live frame
	//     WITHOUT unmounting it (expando marker, no new document response,
	//     frame shrinks in flow), hover-away folds it, the expanded
	//     Sandboxes nav link restores the normal shell;
	//   - then the walk RE-ENTERS the sandbox page via the dashboard card
	//     and continues with every existing pin below unchanged.
	//
	// The stopped/missing assistant state cards are pinned deterministically
	// in the VM-free fake scenario (Task 4.2), not here.
	st := fix.state()
	var sbRow *sandboxRow
	for i := range st.Sandboxes {
		if st.Sandboxes[i].ID == vmSandboxID {
			sbRow = &st.Sandboxes[i]
		}
	}
	if sbRow == nil {
		t.Fatalf("scenario (c): sandbox %s missing from state", vmSandboxID)
	}
	if sbRow.AgentWebPort == 0 {
		t.Fatalf("scenario (c): the state row for %s carries no agentWebPort — the assistant route needs it", vmSandboxID)
	}
	ocOrigin := "http://127.0.0.1:" + strconv.Itoa(sbRow.AgentWebPort)

	tab.call(`(function(){window.__homebaseNoReload=`+q(noReloadSentinel)+`;return 'OK';})()`, "c-sentinel")
	ocTargetsBefore := pageTargetCount(t, tab.ctx)

	// The .sb-head Open assistant: a same-tab hash anchor, no target, inside
	// the header (the D1 contract on the sandbox page's own affordance).
	sbOpenInfo := tab.jsStr(`(function(){var a=document.querySelector('a.sb-open');if(!a)return 'NOOPEN';var h=a.closest('.sb-head');return a.tagName+'|'+a.getAttribute('href')+'|'+String(a.getAttribute('target'))+'|'+(h?'in-head':'NOHEAD')+'|'+norm(a.textContent);})()`)
	if want := "A|#/s/" + vmSandboxID + "/assistant|null|in-head|Open assistant"; sbOpenInfo != want {
		t.Fatalf(".sb-head Open assistant = %q, want %q", sbOpenInfo, want)
	}

	tab.setAgentOrigin(sbRow.AgentWebPort)
	tab.call(`jsClick('a.sb-open')`, "c-open-assistant")
	tab.waitExpr(`location.hash === '#/s/`+vmSandboxID+`/assistant'`, "assistant hash (live OpenCode)", 20*time.Second)

	// Same-tab / no-reload proof.
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel = %q, want %q (the route reloaded the page)", got, noReloadSentinel)
	}
	if got := pageTargetCount(t, tab.ctx); got != ocTargetsBefore {
		t.Fatalf("top-level page target count = %d, want %d (Open assistant opened a new tab)", got, ocTargetsBefore)
	}

	// Shell autohide + the exact iframe contract (the D7/§1.8 pins, live).
	if got := tab.jsStr(`String(document.getElementById('app').getAttribute('data-shell'))`); got != "assistant" {
		t.Fatalf(`data-shell = %q, want "assistant"`, got)
	}
	if got := tab.jsStr(`(function(){var s=getComputedStyle(document.getElementById('topbar'));return s.display==='none'?'display-none':(s.visibility==='hidden'?'vis-hidden':'visible');})()`); got != "display-none" {
		t.Fatalf("assistant topbar visibility = %q, want display-none", got)
	}
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-56)<0.5&&Math.abs(r.left)<1&&!!fr&&Math.abs(fr.left-56)<=2;})()`, "folded assistant rail settled (live)", 5*time.Second)
	if got := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var w=sb.querySelector('.wordmark');var text=sb.querySelector('.wordmark-text');var nav=sb.querySelector('#sidebar-nav .nav-link');var item=sb.querySelector('#sidebar-sandboxes .sidebar-sandbox-item.is-active');var g=document.getElementById('sandbox-settings-button');var r=sb.getBoundingClientRect();return [String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),getComputedStyle(sb).position,getComputedStyle(sb).visibility,String(Math.round(r.left)),String(Math.round(r.width)),w&&w.querySelector('.wordmark-home')?'home-icon':'BAD',getComputedStyle(text).display==='none'?'text-hidden':'text-shown',getComputedStyle(sb.querySelector('#sidebar-nav')).display==='none'?'nav-hidden':'nav-shown',item&&item.contains(g)?'gear-in-row':'gear-missing',String(document.getElementById('assistant-sidebar-toggle')===null),String(document.getElementById('homebase-pill')===null),String(document.querySelector('.assistant-dock')===null),String(document.querySelector('.sidebar-quick')===null)].join('|');})()`); got != "false|null|fixed|visible|0|56|home-icon|text-hidden|nav-hidden|gear-in-row|true|true|true|true" {
		t.Fatalf("folded assistant rail on the live route = %q, want false|null|fixed|visible|0|56|home-icon|text-hidden|nav-hidden|gear-in-row|true|true|true|true", got)
	}
	frameInfo := tab.jsStr(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';return [f.getAttribute('src'),f.title,f.getAttribute('sandbox'),f.getAttribute('referrerpolicy')].join('|');})()`)
	if frameInfo == "NOFRAME" {
		t.Fatal("no #assistant-frame on the assistant route")
	}
	ff := strings.Split(frameInfo, "|")
	if len(ff) != 4 {
		t.Fatalf("unexpected frame info shape: %q", frameInfo)
	}
	if ff[0] != ocOrigin+"/" {
		t.Fatalf("iframe src = %q, want %q", ff[0], ocOrigin+"/")
	}
	if ff[1] != "Assistant \u2014 "+wizardSandbox {
		t.Fatalf("iframe title = %q, want %q", ff[1], "Assistant \u2014 "+wizardSandbox)
	}
	if ff[2] != frameSandboxAttr {
		t.Fatalf("iframe sandbox = %q, want the exact %q (no top-navigation token)", ff[2], frameSandboxAttr)
	}
	if ff[3] != "same-origin" {
		t.Fatalf("iframe referrerpolicy = %q, want same-origin", ff[3])
	}
	tab.settle(2 * time.Second)
	tab.shot("c01a-open-assistant")

	// The framed document answers 200, and the real UI's own requests follow
	// (90s cap; the failure names every agent-origin response seen).
	docResp, ok := tab.waitForResponse(func(r responseRecord) bool {
		return r.URL == ocOrigin+"/" && r.Status == 200
	}, 90*time.Second)
	if !ok {
		tab.shot("FAILED-c-document")
		t.Fatalf("the framed OpenCode document never answered 200 within 90s; response audit:\n  %s", tab.responseAudit(ocOrigin))
	}
	if _, ok := tab.waitForResponse(func(r responseRecord) bool {
		return strings.HasPrefix(r.URL, ocOrigin) && r.Status == 200 &&
			(strings.Contains(r.URL, "/_assets/") || strings.Contains(r.URL, "/api/"))
	}, 90*time.Second); !ok {
		tab.shot("FAILED-c-asset-api")
		t.Fatalf("no OpenCode asset/API response answered 200 within 90s; response audit:\n  %s", tab.responseAudit(ocOrigin))
	}
	// The UI's own session-list fetch: only the framed scripts ask for it, so
	// its 200 proves the real UI's JS is running, not just a document.
	if _, ok := tab.waitForResponse(func(r responseRecord) bool {
		return strings.HasPrefix(r.URL, ocOrigin) && strings.Contains(r.URL, "/api/session") && r.Status == 200
	}, 90*time.Second); !ok {
		tab.shot("FAILED-c-ui-session-fetch")
		t.Fatalf("the framed UI's /api/session fetch never answered 200 within 90s; response audit:\n  %s", tab.responseAudit(ocOrigin))
	}

	// The REAL UI mounted (in an isolated world — test-only CDP): the app root
	// carries content, the UI chrome rendered, and NO password/login prompt is
	// anywhere in the frame.
	tab.waitInFrame(ocOrigin, `(function(){
		var root = document.getElementById('root');
		if (!root || root.children.length === 0) return 'NOROOT';
		if (!document.querySelector('[data-slot=home-panel]') && !document.querySelector('[data-slot=titlebar-v2]')) return 'NOCHROME';
		if (document.querySelectorAll('input[type=password]').length > 0) return 'PASSWORDPROMPT';
		return true;
	})()`, "opencode UI ready", 90*time.Second)
	// The credential-free browser contract: no 401, no www-authenticate, no
	// set-cookie on any agent response, no login-path navigation.
	tab.ensureNoBrowserCredentialsPrompt()
	tab.shot("c01b-opencode-frame")

	// The sanitized document headers (spike 0.1 §3/§9): the inline sha256
	// script hash SURVIVES (byte-for-byte pass-through is load-bearing — any
	// HTML mutation kills the UI's scripts), the proxy ADDS exactly one
	// separate frame-ancestors <panelOrigin> policy, and X-Frame-Options is
	// absent.
	if vals := headerValues(docResp, "x-frame-options"); len(vals) > 0 {
		t.Fatalf("framed document still carries X-Frame-Options %v — the proxy must remove it", vals)
	}
	ocPolicies := headerValues(docResp, "content-security-policy")
	ocWantAncestors := "frame-ancestors http://127.0.0.1:" + strconv.Itoa(fix.panelPort)
	var ocAncestors []string
	ocJoined := ""
	for _, p := range ocPolicies {
		ocJoined += p + ";"
		if strings.Contains(strings.ToLower(p), "frame-ancestors") {
			ocAncestors = append(ocAncestors, strings.TrimSpace(p))
		}
	}
	if len(ocAncestors) != 1 || ocAncestors[0] != ocWantAncestors {
		t.Fatalf("framed document frame-ancestors policies = %q, want exactly one %q (added as a separate policy)", ocAncestors, ocWantAncestors)
	}
	if !strings.Contains(ocJoined, "sha256-") {
		t.Fatalf("the inline sha256 script hash did not survive sanitization (policies: %q) — the UI's scripts would die", ocJoined)
	}

	// The real UI's SSE channel through the proxy: /api/event answers
	// 200 text/event-stream (the UI consumes it with fetch() streaming, not
	// EventSource — spike 0.1 §5).
	if _, ok := tab.waitForResponse(func(r responseRecord) bool {
		return strings.HasPrefix(r.URL, ocOrigin) && strings.Contains(r.URL, "/api/event") &&
			r.Status == 200 && strings.HasPrefix(r.MIMEType, "text/event-stream")
	}, 90*time.Second); !ok {
		t.Fatal("no 200 text/event-stream response recorded for /api/event through the proxy")
	}

	// ---- the terminal WS-through-proxy carry-over (spike 0.1 §5/§9) -------
	// Idle UI load creates zero WebSockets; the lazy terminal panel opens one.
	// The terminal needs an open session, so: create one through the
	// spike-recorded API route (POST /api/session), open it in the UI (a real
	// click on the home row), then fire the UI's own terminal.toggle binding
	// (ctrl+`, the same synthetic-keydown shape the drawer tests use) and pin
	// the WebSocket the REAL UI code opens: agent origin, upgrade 101.
	if v, err := tab.inFrame(ocOrigin, `(async function(){
		try {
			var res = await fetch('/api/session', {method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({title:'e2e-live-terminal'})});
			return res.status >= 200 && res.status < 300 ? true : 'STATUS:' + res.status;
		} catch (e) { return 'ERR:' + e.message; }
	})()`); err != nil || v != true {
		tab.shot("FAILED-c-session-create")
		t.Fatalf("creating the terminal's session through the framed UI failed (value %v, err %v)", v, err)
	}
	// Remount the frame so the fresh session is listed by a new load-time
	// list fetch (the deterministic shape the exploration proved). Leaving and
	// re-entering the route is a hash nav — no page reload, the sentinel
	// survives — and the agent origin stays opted in.
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "c-remount-out")
	tab.waitExpr(`location.hash === '#/'`, "dashboard (remount)", 20*time.Second)
	tab.call(fmt.Sprintf(`(function(){location.hash='#/s/%s/assistant';return 'OK';})()`, vmSandboxID), "c-remount-in")
	tab.waitExpr(`location.hash === '#/s/`+vmSandboxID+`/assistant'`, "assistant hash (remount)", 20*time.Second)
	tab.waitInFrame(ocOrigin, `(function(){
		var root = document.getElementById('root');
		if (!root || root.children.length === 0) return 'NOROOT';
		if (!document.querySelector('[data-slot=home-panel]') && !document.querySelector('[data-slot=titlebar-v2]')) return 'NOCHROME';
		return true;
	})()`, "opencode UI ready (remount)", 90*time.Second)
	// The home screen now lists the session; open it with a real click on its
	// row (the UI's own home-session-row button).
	tab.waitInFrame(ocOrigin, `(function(){
		return !!document.querySelector('button[data-component=home-session-row]');
	})()`, "home session row", 30*time.Second)
	if v, err := tab.inFrame(ocOrigin, `(function(){
		var row = document.querySelector('button[data-component=home-session-row]');
		if (!row) return 'NOROW';
		row.click();
		return true;
	})()`); err != nil || v != true {
		tab.shot("FAILED-c-session-open")
		t.Fatalf("opening the session in the framed UI failed (value %v, err %v)", v, err)
	}
	// The session view mounted (its chat panel is the marker), then fire the
	// terminal.toggle binding.
	tab.waitInFrame(ocOrigin, `(function(){
		return !!document.querySelector('[data-slot=session-chat-panel]');
	})()`, "session view", 30*time.Second)
	if v, err := tab.inFrame(ocOrigin, `(function(){
		document.dispatchEvent(new KeyboardEvent('keydown', {key: String.fromCharCode(96), code: 'Backquote', ctrlKey: true, bubbles: true, cancelable: true}));
		return true;
	})()`); err != nil || v != true {
		tab.shot("FAILED-c-terminal-key")
		t.Fatalf("dispatching the terminal toggle failed (value %v, err %v)", v, err)
	}
	// The terminal pane mounted in the frame...
	tab.waitInFrame(ocOrigin, `(function(){
		return !!document.querySelector('[data-slot=terminal-tab-title]');
	})()`, "terminal pane", 30*time.Second)
	// ...and the UI's lazy WebSocket went THROUGH the proxy: created on the
	// agent origin with the upgrade handshake answered 101 (the discovered
	// shape: /api/experimental/persistent-pty/<pty>/connect with
	// ticket/cursor/attachment_id/takeover/input_protocol params — spike
	// 0.1 §5; the pty id and ticket are per-run, so only the path family and
	// the params that matter are pinned, never the volatile values).
	wsRec, ok := tab.waitForWebSocket(func(w wsRecord) bool {
		return w.Created && w.Handshake && w.Status == 101 &&
			strings.HasPrefix(w.URL, "ws://127.0.0.1:"+strconv.Itoa(sbRow.AgentWebPort)+"/api/experimental/persistent-pty/") &&
			strings.Contains(w.URL, "/connect") &&
			strings.Contains(w.URL, "attachment_id=") && strings.Contains(w.URL, "takeover=") && strings.Contains(w.URL, "input_protocol=")
	}, 30*time.Second)
	if !ok {
		tab.shot("FAILED-c-terminal-ws")
		var recs []string
		for _, w := range tab.webSocketRecords() {
			recs = append(recs, fmt.Sprintf("%s created=%v handshake=%v status=%d", w.URL, w.Created, w.Handshake, w.Status))
		}
		t.Fatalf("the framed UI never opened a terminal WebSocket through the proxy (agent origin + 101) within 30s (records: %s)", strings.Join(recs, "; "))
	}
	t.Logf("terminal WS-through-proxy pinned: %s (handshake 101)", wsRec.URL)
	// Every WebSocket the tab saw rides the agent origin only (the air-gap
	// rule in ws form: no external host, no sibling port).
	for _, w := range tab.webSocketRecords() {
		u, err := url.Parse(w.URL)
		if err != nil || (u.Scheme != "ws" && u.Scheme != "http") ||
			u.Host != "127.0.0.1:"+strconv.Itoa(sbRow.AgentWebPort) {
			tab.shot("FAILED-c-ws-airgap")
			t.Fatalf("WebSocket %q left the agent origin — the air-gap exception does not cover it", w.URL)
		}
	}
	tab.shot("c01c-terminal-ws")

	// ---- the fixed LEFT sidebar expands on hover beside the LIVE frame ----
	ocDocCount := func() int {
		n := 0
		for _, r := range tab.responseFor(ocOrigin, "") {
			if r.URL == ocOrigin+"/" {
				n++
			}
		}
		return n
	}
	tab.call(`(function(){var f=document.getElementById('assistant-frame');if(!f)return 'NOFRAME';f.__keep='marker';return 'OK';})()`, "c-expando")
	ocDocBefore := ocDocCount()
	tab.hoverSelector("#sidebar", "c-rail-hover")
	tab.waitExpr(`(function(){var sb=document.getElementById('sidebar');var f=document.getElementById('assistant-frame');var r=sb.getBoundingClientRect();var fr=f&&f.getBoundingClientRect();return Math.abs(r.width-260)<0.5&&!!fr&&Math.abs(fr.left-260)<=2;})()`, "assistant sidebar hover-expanded (live)", 5*time.Second)
	drawerState := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var main=document.querySelector('.app-main');var bd=document.getElementById('home-drawer-backdrop');var f=document.getElementById('assistant-frame');var item=sb.querySelector('#sidebar-sandboxes .sidebar-sandbox-item.is-active');var g=document.getElementById('sandbox-settings-button');var r=sb.getBoundingClientRect();var fr=f?f.getBoundingClientRect():null;return [String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),getComputedStyle(sb).visibility,bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',String(main.hasAttribute('inert')),f?(f.__keep==='marker'?'marker-kept':'marker-lost'):'NOFRAME',String(Math.round(r.width)),fr&&Math.abs(Math.round(fr.left)-Math.round(r.left))<=2?'frame-beside-sidebar':'frame-covered',item&&item.contains(g)?'gear-in-row':'gear-missing',getComputedStyle(sb.querySelector('.wordmark-text')).display==='none'?'text-hidden':'text-shown',getComputedStyle(sb.querySelector('#sidebar-nav')).display==='none'?'nav-hidden':'nav-shown'].join('|');})()`)
	if want := "false|null|visible|bd-hidden|false|marker-kept|260|frame-beside-sidebar|gear-in-row|text-shown|nav-shown"; drawerState != want {
		t.Fatalf("hover-expanded assistant sidebar state = %q, want %q", drawerState, want)
	}
	if got := ocDocCount(); got != ocDocBefore {
		t.Fatalf("expanding the sidebar reloaded the iframe document (document responses %d -> %d)", ocDocBefore, got)
	}
	tab.settle(2 * time.Second)
	tab.shot("c01d-sidebar-expanded-live")

	// Moving the pointer away folds the sidebar back to the 56px left rail.
	tab.parkPointerAway()
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-56)<0.5`, "assistant sidebar hover-folded (live)", 5*time.Second)
	foldedState := tab.jsStr(`(function(){var sb=document.getElementById('sidebar');var main=document.querySelector('.app-main');var bd=document.getElementById('home-drawer-backdrop');return [String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',String(main.hasAttribute('inert')),String(Math.round(sb.getBoundingClientRect().width)),getComputedStyle(sb.querySelector('.wordmark-text')).display==='none'?'text-hidden':'text-shown'].join('|');})()`)
	if want := "false|null|bd-hidden|false|56|text-hidden"; foldedState != want {
		t.Fatalf("hover-folded assistant sidebar state = %q, want %q", foldedState, want)
	}

	// Hover open again, then the expanded Sandboxes link restores the normal shell.
	tab.hoverSelector("#sidebar", "c-rail-hover-exit")
	tab.waitExpr(`Math.abs(document.getElementById('sidebar').getBoundingClientRect().width-260)<0.5`, "assistant sidebar hover-expanded (live exit)", 5*time.Second)
	tab.call(`(function(){var a=document.querySelector('#sidebar-nav a[href="#/"]');if(!a)return 'NOLINK';a.click();return 'OK';})()`, "c-drawer-sandboxes")
	tab.parkPointerAway()
	tab.waitExpr(`location.hash === '#/'`, "dashboard hash (live assistant exit)", 20*time.Second)
	tab.waitExpr(`(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');return app.getAttribute('data-shell')==='panel'&&!sb.hasAttribute('inert')&&document.getElementById('sandbox-settings-button')===null&&!document.getElementById('assistant-frame');})()`, "normal shell restored (live)", 20*time.Second)
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost leaving the live assistant (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()
	tab.shot("c01e-shell-restored-live")

	// Re-enter the sandbox page via the dashboard card link and continue the
	// existing walk from the normal shell.
	tab.clickTextLike("a", wizardSandbox, "c-reopen-card")
	tab.wantTextTimeout("Stop sandbox", "c-sandbox-page-reentered", 30*time.Second)
	tab.shot("c01f-sandbox-page-reentered")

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
		if ok := tab.js(`(function(){var s=document.querySelector('.sb-status.is-running');return !!(s&&norm(s.textContent)==='Running')&&!document.querySelector('.job-strip');})()`); ok == true {
			break
		}
		if time.Now().After(restartBackDeadline) {
			tab.shot("FAILED-c-restart-back")
			t.Fatal(`the sandbox page header never showed Running again after the restart job finished`)
		}
		time.Sleep(500 * time.Millisecond)
	}
	tab.shot("c01b-restarted")

	// Card-verb readiness is cardAction's job now (it polls while the
	// matched button exists but is disabled): the "Docker: off" markers
	// added in ae246ad are deleted — that line renders from a THIN state
	// (the Add-ons default desc) and never gated the detail DTO.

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

	// The set-password flow (the Change modal): a mismatch refuses inline and
	// leaves the modal mounted; a valid match queues the job and the strip
	// narrates it; once the box is back, the next Reveal shows EXACTLY the
	// set value — the job response never carries it.
	// Exotic on purpose: quotes, backslash and UTF-8 must survive the modal,
	// the route, the systemd-quoted guest env file and the Reveal verbatim
	// (no spaces: the read goes through norm, which collapses whitespace).
	const setPw = `pa"sswör\d-1`
	tab.cardAction("Password", "Change", "c-pw-open")
	tab.setField("New password", setPw)
	tab.setField("Repeat new password", setPw+"X")
	tab.modalClick("Set", "c-pw-mismatch")
	tab.wantTextTimeout("do not match", "c-pw-mismatch-err", 10*time.Second)
	tab.setField("Repeat new password", setPw)
	tab.modalClick("Set", "c-pw-set")
	// The set bounces the box. Wait for the job's COMPLETION line on the
	// card — never off button states: right after acceptance the strip has
	// not rendered yet, so a disabled-probe reads "free" mid-bounce and the
	// next step clicks into a running job (the restore gate caught exactly
	// that race before this wait existed).
	tab.wantTextTimeout("New password set.", "c-pw-done", 240*time.Second)
	tab.cardAction("Password", "Reveal", "c-pw-reveal")
	reSet := ""
	revealDeadline := time.Now().Add(20 * time.Second)
	for {
		reSet = tab.jsStr(`(function(){var c=cardByTitle('Password');var d=c&&c.querySelector('.card-desc, .mono-value');return d?norm(d.textContent):'';})()`)
		if reSet == setPw {
			break
		}
		if reSet != "" && !strings.Contains(reSet, "•") {
			t.Fatalf("Reveal after set showed %q, want exactly %q", reSet, setPw)
		}
		if time.Now().After(revealDeadline) {
			t.Fatalf("Reveal after set never settled on %q (last read %q)", setPw, reSet)
		}
		// The set job's completion path re-renders the card, and a full
		// re-render re-hides any revealed secret (the card rebuilds on its
		// dots): a value revealed a moment before the wipe is gone. While
		// it stays dots, click again — Reveal is a GET, a running job
		// cannot refuse it.
		tab.cardAction("Password", "Reveal", "c-pw-retry")
		time.Sleep(300 * time.Millisecond)
	}
	// NOTE: like c02, this screenshot contains a throwaway fixture password.
	tab.shot("c02b-password-set-revealed")
	tab.cardAction("Password", "Hide", "c-pw-hide")
	tab.wantTextTimeout("••••••••••••", "c-pw-hidden", 10*time.Second)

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
	tab.wantTextTimeout("Stopped", "c-page-stopped", 30*time.Second)
	tab.shot("c10-stopped")

	// Start again from the DASHBOARD (Start lives there), then pin RUNNING.
	tab.navigate(fix.baseURL + "#/")
	tab.wantTextTimeout("Stopped", "c-dash-stopped", 30*time.Second)
	tab.shot("c11-dash-stopped")
	tab.clickText("button", "Start", "c-dash-start")
	tab.wantTextTimeout("Starting", "c-start-chip", 30*time.Second)
	fix.waitSandboxStatus(t, wizardSandbox, "on", 5*time.Minute)
	tab.wantTextTimeout("Running", "c-running-again", 2*time.Minute)
	tab.shot("c12-started-again")

	// Final stop (teardown hygiene, not a UI pin — the Stop verb was pinned
	// through its modal above): Go-side job, then the dashboard proves it.
	if err := fix.postJobQuiet("/api/sandboxes/"+url.PathEscape(vmSandboxID)+"/stop", nil, 3*time.Minute); err != nil {
		t.Errorf("final stop: %v", err)
	}
	tab.reload()
	tab.wantTextTimeout("Stopped", "c-final-stopped", 30*time.Second)
	tab.shot("c13-final-stopped")

	// Restore gate, LEGAL side: with the sandbox stopped (as it is now —
	// that final stop doubles as this setup), entering the sandbox page and
	// choosing a seeded backup ARMS Restore. It is then cancelled, NEVER
	// clicked: a live restore would boot a VM, which this scenario is not
	// authorized to do — enabling is the pin, exercising the verb is not.
	tab.navigate(fix.baseURL + "#/s/" + url.PathEscape(vmSandboxID))
	tab.wantTextTimeout("Restore a backup", "c-restore-page-reentered", 30*time.Second)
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

	// Re-arm the LIVE premise for the Add-ons pins below. The walk stopped
	// this box for the restore-armed gate (that final stop doubles as that
	// gate's setup), and the shipped Add-ons modal shows its conditional
	// restart note only while the page is RUNNING (sandboxmodals.js gates
	// restartNote on page.isRunning() && the web draft differs) — an
	// off-bounce for a stopped box would also be a next-start save, not
	// the restart job this pin is about. So start the box again through
	// the proven dashboard Start step (same flow (c) pinned above), with
	// the Go status poll and the dashboard RUNNING chip as the wait — no
	// blind sleeps. Re-entering the sandbox page follows; the card line
	// doubles as the render wait and re-pins the web-on desc form on a
	// running box.
	tab.navigate(fix.baseURL + "#/")
	tab.wantTextTimeout("Stopped", "c-dash-stopped-for-addons", 30*time.Second)
	tab.clickText("button", "Start", "c-dash-start-for-addons")
	tab.wantTextTimeout("Starting", "c-start-chip-for-addons", 30*time.Second)
	fix.waitSandboxStatus(t, wizardSandbox, "on", 5*time.Minute)
	tab.wantTextTimeout("Running", "c-running-for-addons", 2*time.Minute)
	tab.shot("c12b-started-for-addons")
	tab.navigate(fix.baseURL + "#/s/" + url.PathEscape(vmSandboxID))
	tab.wantTextTimeout("Docker: off · Web browse: on", "c-addons-card-on-live", 30*time.Second)

	// Add-ons modal, web-ON state — the carry-over from (b)'s wizard (the
	// box was CREATED web-on; nothing here has toggled it yet). The web row's
	// pressed toggle reads "On" (aria-pressed true), the docker row keeps its
	// own pressed toggle pill "Off" (aria-pressed), and NO provider tiles exist anywhere in the modal — the
	// pipe era's web row is a plain {enabled} toggle with no catalog. The
	// save verb is the plain "Save": no gate/confirm shape exists in the
	// app any more at all (the provider era's two-step verbs were deleted
	// with it).
	webPillState := func() string {
		return tab.jsStr(`(function(){var r=all('.modal .addon-row').find(function(x){var t=x.querySelector('.tile-title');return t&&norm(t.textContent)==='Web browse';});var p=r?r.querySelector('button.pill'):null;return p?norm(p.textContent)+'|'+String(p.getAttribute('aria-pressed')):'NOPILL';})()`)
	}
	tab.cardAction("Add-ons", "Manage", "c-open-addons-modal")
	if got := webPillState(); got != "On|true" {
		t.Fatalf(`web browse pill in the Add-ons modal = %q, want "On|true" (pressed toggle, no dropdown chevron)`, got)
	}
	if got := tab.jsStr(`(function(){var r=all('.modal .addon-row').find(function(x){var t=x.querySelector('.tile-title');return t&&norm(t.textContent)==='Docker';});var p=r?r.querySelector('button.pill'):null;return p?norm(p.textContent):'NOPILL';})()`); got != "Off" {
		t.Fatalf(`docker pill in the Add-ons modal = %q, want the untouched "Off"`, got)
	}
	if n := tab.js(`all('.modal label.wiz-tile').length`); fmt.Sprint(n) != "0" {
		t.Fatalf(`provider tiles still exist in the Add-ons modal (count %v); the pipe era has none`, n)
	}
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');var b=m?matchEl(Array.from(m.querySelectorAll('button')),'Save',false):null;return b?norm(b.textContent):'NOSAVE';})()`); got != "Save" {
		t.Fatalf(`save verb = %q, want plain "Save" — the provider era's two-step verbs are deleted`, got)
	}
	tab.shot("c14b-web-addons-modal")
	tab.modalClick("Cancel", "c-close-addons-modal") // Cancel, not Save: nothing here PATCHes yet
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-addons-modal-open")
			t.Fatal("the Add-ons modal did not close on Cancel")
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
	// label. The provider era's second chip source is GONE: no
	// automatically added vendor chip, no "Added by web browse" title, no
	// merge wiring of any kind — every chip here is a plain user chip
	// with a ×.
	//
	// The walk doubles as the mode-carry-over proof: (b) created this box
	// MODEL-ONLY with web on, so the modal's selected tile must still be
	// "Nothing but the model (default)" — the wizard no longer interlocks
	// web onto sites; the sites editor is only mounted by the DRAFT click
	// below, and Cancel keeps the saved mode model-only.
	tab.cardAction("Internet access", "Change", "c-open-internet-modal")
	tab.wantText("Nothing is deleted when the internet option changes.", "c-internet-modal")
	if got := tab.jsStr(`(function(){var t=document.querySelector('.modal label.wiz-tile.is-selected');if(!t)return 'NONE';var b=t.querySelector('.tile-title');var i=t.querySelector('input[type=radio]');return norm(b?b.textContent:'')+'|'+String(i?i.checked:false);})()`); got != "Nothing but the model (default)|true" {
		t.Fatalf(`selected internet tile on the web-on model-only box = %q, want %q — web browse never moved the mode`, got, "Nothing but the model (default)|true")
	}
	// The modal's tiles ARE the wizard's label.wiz-tile/.tile-title
	// (columns=true only swaps the container class), so pickTile fits as-is.
	// This click is a real draft change (the saved mode is model-only), so
	// it fires the change event and mounts the sites editor.
	tab.pickTile("Only these sites")
	tab.wantText("+ add site", "c-sites-editor-mounted")
	chipsJS := `(function(){return JSON.stringify(all('.modal .chip-item').map(function(c){var n=c.firstChild;return norm(n?n.textContent:'');}))})()`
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

	// A fresh sites draft on this box carries NO chips — nothing is merged
	// in by the web add-on any more.
	wantChips(`[]`, "c-chips-empty-draft")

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

	// Every chip is removable now: the provider era's chip without a × is
	// deleted, so each entry carries its own .chip-x.
	if ok := tab.js(`(function(){var seen={};all('.modal .chip-item').forEach(function(c){seen[norm(c.firstChild?c.firstChild.textContent:'')]=!!c.querySelector('.chip-x');});return seen['bbc.co.uk']===true&&seen['example.com']===true;})()`); ok != true {
		tab.shot("FAILED-c-chip-x-shape")
		t.Fatal(`every user chip must carry a .chip-x (bbc.co.uk and example.com do not)`)
	}

	// Blur-auto-add (the b96db6a deferred re-render path) is NOT pinned
	// live: setField writes the value programmatically, so the input never
	// has focus and no real blur fires; forcing synthetic FocusEvents would
	// pin the harness, not the browser. The blur path is reviewer-verified
	// only — the add-button path above is the live pin.
	tab.shot("c15-internet-url-chips")
	tab.shot("c16-internet-chips-plain") // plain user chips only, no vendor chip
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

	// Assistant modal: the Context window field is the existing-box PATCH
	// surface for the model's token window — the create wizard's field (pinned
	// in (b)) is the other half. (b) created this box with context 512000 (its
	// wizard pin set the field), so the modal PREFILLS that stored value and
	// lets the operator correct it; the old hardcoded 124000 had no UI to fix
	// one. Cancel, never Save: a context PATCH bounces the live box and would
	// derail the Add-ons web-off pin right after this.
	tab.cardAction("Assistant", "Change", "c-open-assistant-modal")
	if got := tab.jsStr(`(function(){var l=fieldNode('Context window');if(!l)return 'NOFIELD';var inp=l.querySelector('input');if(!inp)return 'NOINPUT';if(inp.type!=='number')return 'TYPE:'+inp.type;if(inp.min!=='1')return 'MIN:'+inp.min;return 'OK';})()`); got != "OK" {
		t.Fatalf("context window field in the Assistant modal = %s, want OK (a number input, min 1)", got)
	}
	if got := tab.jsStr(`fieldValue('Context window')`); got != "512000" {
		t.Fatalf("context window prefill = %q, want 512000 (the context_size (b) created this box with)", got)
	}
	// Editable: a new number takes (draft state; Cancel discards it).
	tab.setField("Context window", "262144")
	if got := tab.jsStr(`fieldValue('Context window')`); got != "262144" {
		t.Fatalf("context window after set = %q, want 262144", got)
	}
	tab.wantText("The model's context window, in tokens.", "c-context-help")
	// Interim MIN-4: the wizard's blank-means-detect meaning rides beside the
	// pinned sentence as adjacent helper copy (reframed for this modal's true
	// contract — an existing box keeps a resolved positive number).
	tab.wantText("A new sandbox can leave this blank to detect it from the model server; 256000 is used when detection fails.", "c-context-help-mirror")
	tab.shot("c16b-assistant-modal")
	tab.modalClick("Cancel", "c-close-assistant-modal")
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-assistant-modal-open")
			t.Fatal("the Assistant modal did not close on Cancel")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Port forwarding card + modal: the card shows the honest "None" (this
	// fixture box has no forwards), and the modal walks the draft WITHOUT
	// saving — a forwards PATCH on this LIVE box would bounce it and derail
	// the Add-ons web-off pin right after (same reasoning as the Assistant
	// modal pin above). The restart note is gated on live-AND-differs (the
	// addons-modal rule — the PATCH bounces only on a real change), and the
	// client's range refusal mirrors the route's invalid_forwards sentence.
	portsCardDesc := func() string {
		return tab.jsStr(`(function(){var c=all('.card.mgmt-card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='Port forwarding';});if(!c)return 'NOCARD';var d=c.querySelector('.card-desc');return d?norm(d.textContent):'NODESC';})()`)
	}
	if got := portsCardDesc(); got != "None" {
		t.Fatalf("Port forwarding card desc = %q, want None (the fixture box has no forwards)", got)
	}
	restartNoteState := func() string {
		return tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var n=Array.from(m.querySelectorAll('p.panel-note')).find(function(x){return norm(x.textContent).indexOf('This restarts the sandbox')===0;});if(!n)return 'NONOTE';return n.hidden?'HIDDEN':'VISIBLE';})()`)
	}
	lanToggleState := func() string {
		return tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var l=Array.from(m.querySelectorAll('label.field')).find(function(x){var s=x.querySelector('.field-label');return s&&norm(s.textContent)==='Expose forwarded ports on the LAN';});if(!l)return 'NOTOGGLE';var b=l.querySelector('input[type=checkbox]');if(!b)return 'NOBOX';var w=Array.from(m.querySelectorAll('p.panel-note')).find(function(y){return norm(y.textContent).indexOf('LAN exposure means anyone')===0;});if(!w)return 'NOWARN';return (b.checked?'ON':'OFF')+' WARN:'+(w.hidden?'HIDDEN':'VISIBLE');})()`)
	}
	setLanToggle := func(on bool) string {
		checked := "false"
		if on {
			checked = "true"
		}
		return tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var l=Array.from(m.querySelectorAll('label.field')).find(function(x){var s=x.querySelector('.field-label');return s&&norm(s.textContent)==='Expose forwarded ports on the LAN';});if(!l)return 'NOTOGGLE';var b=l.querySelector('input[type=checkbox]');b.checked=` + checked + `;b.dispatchEvent(new Event('change',{bubbles:true}));return 'OK';})()`)
	}
	tab.cardAction("Port forwarding", "Manage", "c-open-ports-modal")
	tab.wantText("The server itself can always reach the forwarded ports.", "c-ports-note-lan")
	tab.wantText("The app inside the sandbox must listen on all interfaces (for example --host 0.0.0.0). A server bound only to the sandbox's own 127.0.0.1 is not reachable.", "c-ports-note-bind")
	// Fixture box: toggle off, warning hidden; draft == saved on a live box,
	// so the restart note stays hidden.
	if got := lanToggleState(); got != "OFF WARN:HIDDEN" {
		t.Fatalf("ports modal LAN toggle initial state = %s, want OFF WARN:HIDDEN", got)
	}
	if got := restartNoteState(); got != "HIDDEN" {
		t.Fatalf("ports modal restart note with an unchanged draft = %s, want HIDDEN (the PATCH bounces only on a real change)", got)
	}
	// Checking the toggle on a live box arms the note and shows the warning;
	// unchecking disarms both again (the changed-only rule covers the toggle).
	if got := setLanToggle(true); got != "OK" {
		t.Fatalf("LAN toggle check = %s, want OK", got)
	}
	if got := lanToggleState(); got != "ON WARN:VISIBLE" {
		t.Fatalf("ports modal LAN toggle after checking = %s, want ON WARN:VISIBLE", got)
	}
	if got := restartNoteState(); got != "VISIBLE" {
		t.Fatalf("ports modal restart note after checking the LAN toggle on a live box = %s, want VISIBLE", got)
	}
	if got := setLanToggle(false); got != "OK" {
		t.Fatalf("LAN toggle uncheck = %s, want OK", got)
	}
	if got := lanToggleState(); got != "OFF WARN:HIDDEN" {
		t.Fatalf("ports modal LAN toggle after unchecking = %s, want OFF WARN:HIDDEN", got)
	}
	if got := restartNoteState(); got != "HIDDEN" {
		t.Fatalf("ports modal restart note after unchecking the LAN toggle = %s, want HIDDEN", got)
	}
	// Add 3000: the chip lands and the note flips visible (live + differs).
	tab.setField("Port", "3000")
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var b=matchEl(Array.from(m.querySelectorAll('button')),'+ add port',false);if(!b)return 'NOADD';b.click();return 'OK';})()`); got != "OK" {
		t.Fatalf("add-port click = %s, want OK", got)
	}
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var c=m.querySelectorAll('.chip-item');if(c.length!==1)return 'COUNT:'+c.length;return norm(c[0].textContent).indexOf('3000')===0?'OK':'TEXT:'+norm(c[0].textContent);})()`); got != "OK" {
		t.Fatalf("chip after adding 3000 = %s, want OK", got)
	}
	if got := restartNoteState(); got != "VISIBLE" {
		t.Fatalf("ports modal restart note after adding a port on a live box = %s, want VISIBLE", got)
	}
	// The client mirrors the route's range refusal: 80 never becomes a chip.
	tab.setField("Port", "80")
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var b=matchEl(Array.from(m.querySelectorAll('button')),'+ add port',false);if(!b)return 'NOADD';b.click();var e=m.querySelector('.error-line');if(!e||e.hidden)return 'NOLINE';if(norm(e.textContent)!=='Ports must be between 1024 and 65535.')return 'TEXT:'+norm(e.textContent);if(m.querySelectorAll('.chip-item').length!==1)return 'CHIPS:'+m.querySelectorAll('.chip-item').length;return 'OK';})()`); got != "OK" {
		t.Fatalf("80-port refusal = %s, want OK (range line shown, no chip added)", got)
	}
	// × removes the chip; the note flips hidden again.
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var x=m.querySelector('.chip-item .chip-x');if(!x)return 'NOX';x.click();if(m.querySelectorAll('.chip-item').length!==0)return 'CHIPS';var n=Array.from(m.querySelectorAll('p.panel-note')).find(function(y){return norm(y.textContent).indexOf('This restarts the sandbox')===0;});return (n&&n.hidden)?'OK':'NOTE';})()`); got != "OK" {
		t.Fatalf("chip removal = %s, want OK (chip gone, note hidden again)", got)
	}
	tab.shot("c16c-ports-modal")
	tab.modalClick("Cancel", "c-close-ports-modal")
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-ports-modal-open")
			t.Fatal("the Port forwarding modal did not close on Cancel")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got := portsCardDesc(); got != "None" {
		t.Fatalf("Port forwarding card desc after Cancel = %q, want None (the Cancel persisted nothing)", got)
	}

	// Global instructions card + modal (fixed part locked): the card says
	// "Standard notice" (this fixture box stores no editable text), and the
	// modal shows the server-rendered FIXED part read-only (pre.notice-fixed,
	// polled — it carries this box's mapping section) with an EMPTY textarea
	// for the operator's own text. The draft walks WITHOUT saving: an
	// instructions PATCH on this LIVE box would bounce it and derail the
	// Add-ons web-off pin right after (same reasoning as the pins above).
	// The restart note is gated on live-AND-differs against the SAVED
	// editable text: untouched keeps it hidden; typing arms it; Reset to
	// default clears and disarms.
	instrCardDesc := func() string {
		return tab.jsStr(`(function(){var c=all('.card.mgmt-card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='Global instructions';});if(!c)return 'NOCARD';var d=c.querySelector('.card-desc');return d?norm(d.textContent):'NODESC';})()`)
	}
	if got := instrCardDesc(); got != "Standard notice" {
		t.Fatalf("Global instructions card desc = %q, want Standard notice (the fixture box stores no instructions)", got)
	}
	instrRestartNote := func() string {
		return tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var n=Array.from(m.querySelectorAll('p.panel-note')).find(function(x){return norm(x.textContent).indexOf('This restarts the sandbox')===0;});if(!n)return 'NONOTE';return n.hidden?'HIDDEN':'VISIBLE';})()`)
	}
	instrTextarea := func(exprTail string) string {
		return tab.jsStr(`(function(){var l=fieldNode('Your instructions');if(!l)return 'NOFIELD';var t=l.querySelector('textarea');if(!t)return 'NOTEXTAREA';` + exprTail + `})()`)
	}
	// emptyOK is concatenated INSIDE instrTextarea's IIFE (where `t` is
	// bound): it must be the bare return statement, not its own function.
	emptyOK := `return t.value===''?'EMPTY':'NONEMPTY:'+t.value.slice(0,40);`
	fixedOK := `(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var p=m.querySelector('pre.notice-fixed');if(!p)return 'NOPRE';return p.textContent.indexOf('# You are running inside an agent-sandbox VM')===0?'FIXED':'NO:'+p.textContent.slice(0,40);})()`
	tab.cardAction("Global instructions", "Manage", "c-open-instructions-modal")
	tab.wantText("The agent receives the fixed part below at every boot, followed by your text.", "c-instructions-note")
	// The textarea holds ONLY the operator's text: empty on this box — the
	// fixed part is not in it and must not be edited away.
	if got := instrTextarea(emptyOK); got != "EMPTY" {
		t.Fatalf("instructions textarea on open = %s, want EMPTY (the fixed part is not in the textarea)", got)
	}
	// The fixed part is a lazy per-sandbox fetch: poll until it lands.
	for fixedAt := time.Now().Add(10 * time.Second); ; {
		if got := tab.jsStr(fixedOK); got == "FIXED" {
			break
		} else if time.Now().After(fixedAt) {
			tab.shot("FAILED-c-instructions-fixed")
			t.Fatalf("instructions modal fixed part = %s, want the server-rendered standing notice (GET /api/sandboxes/{id}/notice)", got)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Untouched draft == saved: the restart note stays hidden.
	if got := instrRestartNote(); got != "HIDDEN" {
		t.Fatalf("instructions modal restart note with the untouched draft = %s, want HIDDEN (the PATCH bounces only on a real change)", got)
	}
	// Typing a changed text on the live box arms the restart note.
	tab.setField("Your instructions", "Always answer in haiku.")
	if got := instrRestartNote(); got != "VISIBLE" {
		t.Fatalf("instructions modal restart note after typing on a live box = %s, want VISIBLE", got)
	}
	// Reset to default: the textarea clears (back to the standard notice
	// alone) and the note disarms.
	tab.modalClick("Reset to default", "c-instructions-reset")
	if got := instrTextarea(emptyOK); got != "EMPTY" {
		t.Fatalf("instructions textarea after Reset to default = %s, want EMPTY", got)
	}
	if got := instrRestartNote(); got != "HIDDEN" {
		t.Fatalf("instructions modal restart note after Reset to default = %s, want HIDDEN", got)
	}
	tab.shot("c16d-instructions-modal")
	tab.modalClick("Cancel", "c-close-instructions-modal")
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-instructions-modal-open")
			t.Fatal("the Global instructions modal did not close on Cancel")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got := instrCardDesc(); got != "Standard notice" {
		t.Fatalf("Global instructions card desc after Cancel = %q, want Standard notice (the Cancel persisted nothing)", got)
	}

	// Toggle web browse OFF in the Add-ons modal and SAVE: re-opening first
	// pins that the earlier Cancel left the draft untouched (pill still
	// pressed toggle "On"). The toggle re-render mounts no tiles (the pipe era has none
	// at all) and the save verb stays plain "Save" — no gate verbs exist
	// any more. With the 2026-12-02 amended rule the add-ons PATCH
	// changing the WEB row DOES bounce a live box (sandbox_routes.go
	// webRowChanged — a per-sandbox safety kill-switch), and the box is
	// LIVE here — the walk stopped it for the restore-armed gate and the
	// c12b dashboard Start step brought it back — so the Save rides the same
	// Stop+Run restart job the header Restart verb was pinned on above —
	// the job strip narrates the bounce; the savedForNextStart toast
	// belongs to STOPPED boxes only now. The card line flips to
	// "Web browse: off" on the page's post-job re-read. The box STAYS in
	// model-only mode (off-means-nothing-moves; the wizard carries no
	// interlock either). NOT toggled back on: the suite stays cheap, the
	// off-means-off boot side is e2e-pinned (tests/e2e/web_test.go), and
	// nothing after this point in (c) needs web on.
	tab.cardAction("Add-ons", "Manage", "c-open-addons-off-modal")
	if got := webPillState(); got != "On|true" {
		t.Fatalf(`web browse pill after the earlier Cancel = %q, want the untouched "On|true"`, got)
	}
	tab.call(`(function(){var r=all('.modal .addon-row').find(function(x){var t=x.querySelector('.tile-title');return t&&norm(t.textContent)==='Web browse';});if(!r)return 'NOROW:Web browse';var p=r.querySelector('button.pill');if(!p)return 'NOPILL';p.click();return 'OK';})()`, "c-web-pill-off")
	if got := webPillState(); got != "Off|false" {
		t.Fatalf(`web browse pill after the off-toggle = %q, want "Off|false"`, got)
	}
	if n := tab.js(`all('.modal label.wiz-tile').length`); fmt.Sprint(n) != "0" {
		t.Fatalf(`tiles appeared in the Add-ons modal after the off-toggle (count %v); the pipe-era row never carries a picker`, n)
	}
	if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');var b=m?matchEl(Array.from(m.querySelectorAll('button')),'Save',false):null;return b?norm(b.textContent):'NOSAVE';})()`); got != "Save" {
		t.Fatalf(`save verb after switching web off = %q, want plain "Save" — switching OFF never arms a confirmation`, got)
	}
	// The add-ons modal's conditional restart note (digest-pinned copy,
	// same sentence the Internet/Assistant modals show): live box AND the
	// web row differs from saved, so the note is visible BEFORE the Save
	// (a docker-only draft would not show it — it never bounces).
	tab.wantText("This restarts the sandbox to apply the change.", "c-addons-off-restart-note")
	tab.shot("c17-addons-off-modal")
	tab.modalClick("Save", "c-addons-off-save")
	// The bounce itself: the PATCH answered restart:true with the job, and
	// the page's strip narrates it — the verbatim same sentence the header
	// Restart step pins ("Restarting e2e-browser…").
	tab.wantTextTimeout("Restarting "+wizardSandbox+"…", "c-addons-off-strip", 30*time.Second)
	tab.shot("c17a-addons-off-restarting")
	for goneAt := time.Now().Add(10 * time.Second); ; {
		if tab.js(`!document.querySelector('.modal')`) == true {
			break
		}
		if time.Now().After(goneAt) {
			tab.shot("FAILED-c-addons-off-modal-open")
			t.Fatal("the Add-ons modal did not close on the web-off Save")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// The house bounce wait (same shape as the header Restart step): Go
	// state truth first (status on AND no live job for the sandbox), then
	// the page header back to RUNNING with the strip gone.
	fix.waitSandboxStatus(t, wizardSandbox, "on", 3*time.Minute)
	addonsOffBackDeadline := time.Now().Add(30 * time.Second)
	for {
		if ok := tab.js(`(function(){var s=document.querySelector('.sb-status.is-running');return !!(s&&norm(s.textContent)==='Running')&&!document.querySelector('.job-strip');})()`); ok == true {
			break
		}
		if time.Now().After(addonsOffBackDeadline) {
			tab.shot("FAILED-c-addons-off-back")
			t.Fatal("the sandbox page header never showed Running again after the web-off restart job finished")
		}
		time.Sleep(500 * time.Millisecond)
	}
	tab.wantTextTimeout("Docker: off · Web browse: off", "c-addons-web-off-card", 30*time.Second)
	if txt := tab.jsStr(`cardText('Add-ons')`); strings.Contains(txt, "Web browse: on") {
		t.Fatalf(`the Add-ons card still claims web browse on after the off-save: %q`, txt)
	}
	tab.shot("c17b-addons-off-card")

	tab.checkNoDialogs() // the XSS tripwire across the whole (c) walk
	tab.checkAirGap()
}

// ------------------------ (d) server page flows --------------------------

// TestServerPageFlows pins the This-server page without any VM: the web
// browse state card's honest branch (service rows when the host's docker
// answers, the absence sentence when it does not), the model card's Test
// answer, the Change modal's prefill (host/port echoed, key NEVER shipped
// back) and its two-step arm, the passphrase change round trip with its
// empirical copy ("this page stays signed in"), the in-page session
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
	tab.wantText("Your sandboxes", "d-dashboard-header")
	// The authed chrome is back for a signed-in visitor (the guest half is
	// pinned in (a)/(e)).
	if got := tab.jsStr(navVisibilityExpr()); got != "visible/visible" {
		t.Fatalf("authed chrome did not return after sign-in (sidebar-nav/new-sandbox: %s)", got)
	}
	tab.wantText("No sandboxes yet.", "d-dashboard")
	tab.shot("d01-dashboard")
	tab.clickText("a", "System Settings", "d-nav-server")
	tab.wantTextTimeout("System image", "d-server-page", 30*time.Second)
	// The active-nav marker points at System Settings (the shell's
	// wayfinding, shell.js setActiveNav); the Sandboxes link is not active.
	if got := tab.jsStr(activeNavExpr("#/server")); got != "active|page" {
		t.Fatalf("System Settings nav active marker = %q, want active|page", got)
	}
	if got := tab.jsStr(activeNavExpr("#/")); got != "inactive|null" {
		t.Fatalf("Sandboxes nav active marker = %q, want inactive|null", got)
	}
	tab.shot("d02-server-page")

	// Web browse card (Plan E, read-only): which branch the page must show
	// IS the running host's docker state at test time — the route's Status
	// call doubles as the availability probe — so the Go side reads the
	// route through the page's own fetch first and pins the card to the
	// branch that answer says honest (the same two-branch contract
	// internal/api's TestServerWebServiceRoute pins server-side).
	webRaw := fmt.Sprint(tab.jsAsync(`fetch('/api/server/web-service',{credentials:'same-origin'}).then(function(r){return r.text();})`))
	switch {
	case strings.Contains(webRaw, `"available":true`):
		for _, name := range []string{"asb-searxng", "asb-tor", "asb-reader"} {
			tab.wantTextTimeout(name, "d-web-service-"+name, 30*time.Second)
		}
		if txt := tab.jsStr(`cardText('Web browse')`); txt == "" {
			t.Fatalf("Web browse card text = %q, want the three service rows", txt)
		}
	case strings.Contains(webRaw, `"available":false`):
		tab.wantTextTimeout("this server has no Docker daemon running — web browse needs it.", "d-web-service-absent", 30*time.Second)
	default:
		t.Fatalf("web-service envelope carries no available flag: %q", webRaw)
	}
	tab.shot("d02b-web-services")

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
	// pre-apply), continue to dark + reload + localStorage. The toggle now
	// lives in the sidebar footer (the Homebase shell, Task 3.1) — pinned
	// in place and visible on desktop BEFORE it is exercised; the cycle
	// itself is the same one the palette action rides (app.js).
	if got := tab.jsStr(`(function(){var b=document.getElementById('theme-toggle');if(!b)return 'NOTOGGLE';if(!b.closest('.sidebar-footer'))return 'NOFOOTER';var s=getComputedStyle(b);if(s.display==='none')return 'DISPLAY-NONE';if(b.getClientRects().length===0)return 'NO-RECTS';return 'OK';})()`); got != "OK" {
		t.Fatalf("theme toggle placement/visibility = %q, want OK (visible in .sidebar-footer on desktop)", got)
	}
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

	// Semantic color contract at runtime (AGENTS.md): the header live dot
	// renders GREEN in dark — a theme may change lightness, never the hue
	// family (a past dark palette made it amber and silently re-signaled
	// every healthy line yellow). And outline buttons must carry readable
	// ink, not the hairline gray that reads as disabled.
	if col := tab.jsStr(`getComputedStyle(document.querySelector('.status-dot.is-live')).backgroundColor`); !greenishCSS(col) {
		t.Fatalf("header live dot is not green-dominant in dark: %s", col)
	}
	btnInk := tab.jsStr(`getComputedStyle(document.querySelector('.btn-outline')).color`)
	if col := tab.jsStr(`getComputedStyle(document.documentElement).getPropertyValue('--line')`); cssRGB(btnInk) == cssRGB(strings.TrimSpace(col)) {
		t.Fatalf("dark outline-button ink equals the hairline color (%s over %s) — controls read as disabled", btnInk, col)
	}
	// Back toward light (dark -> auto, which headless renders light): the
	// dot stays green — same hue family both ways.
	tab.call(`jsClick('#theme-toggle')`, "d-theme-back-auto")
	if got := tab.jsStr(`document.documentElement.getAttribute('data-theme') || 'auto'`); got != "auto" {
		t.Fatalf(`data-theme after third toggle = %q, want auto`, got)
	}
	if col := tab.jsStr(`getComputedStyle(document.querySelector('.status-dot.is-live')).backgroundColor`); !greenishCSS(col) {
		t.Fatalf("header live dot is not green-dominant in auto/light: %s", col)
	}
	tab.shot("d10b-semantic-green-both")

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

// navVisibilityExpr reports whether the auth-aware chrome (#sidebar-nav in
// the sidebar and the topbar's #new-sandbox) is currently shown, as
// "visible/visible", "hidden/hidden", or a mix — the guest/authed halves of
// the Task 2 contract, re-homed into the Homebase shell (Task 3.1).
// getComputedStyle catches both the CSS guest rules (data-authed="false")
// and any inline display:none; an off-canvas drawer keeps display intact
// (it hides via transform/visibility), so this stays honest on phones.
func navVisibilityExpr() string {
	return `(function(){function v(id){var e=document.getElementById(id);return e?(getComputedStyle(e).display==='none'?'hidden':'visible'):'missing';}return v('sidebar-nav')+'/'+v('new-sandbox');})()`
}

// activeNavExpr reports the active-nav marker state of one sidebar nav
// link (by href): "active|page" when the link carries .is-active +
// aria-current="page" — the shell's wayfinding for the current destination
// (shell.js setActiveNav) — and "inactive|null" otherwise.
func activeNavExpr(href string) string {
	return fmt.Sprintf(`(function(){var l=document.querySelector('a.nav-link[href=%s]');if(!l)return 'NOLINK';return (l.classList.contains('is-active')?'active':'inactive')+'|'+String(l.getAttribute('aria-current'));})()`, q(href))
}

// drawerToggleVisibleExpr reports whether the phone drawer's entry point
// (#sidebar-toggle in the topbar) is currently shown. Desktop hides it;
// phones (max-width 899px) must show it — the only door to the sidebar
// there.
func drawerToggleVisibleExpr() string {
	return `(function(){var e=document.getElementById('sidebar-toggle');return e?(getComputedStyle(e).display==='none'?'hidden':'visible'):'missing';})()`
}

// commandTriggerVisibleExpr reports whether the palette trigger is
// EFFECTIVELY visible: "visible" only when its own computed display is not
// none AND it actually renders (offsetParent + client rects). The guest CSS
// hides #topbar WHOLESALE (the trigger's parent), so the trigger's own
// computed display can read inline-flex while nothing renders at all —
// offsetParent/rects are the honest "can the guest see or tap it" test
// (the same pattern guestChromeExpr uses). "visible" or a named hidden
// reason.
func commandTriggerVisibleExpr() string {
	return `(function(){var t=document.getElementById('command-trigger');if(!t)return 'missing';var s=getComputedStyle(t);if(s.display==='none')return 'display-none';if(s.visibility==='hidden')return 'vis-hidden';if(t.offsetParent===null||t.getClientRects().length===0)return 'not-rendered';return 'visible';})()`
}

// guestChromeExpr reports whether the guest-minimal chrome — the wordmark
// and the theme toggle, the only two surfaces a signed-out visitor keeps —
// is actually visible. offsetParent catches display:none subtrees and
// unrendered nodes; computed display/visibility catch the CSS hides. The
// companion inert/aria-hidden pins prove the strip is LIVE chrome, not a
// decorative corpse.
func guestChromeExpr() string {
	return `(function(){function vis(e){if(!e)return 'missing';var s=getComputedStyle(e);if(s.display==='none'||s.visibility==='hidden')return 'hidden';return e.offsetParent!==null?'visible':'hidden';}return vis(document.querySelector('a.wordmark'))+'/'+vis(document.getElementById('theme-toggle'));})()`
}

// footerInViewportExpr reports whether the .footer-note honesty line sits
// inside the window rect (Task 9 m1): a NON-VACUOUS rect (width>0 AND
// height>0 — a zero-size or display-collapsed footer must not pass) whose
// top is at or below the viewport top and whose bottom is at or above the
// viewport bottom. The guest strip used to stack on top of a 100vh main
// column and push this sentence below the fold; the shell's flex column
// keeps it on screen on the guest pages.
func footerInViewportExpr() string {
	return `(function(){var f=document.querySelector('.footer-note');if(!f)return 'NOFOOTER';var r=f.getBoundingClientRect();if(r.width<=0||r.height<=0)return 'EMPTYRECT:'+Math.round(r.width)+'x'+Math.round(r.height);return (r.top>=0&&r.bottom<=window.innerHeight+0.5)?'OK':'OFFSCREEN:'+Math.round(r.bottom)+'of'+window.innerHeight;})()`
}

// sidebarInertExpr reports whether #sidebar currently carries the inert
// attribute, and sidebarAriaHiddenExpr its aria-hidden value — the honest
// visibility contract: inert+aria-hidden exactly when the sidebar is NOT
// effectively visible (phone drawer closed, assistant closed), never when
// it is real chrome (desktop, open drawer, guest strip).
func sidebarInertExpr() string {
	return `String(document.getElementById('sidebar').hasAttribute('inert'))`
}

func sidebarAriaHiddenExpr() string {
	return `String(document.getElementById('sidebar').getAttribute('aria-hidden'))`
}

// waitForShellAuthed polls until #app carries the given data-authed value.
// The shell is guest-first BY DESIGN (the HTML ships data-authed="false" so
// no authenticated chrome can flash), and boot() flips the attribute once
// GET /api/state resolves — so pinning authenticated chrome immediately
// after a navigate() races the boot. Wait for the flip, then pin.
func (b *browserTab) waitForShellAuthed(want string) {
	b.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		got := b.jsStr(`document.getElementById('app').getAttribute('data-authed') || ''`)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			b.shot("FAILED-shell-authed")
			b.t.Fatalf("shell data-authed stayed %q, want %q", got, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// overlayOpen reports whether the create overlay's backdrop is in the DOM —
// the single source of truth for "the wizard is floating over the page".
func (b *browserTab) overlayOpen() bool {
	return fmt.Sprint(b.js(`all('.overlay-backdrop').length`)) != "0"
}

// TestServerChromeAndDialogs (e) pins the surfaces (a)-(d) never opened:
// the shell's digest chip and header nav, the server page's card census
// (seven cards in render order), the System image card's built line and
// Build/Rebuild door (the dialog is opened and cancelled, NEVER committed —
// a build/rebuild is 15–25 minutes), the
// Docker card's honest branch plus the Manage dialog (including its
// empty-name Pull refusal, which must not queue a job), and the Health
// card's honest line with the Details dialog's full report and Close.
// VM-free by construction: no VM verbs; seedGolden (file copies only)
// when ASB_GOLDEN_FROM is set.
func TestServerChromeAndDialogs(t *testing.T) {
	gate(t)
	const pass = "household-e2e-chrome-pass"
	fix := startFixture(t, "chrome", &modelCfg{})
	defer fix.teardown()
	if os.Getenv("ASB_GOLDEN_FROM") != "" {
		seedGolden(t, fix.stateDir)
	}
	fix.bootstrapPassphrase(t, pass)

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	// Dashboard chrome: the sidebar-footer digest — "● ready — 0 sandboxes"
	// once a system image exists, the honest "● setting up — 0 sandboxes"
	// until then (final-review m3) — and the shell nav affordances
	// (index.html): wordmark, the two nav destinations in the sidebar, and
	// the primary "New sandbox" action in the topbar.
	tab.navigate(fix.baseURL + "/")
	// Auth-aware chrome (Task 2, re-homed in the Task 3.1 shell), guest half:
	// on the sign-in screen the visitor has no session, so the nav and the
	// primary action are HIDDEN — a signed-out visitor has no sandboxes to
	// navigate to and cannot create one, so showing them would be a fake
	// affordance. Only the wordmark + theme toggle strip remains.
	tab.wantText("Sign in", "e-signin-guest")
	if got := tab.jsStr(navVisibilityExpr()); got != "hidden/hidden" {
		t.Fatalf("auth-aware chrome did not hide nav + New sandbox for a guest (sidebar-nav/new-sandbox: %s)", got)
	}
	// The sidebar sandbox list is PRESENT in the DOM but guest-hidden (the
	// auth-aware CSS rule): a signed-out visitor has no sandboxes to
	// navigate to, so the list must not render.
	if got := tab.jsStr(`(function(){var l=document.getElementById('sidebar-sandboxes');if(!l)return 'NOLIST';return (getComputedStyle(l).display==='none')?'hidden':'shown';})()`); got != "hidden" {
		t.Fatalf("guest sidebar sandbox list = %q, want hidden (the CSS guest rule)", got)
	}
	// The KEPT half of guest chrome: wordmark + theme toggle visible, and
	// the footer honesty sentence present — hiding the auth-aware chrome
	// must not leave a branded void.
	if got := tab.jsStr(guestChromeExpr()); got != "visible/visible" {
		t.Fatalf("guest chrome lost the wordmark/theme-toggle strip (%s)", got)
	}
	tab.wantText("This page speaks plain HTTP on your local network", "e-guest-footer-note")
	tab.signInUI(pass)
	tab.wantText("No sandboxes yet.", "e-empty-dashboard")
	// The empty dashboard's absent-golden guidance (m6): shown only when the
	// server truly has no system image. (e) seeds a golden exactly when
	// ASB_GOLDEN_FROM is set (see above), so the hint must APPEAR when that
	// env is unset and stay ABSENT when it is set — the same gate the
	// Built-line check further down uses. Asserting it unconditionally would
	// wrongly demand a hint on a server that does have an image.
	const goldenHint = "The server has no system image yet — build one in System Settings first."
	if os.Getenv("ASB_GOLDEN_FROM") == "" {
		tab.wantText(goldenHint, "e-empty-dashboard-golden-hint")
	} else {
		tab.wantAbsent(goldenHint, "e-empty-dashboard-golden-hint-absent", 5*time.Second)
	}
	// The digest is honest about setup state (final-review m3): "ready" only
	// with a system image, "setting up" without — this fixture seeds a golden
	// exactly when ASB_GOLDEN_FROM is set (see above), so the expected word
	// rides the same gate as the golden hint above.
	wantDigest := "ready \u2014 0 sandboxes"
	if os.Getenv("ASB_GOLDEN_FROM") == "" {
		wantDigest = "setting up \u2014 0 sandboxes"
	}
	if txt := tab.jsStr(`norm(document.body.innerText)`); !strings.Contains(txt, wantDigest) {
		t.Fatalf("digest chip missing (%q); page text: %s", wantDigest, snippet(txt, 200))
	}
	// The digest is REAL chrome in the sidebar footer: visible (computed
	// style + client rects, not a hidden leftover) and located inside
	// .sidebar-footer — the shell's placement contract.
	if got := tab.jsStr(`(function(){var s=document.getElementById('server-status');if(!s)return 'NOSTATUS';if(!s.closest('.sidebar-footer'))return 'NOFOOTER';var cs=getComputedStyle(s);if(cs.display==='none')return 'DISPLAY-NONE';if(cs.visibility==='hidden')return 'VIS-HIDDEN';if(s.getClientRects().length===0)return 'NO-RECTS';return 'OK';})()`); got != "OK" {
		t.Fatalf("server-status digest placement/visibility = %q, want OK (visible in .sidebar-footer)", got)
	}
	for _, sel := range []string{"a.wordmark", `a.nav-link[href="#/"]`, `a.nav-link[href="#/server"]`, "#new-sandbox"} {
		if got := fmt.Sprint(tab.js(fmt.Sprintf("all(%s).length", q(sel)))); got == "0" {
			t.Fatalf("shell nav %s missing from the shell", sel)
		}
	}
	// The placement contract: the two nav destinations live in the SIDEBAR
	// nav and the primary action in the TOPBAR (the Homebase shell, Task
	// 3.1) — not merely present, but where the shell puts them.
	if got := tab.jsStr(`(function(){var a=document.querySelector('a.nav-link[href="#/"]');var b=document.querySelector('a.nav-link[href="#/server"]');var n=document.getElementById('new-sandbox');return [(a&&a.closest('#sidebar-nav')?'sidebar':'elsewhere'),(b&&b.closest('#sidebar-nav')?'sidebar':'elsewhere'),(n&&n.closest('#topbar')?'topbar':'elsewhere')].join('|');})()`); got != "sidebar|sidebar|topbar" {
		t.Fatalf("shell placement = %q, want sidebar|sidebar|topbar (nav links in #sidebar-nav, New sandbox in #topbar)", got)
	}
	// The sidebar sandbox list (Phase A): with ZERO sandboxes the list is
	// present-but-HIDDEN and EMPTY — shell.js owns the hidden flip, and a
	// visible empty list (or a stale row) would be a fake affordance on the
	// one dashboard that has nothing to navigate to.
	if got := tab.jsStr(`(function(){var l=document.getElementById('sidebar-sandboxes');if(!l)return 'NOLIST';return (l.hidden?'hidden':'shown')+'|'+String(l.children.length)+'|'+String(all('a.sidebar-sandbox-link').length);})()`); got != "hidden|0|0" {
		t.Fatalf("zero-sandbox sidebar list = %q, want hidden|0|0 (present but hidden, no rows)", got)
	}
	// Auth-aware chrome, authed half: signed in, the nav and the primary
	// action are VISIBLE (the census above proves they exist; this proves
	// they are not left hidden by the guest rule).
	if got := tab.jsStr(navVisibilityExpr()); got != "visible/visible" {
		t.Fatalf("auth-aware chrome hid nav or New sandbox for a signed-in visitor (sidebar-nav/new-sandbox: %s)", got)
	}
	// The palette trigger: present and visible on desktop with its verbatim
	// label and the platform-true kbd hint (shell.js rewrites ⌘K → Ctrl K
	// off macOS; the expected value comes from the page's own navigator).
	wantKbd := tab.jsStr(`/Mac|iP(hone|ad|od)/.test(navigator.platform||navigator.userAgent)?'\u2318K':'Ctrl K'`)
	if got := tab.jsStr(`(function(){var t=document.getElementById('command-trigger');if(!t)return 'NOTRIGGER';var s=getComputedStyle(t);if(s.display==='none')return 'DISPLAY-NONE';if(t.getClientRects().length===0)return 'NO-RECTS';var l=t.querySelector('.command-trigger-label');var k=t.querySelector('.command-kbd');return (l?norm(l.textContent):'NOLABEL')+'|'+(k?norm(k.textContent):'NOKBD');})()`); got != "Search or jump to…|"+wantKbd {
		t.Fatalf("command trigger on desktop = %q, want Search or jump to…|%s", got, wantKbd)
	}
	// Desktop is static chrome: the phone drawer toggle must NOT show here
	// (the sidebar is already on screen — a hamburger would be a fake
	// affordance). The phone half below pins the other direction.
	if got := tab.jsStr(drawerToggleVisibleExpr()); got != "hidden" {
		t.Fatalf("desktop viewport showed the phone drawer toggle (#sidebar-toggle: %s)", got)
	}
	tab.shot("e01-dashboard-chrome")

	// The create overlay (Task 4) — the headline moment, pinned VM-free. It
	// opens a dialog sheet over the CURRENT page (the dashboard stays behind
	// it), steps without navigating, closes on Cancel and on Escape, and —
	// the load-bearing cleanup contract (Review Focus #1) — is dismissed by a
	// route change so a half-finished wizard can never float over another
	// screen.
	tab.clickText("button", "New sandbox", "e-open-overlay")
	if !tab.overlayOpen() {
		t.Fatal("the create overlay did not open from the topbar action")
	}
	tab.wantText("Step 1 of 5 — Name", "e-overlay-step1")
	// Final-review m2: the create gate — a server with no system image says so
	// AT STEP 1 (a blocking notice with the System Settings link) instead of
	// letting the operator walk all five steps to meet the refusal at Create.
	// (e) is VM-free: the gate appears unless a golden was seeded — the same
	// gate the golden hint above uses.
	if os.Getenv("ASB_GOLDEN_FROM") == "" {
		tab.wantText("a sandbox cannot be created until one exists", "e-overlay-gate")
		if got := tab.jsStr(`(function(){var g=document.querySelector('.overlay-sheet .wiz-gate');if(!g)return 'NOGATE';var a=g.querySelector('a');return a&&a.getAttribute('href')==='#/server'?'OK':'NOLINK';})()`); got != "OK" {
			t.Fatalf("wizard gate notice = %q, want OK (blocking notice with a System Settings link)", got)
		}
	} else {
		tab.wantAbsent("a sandbox cannot be created until one exists", "e-overlay-gate-absent", 5*time.Second)
	}
	tab.settle(1500 * time.Millisecond) // let the entrance rise/fade finish so the shot isn't mid-fade
	tab.shot("e05-overlay-open")
	if os.Getenv("ASB_GOLDEN_FROM") == "" {
		// Interim MIN-3: with the gate notice showing, the footer verb is
		// DISABLED on every step — the gate blocks the WALK, not only the
		// final CTA — and the notice's System Settings link is the way
		// forward: it navigates AND dismisses the overlay (the cleanup
		// contract rides the hashchange). The walk pins below belong to the
		// seeded regime, where the wizard is walkable.
		if got := tab.jsStr(`(function(){var b=matchEl(Array.from(document.querySelectorAll('.overlay-sheet .wiz-nav button')),'Next',false);if(!b)return 'NONEXT';return b.disabled?'DISABLED':'ENABLED';})()`); got != "DISABLED" {
			t.Fatalf("wizard Next under the gate = %s, want DISABLED (interim MIN-3)", got)
		}
		tab.js(`(function(){var g=document.querySelector('.overlay-sheet .wiz-gate a');if(!g)return 'NOLINK';g.click();return 'OK';})()`)
		tab.waitExpr(`location.hash === '#/server'`, "gate link exit", 20*time.Second)
		if tab.overlayOpen() {
			t.Fatal("the create overlay survived the gate link's navigation (cleanup contract broken)")
		}
	} else {
		// m2 (Task 11): the name refusal must touch the FIELD, not only the red
		// line — the offending input carries .has-error + aria-invalid while the
		// error is up, and typing a valid name clears the mark AND retires the
		// red line (M-4 fix round: the two never half-clear). Fill-only: nothing
		// here is submitted, the wizard walks below.
		tab.setField("Sandbox name", "Bad Name!!")
		tab.clickText("button", "Next", "e-overlay-name-refused")
		tab.wantTextTimeout("Use letters, digits, spaces or hyphens, and a letter or digit at each end.", "e-overlay-name-line", 10*time.Second)
		const nameFieldExpr = `(function(){var i=document.querySelector('.overlay-sheet input[type="text"]');if(!i)return 'NOINPUT';return (i.classList.contains('has-error')?'err':'clean')+'|'+String(i.getAttribute('aria-invalid'));})()`
		if got := tab.jsStr(nameFieldExpr); got != "err|true" {
			tab.shot("FAILED-e-overlay-name-error")
			t.Fatalf("the refused name did not mark the field (%s), want err|true (m2)", got)
		}
		tab.shot("e05b-overlay-name-error")
		tab.setField("Sandbox name", "overlay-probe")
		if got := tab.jsStr(nameFieldExpr); got != "clean|null" {
			tab.shot("FAILED-e-overlay-name-cleared")
			t.Fatalf("typing a valid name did not clear the field error (%s), want clean|null (m2)", got)
		}
		// M-4 (Task 11 fix round): the red LINE retires with the mark — a clean
		// field beside a live error sentence is a mixed signal.
		const lineExpr = `(function(){var l=document.querySelector('.overlay-sheet .error-line');return l?(l.hidden?'hidden':'shown'):'NOLINE';})()`
		if got := tab.jsStr(lineExpr); got != "hidden" {
			tab.shot("FAILED-e-overlay-name-line-stale")
			t.Fatalf("typing a valid name left the red error line up (%s), want hidden (M-4: mark and line clear together)", got)
		}
		// The gate is off with a seeded golden: the walk proceeds (the
		// seeded regime is where walking is legal).
		tab.clickText("button", "Cancel", "e-overlay-cancel")
		if tab.overlayOpen() {
			t.Fatal("the create overlay did not close on Cancel at step 1")
		}
		tab.clickText("button", "New sandbox", "e-overlay-reopen")
		tab.setField("Sandbox name", "overlay-probe")
		tab.clickText("button", "Next", "e-overlay-next")
		tab.wantText("Step 2 of 5 — Pick your assistant", "e-overlay-step2")
	}
	// The dismiss paths ride BOTH regimes: Cancel (closes the seeded regime's
	// step-2 overlay, or the gated regime's fresh step-1 one), Escape, and —
	// the load-bearing cleanup contract — a route change.
	tab.clickText("button", "New sandbox", "e-overlay-reopen2")
	tab.clickText("button", "Cancel", "e-overlay-cancel2")
	if tab.overlayOpen() {
		t.Fatal("the create overlay did not close on Cancel")
	}
	tab.clickText("button", "New sandbox", "e-overlay-reopen3")
	tab.js(`(function(){document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape'}));return 'OK';})()`)
	if tab.overlayOpen() {
		t.Fatal("the create overlay did not close on Escape")
	}
	// Cleanup contract: a route change dismisses an open overlay.
	tab.clickText("button", "New sandbox", "e-overlay-reopen4")
	tab.clickText("a", "Sandboxes", "e-overlay-nav-away")
	tab.wantText("No sandboxes yet.", "e-overlay-back-dashboard")
	if tab.overlayOpen() {
		t.Fatal("the create overlay survived a route change (cleanup contract broken)")
	}

	// The dashboard ghost tile is a second door into the create overlay: it
	// dispatches asb:create-sandbox and the shell listens (dashboard.js can't
	// import app.js). Pin the wiring so the tile can never go dead.
	tab.clickText("button", "+ New sandbox", "e-ghost-open")
	if !tab.overlayOpen() {
		t.Fatal("the dashboard ghost tile did not open the create overlay")
	}
	tab.clickText("button", "Cancel", "e-ghost-cancel")
	if tab.overlayOpen() {
		t.Fatal("the create overlay did not close from the ghost-tile flow")
	}

	tab.clickText("a", "System Settings", "e-nav-server")
	tab.wantTextTimeout("System image", "e-server-page", 30*time.Second)

	// Card census: exactly the seven management cards, in server.js
	// render order. A renamed, dropped, or reordered card is a visible
	// layout regression.
	wantCards := []string{"System image", "The model", "Docker images", "Web browse", "Household passphrase", "Health & diagnostics", "About & updates"}
	got := fmt.Sprint(tab.js(`all('.mgmt .card-title').map(function(t){return norm(t.textContent);}).join('|')`))
	if got != strings.Join(wantCards, "|") {
		t.Fatalf("server card census = %q, want %q", got, strings.Join(wantCards, "|"))
	}
	// m7 (Task 10): the checklist state stops being a lone 9px dot — every
	// dotted card carries a state chip (dot + clear word) in its title row.
	// The probes land asynchronously, so wait for the full chip set: six of
	// the seven cards carry a dot here (About & updates never does).
	tab.waitExpr(`all('.mgmt .state-chip').length===6`, "server state chips", 30*time.Second)
	if got := tab.jsStr(`(function(){var rows=all('.mgmt .card-title-row');var bad=rows.filter(function(r){var d=r.querySelector('.status-dot');var c=r.querySelector('.state-chip');return (d?1:0)!==(c?1:0);});return bad.length;})()`); got != "0" {
		t.Fatalf("server state chips: %s title rows carry a dot or a chip but not both", got)
	}
	tab.shot("e02-card-census")

	// Branch-tracking upgrade surface (deploy-manifest flow): seed a manifest
	// pointing at a local bare+clone pair (the clone's origin is on disk — no
	// network), and walk the card: tracked line → Check branch → verdict →
	// amber confirm opened and cancelled (never committed). The daemon reads
	// the stamp live on every diagnostics call, so seeding mid-run is honest.
	checkout, deployed := seedBranchUpgradeFixture(t, fix.stateDir)
	tab.navigate(fix.baseURL + "/#/server")
	// The tab already sits at this exact URL (reached by nav click): navigating
	// to the identical URL-with-fragment is a same-document navigation, so a
	// full reload is what makes the daemon re-read the manifest.
	tab.reload()
	tab.wantTextTimeout("Tracked branch: main @ "+deployed, "e-branch-tracked", 30*time.Second)
	if got := tab.jsStr(`cardText('About & updates')`); !strings.Contains(got, "Not checked against the branch yet.") {
		t.Fatalf("branch card before any check = %q, want the pre-check note", got)
	}
	if got := tab.jsStr(`(function(){var c=cardByTitle('About & updates');var b=matchEl(Array.from(c.querySelectorAll('button')),'Check branch',false);return b?String(b.disabled):'NOBTN';})()`); got != "false" {
		t.Fatalf("Check branch button disabled = %q, want enabled", got)
	}
	tab.shot("e02b-branch-tracked")
	tab.clickText("button", "Check branch", "e-branch-check")
	tab.waitExpr(`(function(){var c=cardByTitle('About & updates');return c?/1 commit behind on origin\/main/.test(c.textContent):false;})()`, "e-branch-behind", 30*time.Second)
	if got := tab.jsStr(`cardText('About & updates')`); !strings.Contains(got, "— this server runs "+deployed+".") {
		t.Fatalf("branch verdict = %q, want the deployed commit named", got)
	}
	tab.shot("e02c-branch-behind")
	tab.clickText("button", "Upgrade now", "e-branch-upgrade-open")
	tab.wantTextTimeout("Upgrade from main", "e-branch-dialog", 20*time.Second)
	tab.shot("e02d-branch-confirm")
	tab.clickText("button", "Cancel", "e-branch-cancel")
	// The upgrade dialog is a .modal (the create wizard's .overlay-sheet is
	// closed by then — waiting on its absence would be vacuous).
	tab.waitExpr(`!document.querySelector('.modal')`, "e-branch-cancelled", 10*time.Second)
	// The daemon never upgraded: the behind verdict stands and the panel is
	// the same process (a real upgrade would restart it and drop the card).
	if got := tab.jsStr(`cardText('About & updates')`); !strings.Contains(got, "1 commit behind on origin/main") {
		t.Fatalf("after cancelling, branch card = %q, want the behind verdict intact", got)
	}
	_ = checkout

	// System image built state (only when a real golden was seeded): the
	// stamp line and the Rebuild door. The dialog is opened-and-cancelled
	// below (coverage I-2), NEVER committed. The never-built door is (a)'s
	// territory.
	if os.Getenv("ASB_GOLDEN_FROM") != "" {
		txt := tab.jsStr(`cardText('System image')`)
		if !strings.Contains(txt, "Built ") {
			t.Fatalf("seeded golden did not render a Built line: %q", txt)
		}
		if rb := fmt.Sprint(tab.js(`(function(){var c=cardByTitle('System image');return matchEl(Array.from(c.querySelectorAll('button')),'Rebuild',false)?'YES':'NO';})()`)); rb != "YES" {
			t.Fatalf("System image card has no Rebuild button (got %s)", rb)
		}
	}
	// Coverage I-2: the Build/Rebuild system-image dialog body (changed in
	// this branch) is pinned in the acceptance suite in BOTH regimes —
	// OPENED and CANCELLED only, NEVER committed (a build is 15-25 minutes
	// and needs a golden/VM budget this VM-free scenario does not spend).
	if os.Getenv("ASB_GOLDEN_FROM") == "" {
		// First build: neutral paper, builds-first copy, filled primary commit.
		tab.cardAction("System image", "Build", "e-build-open")
		tab.waitExpr(`!!document.querySelector('.modal')`, "build dialog open", 10*time.Second)
		if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var t=m.querySelector('.card-title');var txt=norm(m.textContent);var acts=Array.from(m.querySelectorAll('.modal-actions button'));var cancel=matchEl(acts,'Cancel',false);var go=matchEl(acts,'Build',false);if(!t||!cancel||!go)return 'MISSING';var cs=getComputedStyle(cancel);var gs=getComputedStyle(go);return [norm(t.textContent),txt.indexOf('Builds the system image every sandbox starts from.')!==-1?'lead-ok':'NO-LEAD',txt.indexOf('Every sandbox starts fresh')===-1?'no-replace-copy':'REPLACE-COPY',m.classList.contains('card-red')?'red-paper':'neutral-paper',String(cs.borderColor!==gs.borderColor),String(cancel.className.indexOf('btn-cancel-neutral')!==-1),go.className.indexOf('btn-primary')!==-1?'primary-commit':'BAD-COMMIT'].join('|');})()`); got != "Build the system image|lead-ok|no-replace-copy|neutral-paper|true|true|primary-commit" {
			t.Fatalf("first-build dialog = %q, want neutral first-build framing with neutral Cancel + primary Build (I-2)", got)
		}
		tab.modalClick("Cancel", "e-build-cancel")
		tab.waitExpr(`!document.querySelector('.modal')`, "build dialog closed", 10*time.Second)
	} else {
		// Rebuild over a seeded golden: red paper, replacement warning, neutral Cancel.
		tab.cardAction("System image", "Rebuild", "e-rebuild-open")
		tab.waitExpr(`!!document.querySelector('.modal')`, "rebuild dialog open", 10*time.Second)
		if got := tab.jsStr(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var t=m.querySelector('.card-title');var txt=norm(m.textContent);var acts=Array.from(m.querySelectorAll('.modal-actions button'));var cancel=matchEl(acts,'Cancel',false);var go=matchEl(acts,'Rebuild',false);if(!t||!cancel||!go)return 'MISSING';var cs=getComputedStyle(cancel);var gs=getComputedStyle(go);return [norm(t.textContent),txt.indexOf('Every sandbox starts fresh from the new image on its next start.')!==-1?'replace-copy-ok':'NO-REPLACE-COPY',m.classList.contains('card-red')?'red-paper':'NOT-RED',String(cs.borderColor!==gs.borderColor),String(cancel.className.indexOf('btn-cancel-neutral')!==-1),go.className.indexOf('btn-danger-outline')!==-1?'danger-commit':'BAD-COMMIT'].join('|');})()`); got != "Rebuild the system image|replace-copy-ok|red-paper|true|true|danger-commit" {
			t.Fatalf("rebuild dialog = %q, want red paper + replacement warning + neutral Cancel vs danger Rebuild (I-2)", got)
		}
		tab.modalClick("Cancel", "e-rebuild-cancel")
		tab.waitExpr(`!document.querySelector('.modal')`, "rebuild dialog closed", 10*time.Second)
	}

	// Docker images card: the same two-branch honesty contract as (d)'s
	// web browse pin — route answer first, then the card matches it.
	dockerRaw := fmt.Sprint(tab.jsAsync(`fetch('/api/server/docker/images',{credentials:'same-origin'}).then(function(r){return r.text();})`))
	dockerTxt := tab.jsStr(`cardText('Docker images')`)
	switch {
	case strings.Contains(dockerRaw, `"available":true`):
		if !strings.Contains(dockerTxt, "images available for sandboxes") && !strings.Contains(dockerTxt, "No images on this server yet.") {
			t.Fatalf("docker card disagrees with an available route answer: %q", dockerTxt)
		}
	case strings.Contains(dockerRaw, `"available":false`):
		if !strings.Contains(dockerTxt, "this server has no Docker daemon running — the Docker add-on needs it.") {
			t.Fatalf("docker card lost the absence sentence: %q", dockerTxt)
		}
	default:
		t.Fatalf("docker-images envelope carries no available flag: %q", dockerRaw)
	}

	// Manage dialog opens, refuses an empty image name with its honest
	// sentence, and queues NO job for the refusal. Then Close, verified
	// gone.
	tab.cardAction("Docker images", "Manage", "e-manage-open")
	tab.wantTextTimeout("Pull", "e-manage-modal", 10*time.Second)
	tab.shot("e03-docker-manage")
	tab.modalClick("Pull", "e-manage-pull-empty")
	tab.wantTextTimeout("Type an image name first, for example python:3.12.", "e-manage-pull-guard", 10*time.Second)
	if njobs := fmt.Sprint(tab.jsAsync(`fetch('/api/state',{credentials:'same-origin'}).then(function(r){return r.json();}).then(function(j){return String((j.jobs||[]).length);})`)); njobs != "0" {
		t.Fatalf("the empty-name Pull refusal queued %s jobs, want none", njobs)
	}
	tab.modalClick("Close", "e-manage-close")
	tab.wantAbsent("Type an image name first", "e-manage-closed", 10*time.Second)

	// Health & diagnostics: the card's honest line (either branch is a
	// legitimate verdict for THIS host) and the Details dialog's full
	// report rows, then Close verified gone.
	htxt := tab.jsStr(`cardText('Health & diagnostics')`)
	if !strings.Contains(htxt, "All good \u2014") && !strings.Contains(htxt, "not ready") {
		t.Fatalf("health card line is neither verdict: %q", htxt)
	}
	tab.cardAction("Health & diagnostics", "Details", "e-health-open")
	mtxt := tab.jsStr(`modalText()`)
	for _, want := range []string{"free", "app dev", "/dev/kvm", "Only the Docker add-on needs Docker"} {
		if !strings.Contains(mtxt, want) {
			t.Fatalf("diagnostics Details dialog missing %q: %s", want, snippet(mtxt, 400))
		}
	}
	tab.shot("e04-health-details")
	tab.modalClick("Close", "e-health-close")
	tab.wantAbsent("Only the Docker add-on needs Docker", "e-health-closed", 10*time.Second)

	// Final confirmation M2: a System Settings dialog (Health Details opens
	// the widest one) must NOT survive a route change — the router's central
	// cleanup closes every tracked modal on route teardown / 401 swap.
	tab.cardAction("Health & diagnostics", "Details", "e-health-teardown-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "server modal open for teardown", 10*time.Second)
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "e-modal-teardown-nav")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "server modal gone after route change", 10*time.Second)

	// Responsive (Task 8 + the Task 3.1 shell): at a phone viewport the
	// sidebar leaves the layout and becomes the shared full-width TOP-sheet
	// drawer — opened by the topbar menu button OR a tap on the bar's title
	// area — behind #home-drawer-backdrop; the nav and the primary action
	// stay present, the drawer opens over the content and closes on Escape,
	// and the page does not overflow horizontally. (Task 4.3 deepens the
	// drawer/phone pins; the top-sheet unification adds the geometry +
	// opener pins below.)
	tab.setViewport(390, 844)
	tab.navigate(fix.baseURL + "/")
	// Guest-first boot: wait for the authenticated flip before pinning the
	// phone chrome (see waitForShellAuthed).
	tab.waitForShellAuthed("true")
	if got := tab.jsStr(navVisibilityExpr()); got != "visible/visible" {
		t.Fatalf("phone viewport hid nav or New sandbox (sidebar-nav/new-sandbox: %s)", got)
	}
	if got := tab.jsStr(drawerToggleVisibleExpr()); got != "visible" {
		t.Fatalf("phone viewport hid the drawer menu toggle (#sidebar-toggle: %s)", got)
	}
	// The drawer opens from the topbar toggle over the content. An open
	// drawer must be REAL chrome, not aria-hidden decoration: no inert, no
	// aria-hidden, the toggle announces expanded, and focus lands inside the
	// sidebar. (This pin exists for the inert bug: a visibly open drawer
	// that is inert is dead to taps and to assistive tech end-to-end.)
	tab.call(`jsClick('#sidebar-toggle')`, "e-phone-drawer-open")
	if got := tab.jsStr(`String(document.getElementById('sidebar').classList.contains('drawer-open'))`); got != "true" {
		t.Fatalf("phone drawer did not open from the topbar toggle (drawer-open: %s)", got)
	}
	if got := tab.jsStr(`getComputedStyle(document.getElementById('sidebar')).visibility`); got != "visible" {
		t.Fatalf("open phone drawer sidebar is not visibility:visible (%s)", got)
	}
	if got := tab.jsStr(sidebarInertExpr()); got != "false" {
		t.Fatalf("open phone drawer sidebar is inert — dead taps and dead focus (inert: %s)", got)
	}
	if got := tab.jsStr(sidebarAriaHiddenExpr()); got != "null" {
		t.Fatalf("open phone drawer sidebar carries aria-hidden=%s — hidden from assistive tech", got)
	}
	if got := tab.jsStr(`document.getElementById('sidebar-toggle').getAttribute('aria-expanded')`); got != "true" {
		t.Fatalf("open drawer did not announce aria-expanded=true (%s)", got)
	}
	if got := tab.jsStr(`String(document.getElementById('sidebar').contains(document.activeElement))`); got != "true" {
		t.Fatalf("open drawer did not move focus inside the sidebar (activeElement outside: %s)", got)
	}
	// The backdrop is REAL while the drawer overlays the content: the
	// hidden attribute is gone and the backdrop paints (a click can never
	// reach what is behind an open drawer).
	if got := tab.jsStr(`(function(){var bd=document.getElementById('home-drawer-backdrop');if(!bd)return 'NOBACKDROP';if(bd.hasAttribute('hidden'))return 'HIDDEN';var s=getComputedStyle(bd);if(s.display==='none')return 'DISPLAY-NONE';if(s.visibility==='hidden')return 'VIS-HIDDEN';if(bd.getClientRects().length===0)return 'NO-RECTS';return 'visible';})()`); got != "visible" {
		t.Fatalf("open phone drawer backdrop = %q, want visible", got)
	}
	// The drawer is the shared FULL-WIDTH TOP sheet (both shells): at the
	// top of the viewport, spanning it, height under the 85svh cap. A left
	// drawer (width≈86vw at 390px) fails the width term — this pin is the
	// unification made falsifiable. (Mid-drop-animation the transform is a
	// translateY only, so L/T/W/H hold throughout the 0.22s entrance.)
	if got := tab.jsStr(`(function(){var el=document.getElementById('sidebar');var r=el.getBoundingClientRect();var s=getComputedStyle(el);var code=[r.left<1?'L':'l',r.top<1?'T':'t',Math.abs(r.width-window.innerWidth)<2?'W':'w',r.height<window.innerHeight*0.9?'H':'h'].join('');var diag=' rect='+Math.round(r.width)+'x'+Math.round(r.height)+'@top'+Math.round(r.top)+' ih='+window.innerHeight+' maxh='+s.maxHeight+' btm='+s.bottom+' pos='+s.position;return code+diag;})()`); !strings.HasPrefix(got, "LTWH") {
		t.Fatalf("open phone drawer geometry = %q — want LTWH prefix (left/top at the viewport edges, width = viewport, height under the cap): the phone drawer is the shared full-width top sheet, not the old left drawer", got)
	}
	// Coverage I-1: the 44px phone touch floor on the drawer chrome (toggle,
	// visible close X, nav links).
	if got := tab.jsStr(`(function(){var bad=[];var els=document.querySelectorAll('#sidebar-toggle, #sidebar-close, .nav-link');Array.from(els).forEach(function(el){var r=el.getBoundingClientRect();if(r.width===0&&r.height===0)return;var needW=(el.id==='sidebar-toggle'||el.id==='sidebar-close');if(r.height<44-0.5||(needW&&r.width<44-0.5))bad.push((el.id||el.className)+':'+Math.round(r.width)+'x'+Math.round(r.height));});return bad.length?bad.join(','):'OK';})()`); got != "OK" {
		t.Fatalf("phone drawer touch targets below 44px: %s (coverage I-1)", got)
	}
	tab.shot("e07b-phone-drawer")
	// Escape closes it again, restoring the hidden state honestly: inert +
	// aria-hidden back on, the toggle un-expanded, focus back on the opener.
	tab.js(`(function(){document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape'}));return 'OK';})()`)
	if got := tab.jsStr(`String(document.getElementById('sidebar').classList.contains('drawer-open'))`); got != "false" {
		t.Fatalf("phone drawer did not close on Escape (drawer-open: %s)", got)
	}
	if got := tab.jsStr(`document.getElementById('sidebar-toggle').getAttribute('aria-expanded')`); got != "false" {
		t.Fatalf("closed drawer did not un-expand the toggle (aria-expanded: %s)", got)
	}
	if got := tab.jsStr(sidebarInertExpr()); got != "true" {
		t.Fatalf("closed phone drawer sidebar is not inert again (inert: %s)", got)
	}
	if got := tab.jsStr(sidebarAriaHiddenExpr()); got != "true" {
		t.Fatalf("closed phone drawer sidebar is not aria-hidden again (%s)", got)
	}
	if got := tab.jsStr(`String(document.activeElement === document.getElementById('sidebar-toggle'))`); got != "true" {
		t.Fatalf("closed drawer did not return focus to the opener (#sidebar-toggle)")
	}
	// The backdrop is hidden again with the closed drawer (the hidden
	// attribute is the source of truth; no dead click-catcher left over).
	if got := tab.jsStr(`String(document.getElementById('home-drawer-backdrop').hasAttribute('hidden'))`); got != "true" {
		t.Fatal("closed phone drawer left the backdrop visible")
	}
	// The topbar's title area is a second opener on phones (the assistant
	// strip's tap-anywhere language): tapping the bar — not a button — opens
	// the sheet, and the hamburger announces the same state.
	tab.call(`jsClick('#context-title')`, "e-phone-topbar-tap")
	if got := tab.jsStr(`String(document.getElementById('app').classList.contains('drawer-open'))`); got != "true" {
		t.Fatalf("tapping the topbar title area did not open the nav sheet (drawer-open: %s)", got)
	}
	if got := tab.jsStr(`document.getElementById('sidebar-toggle').getAttribute('aria-expanded')`); got != "true" {
		t.Fatalf("topbar-tap open did not announce aria-expanded=true (%s)", got)
	}
	tab.js(`(function(){document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape'}));return 'OK';})()`)
	if got := tab.jsStr(`String(document.getElementById('app').classList.contains('drawer-open'))`); got != "false" {
		t.Fatalf("the topbar-tap sheet did not close on Escape (drawer-open: %s)", got)
	}
	// The guard: a topbar BUTTON belongs to itself — New sandbox opens the
	// create overlay and must NOT also open the nav sheet behind it.
	tab.clickText("button", "New sandbox", "e-phone-guard")
	if got := tab.jsStr(`String(document.getElementById('app').classList.contains('drawer-open'))`); got != "false" {
		t.Fatalf("clicking the New sandbox button also opened the nav sheet (drawer-open: %s) — topbar buttons must keep their own doors", got)
	}
	tab.wantText("Step 1 of 5 — Name", "e-phone-guard-overlay")
	tab.clickText("button", "Cancel", "e-phone-guard-cancel")
	// Final-review m10 (a second open/close cycle): the open drawer carries a
	// VISIBLE close control — a touch device has no Escape, and the dim strip
	// outside the sheet was the only way out. The X button paints in the
	// drawer head, is wired to the same close transition, hides the backdrop
	// again, and returns focus to the opener.
	tab.call(`jsClick('#sidebar-toggle')`, "e-phone-drawer-reopen-x")
	if got := tab.jsStr(`(function(){var b=document.getElementById('sidebar-close');if(!b)return 'NOCLOSE';var s=getComputedStyle(b);if(s.display==='none')return 'DISPLAY-NONE';if(b.getClientRects().length===0)return 'NO-RECTS';return 'OK';})()`); got != "OK" {
		t.Fatalf("phone drawer close button = %q, want OK (visible in the drawer head)", got)
	}
	tab.call(`jsClick('#sidebar-close')`, "e-phone-drawer-x")
	if got := tab.jsStr(`String(document.getElementById('sidebar').classList.contains('drawer-open'))`); got != "false" {
		t.Fatalf("the drawer close button did not close the drawer (drawer-open: %s)", got)
	}
	if got := tab.jsStr(`String(document.getElementById('home-drawer-backdrop').hasAttribute('hidden'))`); got != "true" {
		t.Fatal("the drawer close button left the backdrop visible")
	}
	if got := tab.jsStr(`String(document.activeElement === document.getElementById('sidebar-toggle'))`); got != "true" {
		t.Fatalf("the drawer close button did not return focus to the opener (#sidebar-toggle)")
	}
	// Reopen and navigate FROM INSIDE the drawer: the nav link click must
	// work (an inert sidebar swallows it), route to the new page, and close
	// the drawer so no drawer chrome floats over it.
	tab.call(`jsClick('#sidebar-toggle')`, "e-phone-drawer-reopen")
	tab.clickText(`a.nav-link[href="#/server"]`, "System Settings", "e-phone-drawer-nav")
	tab.wantTextTimeout("System image", "e-phone-drawer-navigated", 30*time.Second)
	if got := tab.jsStr(`document.getElementById('sidebar-toggle').getAttribute('aria-expanded')`); got != "false" {
		t.Fatalf("nav-link navigation left the drawer open (aria-expanded: %s)", got)
	}
	if got := tab.jsStr(sidebarInertExpr()); got != "true" {
		t.Fatalf("sidebar is not inert again after the drawer closed on navigation (inert: %s)", got)
	}
	if over := tab.jsStr(`String(document.documentElement.scrollWidth - document.documentElement.clientWidth)`); over != "0" {
		t.Fatalf("phone viewport overflows horizontally by %s px", over)
	}
	tab.shot("e07-phone")

	// The create overlay on a phone: near-fullscreen, still usable.
	tab.clickText("button", "New sandbox", "e-phone-overlay-open")
	tab.wantText("Step 1 of 5 — Name", "e-phone-overlay-step1")
	tab.settle(1500 * time.Millisecond)
	tab.shot("e08-phone-overlay")
	tab.clickText("button", "Cancel", "e-phone-overlay-cancel")

	// A 401 mid-session must re-hide the auth-aware chrome (security review):
	// the nav and the live primary action must not float over the sign-in
	// screen the swap reveals.
	tab.js(`(function(){window.dispatchEvent(new Event('asb:unauthorized'));return 'OK';})()`)
	tab.wantText("Sign in", "e-401-signin")
	if got := tab.jsStr(navVisibilityExpr()); got != "hidden/hidden" {
		t.Fatalf("after a 401 the chrome stayed visible (sidebar-nav/new-sandbox: %s)", got)
	}
	// The palette trigger and the phone drawer toggle are guest-hidden too:
	// the 401 swap collapses the chrome to the minimal strip (the topbar —
	// trigger included — is display:none for guests, so the trigger renders
	// nothing, and so is the phone menu button; the guest never gets the
	// drawer).
	if got := tab.jsStr(commandTriggerVisibleExpr()); got == "visible" {
		t.Fatalf("after a 401 the command trigger is still effectively visible (%s)", got)
	}
	if got := tab.jsStr(drawerToggleVisibleExpr()); got != "hidden" {
		t.Fatalf("after a 401 the phone drawer toggle stayed visible (#sidebar-toggle: %s)", got)
	}
	// The 401 swap lands on a PHONE viewport here: the guest chrome must be
	// the minimal LIVE strip, not a dead drawer — brand + theme toggle stay
	// visible and not inert, and the theme toggle still answers a tap (the
	// guest is never locked out of the one control that stays).
	if got := tab.jsStr(guestChromeExpr()); got != "visible/visible" {
		t.Fatalf("phone guest chrome lost the wordmark/theme-toggle strip (%s)", got)
	}
	if got := tab.jsStr(sidebarInertExpr()); got != "false" {
		t.Fatalf("phone guest sidebar is inert — brand/theme toggle dead to taps and AT (inert: %s)", got)
	}
	themeBefore := tab.jsStr(`document.documentElement.getAttribute('data-theme') || 'auto'`)
	tab.call(`jsClick('#theme-toggle')`, "e-401-phone-theme")
	themeAfter := tab.jsStr(`document.documentElement.getAttribute('data-theme') || 'auto'`)
	if themeAfter == themeBefore {
		t.Fatalf("guest theme toggle did not respond at phone viewport (before %s, after %s)", themeBefore, themeAfter)
	}
	tab.shot("e09-phone-guest")

	tab.checkAirGap()
	tab.checkNoDialogs()
}

// cssRGB parses an "rgb(r, g, b)" computed style or a "#RRGGBB" token into
// channels; anything else yields {-1,-1,-1} so comparisons fail loudly
// rather than silently matching.
func cssRGB(s string) [3]int {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "rgb(") {
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(s, "rgb("), ")"), ",")
		if len(parts) != 3 {
			return [3]int{-1, -1, -1}
		}
		var out [3]int
		for i, p := range parts {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				return [3]int{-1, -1, -1}
			}
			out[i] = n
		}
		return out
	}
	if len(s) == 7 && s[0] == '#' {
		var out [3]int
		for i := 0; i < 3; i++ {
			n, err := strconv.ParseInt(s[1+2*i:3+2*i], 16, 32)
			if err != nil {
				return [3]int{-1, -1, -1}
			}
			out[i] = int(n)
		}
		return out
	}
	return [3]int{-1, -1, -1}
}

// greenishCSS is the hue question: is green the dominant channel? (The
// AGENTS.md semantic-color rule: green means healthy in EVERY theme.)
func greenishCSS(s string) bool {
	c := cssRGB(s)
	return c[1] > c[0] && c[1] > c[2]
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

// seedBranchUpgradeFixture writes a deploy.stamp into the daemon's state dir
// pointing at a local bare+clone pair whose clone sits exactly one commit
// behind origin (the origin is on disk: git fetch needs no network). Returns
// the checkout path and the deployed commit for the card's copy pins.
func seedBranchUpgradeFixture(t *testing.T, stateDir string) (checkout, deployed string) {
	t.Helper()
	dir := t.TempDir()
	bare := filepath.Join(dir, "bare.git")
	clone := filepath.Join(dir, "clone")
	git := func(d string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, d, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	id := func(d string, args ...string) string {
		t.Helper()
		return git(d, append([]string{"-c", "user.email=test@example.invalid", "-c", "user.name=Test"}, args...)...)
	}
	git(dir, "init", "--bare", "-b", "main", bare)
	git(dir, "clone", bare, clone)
	id(clone, "commit", "--allow-empty", "-m", "first")
	deployed = git(clone, "rev-parse", "HEAD")
	git(clone, "push", "-u", "origin", "main")
	id(clone, "commit", "--allow-empty", "-m", "second")
	git(clone, "push", "origin", "main")
	stamp := "branch=main\ncommit=" + deployed + "\ncheckout=" + clone + "\ndeployed=2026-12-27T00:00:00Z\n"
	if err := os.WriteFile(filepath.Join(stateDir, "deploy.stamp"), []byte(stamp), 0o644); err != nil {
		t.Fatalf("write deploy stamp: %v", err)
	}
	return clone, deployed
}
