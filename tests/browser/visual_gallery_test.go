// visual_gallery_test.go — TestVisualGallery (Phase B Task 7): the evidence
// harness. It walks EVERY user-visible surface of the panel on a VM-free
// fixture pair and writes one screenshot per surface, so implementers and
// reviewers can audit the UI as the operator experiences it before the Phase
// B polish tasks reshape it.
//
// It is NOT an acceptance pin: the only assertions are setup sanity (the
// waits below), the JS-dialog tripwire, and the air-gap policy. The product
// of the run is the screenshot inventory itself (audit-phase-b.md reads it).
//
// Safety contract (same class as (a)/(d)/(e) and the Homebase scenarios):
//
//   - VM-free: the "running" sandbox is the seeded fake sleep process
//     (seedFakeSandboxes) and the agent is the loopback fake (startFakeAgent);
//     NO golden image is seeded and NO sandbox lifecycle verb is ever POSTed
//     (no create/start/stop/restart/reset/restore/delete/rotate-password).
//     Every modal is opened and then CANCELLED/Escape-closed — the Save/Set/
//     Stop/Reset/Delete/Restore/Create verbs inside are never clicked.
//   - No secret ever reaches a screenshot: the Password card's Reveal is
//     never clicked (the gallery only opens the "Set the password" modal).
//   - No real external URL is ever opened: the only cross-origin surface is
//     the framed fake agent, and the agent origin is opted into (setAgent-
//     Origin) ONLY while an assistant route is framed and cleared right
//     after (the strict panel-only policy holds everywhere else).
//   - Gated twice: ASB_BROWSER_E2E=1 AND ASB_VISUAL_GALLERY=1 (it skips
//     otherwise, so the normal suite never pays for it).
//
// Run recipe (deterministic directory via ASB_SHOTS_RUNID):
//
//	cd tests/browser && ASB_BROWSER_E2E=1 ASB_VISUAL_GALLERY=1 \
//	  ASB_SHOTS_DIR=/tmp/opencode/ui-gallery ASB_SHOTS_RUNID=gallery-baseline \
//	  go test -count=1 -run TestVisualGallery -v -timeout 5m
package browser

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"
)

const galleryPass = "household-e2e-visual-gallery-pass"

// TestVisualGallery is gated by ASB_VISUAL_GALLERY on top of the suite gate.
func TestVisualGallery(t *testing.T) {
	gate(t)
	if os.Getenv("ASB_VISUAL_GALLERY") != "1" {
		t.Skip("visual gallery gated: set ASB_VISUAL_GALLERY=1 (see tests/browser/README.md)")
	}

	// ------------------------- cold fixture: first run -------------------------
	// A second, cold daemon (no config, no passphrase, no golden) gives the
	// guest surfaces: the sign-in screen, the first-run setup screen, the
	// empty dashboard, and the honest first-run checklist on System Settings.
	cold := startFixture(t, "gallery-cold", nil)
	defer cold.teardown()

	coldAlloc, cancelColdAlloc := chromeAllocator(t)
	defer cancelColdAlloc()
	coldTab := openTab(t, coldAlloc, cold.panelHost())
	defer coldTab.cancelTab()

	coldTab.navigate(cold.baseURL + "/")
	coldTab.wantText("Sign in", "gallery-cold-signin")
	coldTab.settle(1200 * time.Millisecond)
	coldTab.shot("c01-signin")

	coldTab.clickText("a", "Set up this server", "gallery-cold-to-setup")
	coldTab.wantText("Nothing is configured on this server yet.", "gallery-cold-setup")
	coldTab.settle(1200 * time.Millisecond)
	coldTab.shot("c02-first-run")

	// Bootstrap the passphrase AFTER the first-run shot, then sign in through
	// the panel's own form: the empty dashboard and the checklist are the
	// signed-in guest views of a server with nothing configured.
	cold.bootstrapPassphrase(t, galleryPass)
	coldTab.navigate(cold.baseURL + "/")
	coldTab.signInUI(galleryPass)
	coldTab.waitForShellAuthed("true")
	coldTab.wantText("No sandboxes yet.", "gallery-cold-empty-dashboard")
	coldTab.settle(1200 * time.Millisecond)
	coldTab.shot("c03-empty-dashboard")

	coldTab.call(`(function(){location.hash='#/server';return 'OK';})()`, "gallery-cold-server")
	coldTab.wantText("System image", "gallery-cold-checklist")
	coldTab.settle(1500 * time.Millisecond)
	coldTab.shot("c04-server-checklist")
	coldTab.checkAirGap()
	coldTab.checkNoDialogs()

	// ------------------------ main fixture: the gallery ------------------------
	// One VM-free fixture seeded with the fake pair (alpha "running" via the
	// fake sleep process + a recording loopback fake agent; beta stopped) plus
	// gallery seed files: a real project folder for alpha's Files page, a boot
	// log + two home backups for beta's Logs/Restore surfaces.
	var seed *fakeSandboxSeed
	fix := startFixtureWithOptions(t, "gallery-main", &modelCfg{}, fixtureOptions{
		BeforeDaemon: func(stateDir string, panelPort int) error {
			s, err := seedFakeSandboxes(t, stateDir)
			if err != nil {
				return err
			}
			seed = s
			return seedGalleryFiles(stateDir)
		},
	})
	defer fix.teardown()
	defer seed.cleanup() // BEFORE fix.teardown: alpha reads as stopped at teardown, so no real stop verb is ever POSTed

	fix.bootstrapPassphrase(t, galleryPass)
	fix.clientSignIn(t)
	alphaRow := fix.waitSandboxStatus(t, "alpha", "on", 30*time.Second)
	betaRow := fix.waitSandboxStatus(t, "beta", "off", 30*time.Second)
	if alphaRow.AgentWebPort != seed.Alpha.Ports.AgentWeb || betaRow.AgentWebPort != seed.Beta.Ports.AgentWeb {
		t.Fatalf("state API agentWebPort mismatch: alpha %d (want %d), beta %d (want %d)",
			alphaRow.AgentWebPort, seed.Alpha.Ports.AgentWeb, betaRow.AgentWebPort, seed.Beta.Ports.AgentWeb)
	}

	// The fake agent occupies alpha's AgentVM — started only after the daemon
	// is ready so nothing races the daemon's binds (same contract as
	// TestHomebaseAssistant).
	fake := startFakeAgent(t, seed.Alpha.Ports.AgentVM, fakeAgentPassword)
	defer fake.close()

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	// ------------------------------ sign in --------------------------------
	tab.navigate(fix.baseURL + "/")
	tab.signInUI(galleryPass)
	tab.waitForShellAuthed("true")
	tab.wantText("Your sandboxes", "gallery-dashboard-header")
	tab.waitExpr(`(function(){function st(name){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf(name)===0;});if(!l)return null;var c=l.closest('section.card');var m=c&&c.querySelector('.dash-meta');return m?norm(m.textContent):null;}return st('alpha')==='Running'&&st('beta')==='Stopped';})()`, "dashboard card states", 20*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("d01-dashboard")

	// --------------------------- create wizard ------------------------------
	// Opened, stepped through, CANCELLED — the Create verb is never clicked
	// (a create would POST /api/sandboxes and boot a VM).
	tab.clickText("button", "New sandbox", "gallery-wizard-open")
	tab.wantText("Step 1 of 5 — Name", "gallery-wizard-step1")
	tab.settle(1200 * time.Millisecond)
	tab.shot("d02-wizard-name")
	// The honest name refusal (cheap error-state evidence): the slug rules
	// refuse inline, no dialog, no job.
	tab.setField("Sandbox name", "Bad Name!!")
	tab.clickText("button", "Next", "gallery-wizard-name-refuse")
	tab.wantText("Use letters, digits, spaces or hyphens, and a letter or digit at each end.", "gallery-wizard-name-error")
	tab.settle(800 * time.Millisecond)
	tab.shot("d02b-wizard-name-error")
	tab.setField("Sandbox name", "gallery-probe")
	tab.clickText("button", "Next", "gallery-wizard-step1-next")

	tab.wantText("Step 2 of 5 — Pick your assistant", "gallery-wizard-step2")
	tab.pickTile("OpenCode")
	tab.settle(800 * time.Millisecond)
	tab.shot("d03-wizard-assistant")
	tab.clickText("button", "Next", "gallery-wizard-step2-next")

	tab.wantText("Step 3 of 5 — Internet", "gallery-wizard-step3")
	tab.pickTile("Nothing but the model (default)")
	tab.settle(800 * time.Millisecond)
	tab.shot("d04-wizard-internet")
	tab.clickText("button", "Next", "gallery-wizard-step3-next")

	tab.wantText("Step 4 of 5 — Sizing", "gallery-wizard-step4")
	tab.pickTile("Standard")
	// The model select reads the live endpoint probe; give it a bounded,
	// lenient wait (the gallery shoots whatever landed, it does not fail on
	// a slow probe).
	probeDeadline := time.Now().Add(15 * time.Second)
	for {
		v, err := tab.jsErr(`(function(){var o=fieldOptionLabels('Model');return o?o:[];})()`)
		if err == nil {
			if opts, ok := v.([]any); ok && len(opts) == 2 {
				break
			}
		}
		if time.Now().After(probeDeadline) {
			t.Logf("wizard step-4 model select never offered the stub models — shooting the current state")
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	tab.settle(800 * time.Millisecond)
	tab.shot("d05-wizard-sizing")
	tab.clickText("button", "Next", "gallery-wizard-step4-next")

	tab.wantText("Step 5 of 5 — Add-ons", "gallery-wizard-step5")
	tab.settle(800 * time.Millisecond)
	tab.shot("d06-wizard-addons")
	// Step 5's footer is Back + Create sandbox (no Cancel): the honest close
	// without ever touching Create is the overlay's Escape door.
	tab.pressKey(kb.Escape)
	tab.waitExpr(`all('.overlay-backdrop').length===0`, "wizard closed", 10*time.Second)

	// --------------------- beta: the STOPPED sandbox page ----------------------
	tab.call(`(function(){location.hash='#/s/`+betaID+`';return 'OK';})()`, "gallery-beta-page")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='beta');})()`, "beta page header", 20*time.Second)
	tab.wantText("Stopped", "gallery-beta-stopped")
	tab.settle(1200 * time.Millisecond)
	tab.shot("d07-sandbox-stopped")

	// The sandbox modals, all opened from this stopped page and closed with
	// Cancel — every one is GET-only up to its (never clicked) action verb.
	// NOTE: the Stop modal is captured from the RUNNING page below: a stopped
	// box honestly disables its Stop verb, and the gallery never fakes one.

	// Internet access: the default tile, then the sites editor with one chip.
	tab.cardAction("Internet access", "Change", "gallery-internet-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "internet modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d09-modal-internet")
	tab.pickTile("Only these sites")
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');if(!m)return false;return Array.from(m.querySelectorAll('button')).some(function(b){return b.textContent==='+ add site';});})()`, "sites editor", 5*time.Second)
	tab.setField("Site address", "example.com")
	tab.modalClick("+ add site", "gallery-internet-add-site")
	tab.waitExpr(`all('.modal .chip-item').length===1`, "site chip", 5*time.Second)
	tab.settle(800 * time.Millisecond)
	tab.shot("d10-modal-internet-sites")
	tab.modalClick("Cancel", "gallery-internet-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "internet modal closed", 10*time.Second)

	// Assistant: the agent tiles + the probed model list + the context field.
	tab.cardAction("Assistant", "Change", "gallery-assistant-modal-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "assistant modal", 10*time.Second)
	amDeadline := time.Now().Add(15 * time.Second)
	for {
		v, err := tab.jsErr(`(function(){var o=fieldOptionLabels('Model');return o?o:[];})()`)
		if err == nil {
			if opts, ok := v.([]any); ok && len(opts) == 2 {
				break
			}
		}
		if time.Now().After(amDeadline) {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	tab.settle(800 * time.Millisecond)
	tab.shot("d11-modal-assistant")
	tab.modalClick("Cancel", "gallery-assistant-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "assistant modal closed", 10*time.Second)

	// Port forwarding.
	tab.cardAction("Port forwarding", "Manage", "gallery-ports-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "ports modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d12-modal-ports")
	tab.modalClick("Cancel", "gallery-ports-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "ports modal closed", 10*time.Second)

	// Global instructions: the fixed notice is a lazy per-sandbox GET — wait
	// for it to land so the shot shows the real modal, not its loading line.
	tab.cardAction("Global instructions", "Manage", "gallery-instructions-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "instructions modal", 10*time.Second)
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');if(!m)return false;var p=m.querySelector('pre.notice-fixed');if(!p)return false;var t=p.textContent;return t.indexOf('Reading')!==0&&t.indexOf('could not be read')!==0;})()`, "fixed notice loaded", 15*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d13-modal-instructions")
	tab.modalClick("Cancel", "gallery-instructions-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "instructions modal closed", 10*time.Second)

	// Password: the Set-the-password modal ONLY — Reveal on the card is never
	// clicked, so no secret can reach a screenshot.
	tab.cardAction("Password", "Change", "gallery-password-modal-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "password modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d14-modal-password")
	tab.modalClick("Cancel", "gallery-password-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "password modal closed", 10*time.Second)

	// Reset (red modal, backup-first checkbox).
	tab.cardAction("Reset to clean state", "Reset", "gallery-reset-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "reset modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d16-modal-reset")
	tab.modalClick("Cancel", "gallery-reset-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "reset modal closed", 10*time.Second)

	// Restore a backup: the seeded home backups list (beta is stopped, so a
	// chosen radio arms Restore locally — the Restore verb itself is never
	// clicked; a restore would boot a VM).
	tab.cardAction("Reset to clean state", "Restore a backup", "gallery-restore-open")
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');return !!(m&&m.querySelector('.img-row input[type=radio]'));})()`, "restore list", 15*time.Second)
	tab.call(`(function(){var m=document.querySelector('.modal');var r=m.querySelector('.img-row input[type=radio]');r.click();return 'OK';})()`, "gallery-restore-choose")
	tab.settle(800 * time.Millisecond)
	tab.shot("d17-modal-restore")
	tab.modalClick("Cancel", "gallery-restore-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "restore modal closed", 10*time.Second)

	// Delete (the folder question — the most dangerous copy in the app).
	tab.cardAction("Delete sandbox", "Delete", "gallery-delete-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "delete modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d18-modal-delete")
	tab.modalClick("Cancel", "gallery-delete-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "delete modal closed", 10*time.Second)

	// Add-ons (the docker catalog probe is a GET; the Save is never clicked).
	tab.cardAction("Add-ons", "Manage", "gallery-addons-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "addons modal", 10*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("d19-modal-addons")
	tab.modalClick("Cancel", "gallery-addons-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "addons modal closed", 10*time.Second)

	// --------------------- alpha: the RUNNING sandbox page ----------------------
	// Read-only visit: NO lifecycle verb is clicked (Restart/Stop/Open
	// assistant all stay untouched — the page shot is the surface).
	tab.call(`(function(){location.hash='#/s/`+alphaID+`';return 'OK';})()`, "gallery-alpha-page")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='alpha');})()`, "alpha page header", 20*time.Second)
	tab.waitExpr(`!!document.querySelector('a.sb-open')`, "alpha detail loaded", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d08-sandbox-running")

	// The Stop modal rides the running page (a stopped box disables Stop
	// honestly; the gallery never fakes the enabled state). Cancel only.
	tab.cardAction("Stop sandbox", "Stop", "gallery-stop-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "stop modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d15-modal-stop")
	tab.modalClick("Cancel", "gallery-stop-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "stop modal closed", 10*time.Second)

	// --------------------------- files and logs --------------------------------
	tab.call(`(function(){location.hash='#/s/`+alphaID+`/files';return 'OK';})()`, "gallery-files")
	tab.waitExpr(`all('.file-row').length>=4`, "files listing", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d20-files")

	tab.call(`(function(){location.hash='#/s/`+betaID+`/logs';return 'OK';})()`, "gallery-logs")
	tab.wantText("System startup", "gallery-logs-tab")
	tab.settle(1200 * time.Millisecond)
	tab.shot("d21-logs")

	// --------------------------- System Settings --------------------------------
	tab.call(`(function(){location.hash='#/server';return 'OK';})()`, "gallery-server")
	tab.wantText("System image", "gallery-server-page")
	tab.settle(1500 * time.Millisecond)
	tab.shot("d22-server")

	// Docker images: the Manage dialog (Pull is never clicked).
	tab.cardAction("Docker images", "Manage", "gallery-docker-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "docker modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d23-modal-docker")
	tab.modalClick("Close", "gallery-docker-close")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "docker modal closed", 10*time.Second)

	// Health & diagnostics: the Details dialog (Close only).
	tab.cardAction("Health & diagnostics", "Details", "gallery-health-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "health modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d24-modal-health")
	tab.modalClick("Close", "gallery-health-close")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "health modal closed", 10*time.Second)

	// The model: the Change dialog (Save is never clicked).
	tab.cardAction("The model", "Change", "gallery-model-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "model modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d25-modal-model")
	tab.modalClick("Cancel", "gallery-model-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "model modal closed", 10*time.Second)

	// Household passphrase: the Change dialog (nothing typed, nothing changed).
	tab.cardAction("Household passphrase", "Change", "gallery-passphrase-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "passphrase modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d26-modal-passphrase")
	tab.modalClick("Cancel", "gallery-passphrase-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "passphrase modal closed", 10*time.Second)

	// Rebuild: the dialog opens and cancels — the build verb is never clicked
	// (a rebuild is 15-25 minutes and stops every sandbox).
	tab.cardAction("System image", "Rebuild", "gallery-rebuild-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "rebuild modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d27-modal-rebuild")
	tab.modalClick("Cancel", "gallery-rebuild-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "rebuild modal closed", 10*time.Second)

	// --------------------------- command palette --------------------------------
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-palette-home")
	tab.waitExpr(`location.hash==='#/'`, "dashboard hash", 10*time.Second)
	tab.call(`jsClick('#command-trigger')`, "gallery-palette-open")
	tab.waitExpr(`!document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "palette open", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("d28-palette")
	// Filtered + empty states via the input's own filter path.
	tab.setPaletteQuery("se")
	tab.waitExpr(`all('.palette-option').length===1`, "palette filtered", 5*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.shot("d29-palette-filtered")
	tab.setPaletteQuery("zzzz")
	tab.waitExpr(`all('.palette-option').length===0`, "palette empty", 5*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.shot("d30-palette-empty")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "palette closed", 10*time.Second)

	// ------------------- assistant window 1: framed + dock + panel ---------------
	// The ONE relaxed-air-gap window of the gallery: the agent origin rides
	// only while the assistant route is framed.
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	tab.call(`(function(){location.hash='#/s/`+alphaID+`/assistant';return 'OK';})()`, "gallery-assistant-enter")
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "assistant frame loaded", 30*time.Second)
	tab.settle(2 * time.Second)
	tab.shot("e01-assistant-framed")

	// The pill drawer over the frame.
	tab.call(focusClickPillExpr, "gallery-drawer-open")
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, "drawer visible", 5*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("e02-assistant-drawer")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "drawer closed", 5*time.Second)

	// The gear settings panel: top, then the danger group at the bottom.
	tab.call(gearOpenExpr, "gallery-panel-open")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "panel open", 20*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("e03-panel-top")
	tab.call(`(function(){var b=document.querySelector('#sandbox-settings-panel .sandbox-panel-body');if(!b)return 'NOBODY';b.scrollTop=b.scrollHeight;return 'OK';})()`, "gallery-panel-scroll")
	t.Logf("panel body scroll readback: %s", tab.jsStr(`(function(){var b=document.querySelector('#sandbox-settings-panel .sandbox-panel-body');var s=document.getElementById('sandbox-settings-panel');return 'body['+b.scrollTop+'/'+b.scrollHeight+'/'+b.clientHeight+'] sheet['+s.scrollTop+'/'+s.scrollHeight+'/'+s.clientHeight+']';})()`))
	tab.settle(600 * time.Millisecond)
	t.Logf("panel body scroll readback after settle: %s", tab.jsStr(`(function(){var b=document.querySelector('#sandbox-settings-panel .sandbox-panel-body');return 'body['+b.scrollTop+']';})()`))
	tab.shot("e04-panel-danger")

	// The nested Internet modal over the panel; one Escape closes one layer.
	tab.cardAction("Internet access", "Change", "gallery-panel-modal-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "nested modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("e05-panel-nested-modal")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "nested modal closed", 10*time.Second)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "panel closed", 10*time.Second)

	// Leave the framed window, then back to the strict panel-only policy.
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-assistant-exit")
	tab.waitExpr(`location.hash==='#/'`, "dashboard hash after assistant", 20*time.Second)
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()

	// ------------------- honest stopped / missing states ------------------------
	tab.call(`(function(){location.hash='#/s/`+betaID+`/assistant';return 'OK';})()`, "gallery-assistant-stopped")
	tab.wantText("This sandbox is not running. Start it to open the assistant.", "gallery-stopped-copy")
	tab.settle(1200 * time.Millisecond)
	tab.shot("f01-assistant-stopped")

	tab.call(`(function(){location.hash='#/s/no-such-id/assistant';return 'OK';})()`, "gallery-assistant-missing")
	tab.wantText("That sandbox was not found.", "gallery-missing-copy")
	tab.settle(1200 * time.Millisecond)
	tab.shot("f02-assistant-missing")
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-back-home")
	tab.waitExpr(`location.hash==='#/'`, "dashboard hash final", 10*time.Second)

	// ------------------------------ dark theme ----------------------------------
	// The REAL cycle: the sidebar-footer toggle (auto -> light -> dark). The
	// main pages/modals/panel are recaptured in dark; the theme returns to
	// auto afterwards.
	tab.call(`jsClick('#theme-toggle')`, "gallery-theme-light")
	tab.waitExpr(`document.documentElement.getAttribute('data-theme')==='light'`, "theme light", 10*time.Second)
	tab.call(`jsClick('#theme-toggle')`, "gallery-theme-dark")
	tab.waitExpr(`document.documentElement.getAttribute('data-theme')==='dark'`, "theme dark", 10*time.Second)

	tab.waitExpr(`all('a.dash-name').length===2`, "dark dashboard cards", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("k01-dashboard-dark")

	tab.call(`(function(){location.hash='#/s/`+betaID+`';return 'OK';})()`, "gallery-dark-beta")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='beta');})()`, "dark beta header", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("k02-sandbox-stopped-dark")

	tab.call(`(function(){location.hash='#/s/`+alphaID+`';return 'OK';})()`, "gallery-dark-alpha")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='alpha');})()`, "dark alpha header", 20*time.Second)
	tab.waitExpr(`!!document.querySelector('a.sb-open')`, "dark alpha detail", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("k02b-sandbox-running-dark")

	tab.call(`(function(){location.hash='#/server';return 'OK';})()`, "gallery-dark-server")
	tab.wantText("System image", "gallery-dark-server-page")
	tab.settle(1500 * time.Millisecond)
	tab.shot("k03-server-dark")

	tab.call(`(function(){location.hash='#/s/`+betaID+`';return 'OK';})()`, "gallery-dark-instructions")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='beta');})()`, "dark beta header 2", 20*time.Second)
	tab.cardAction("Global instructions", "Manage", "gallery-dark-instructions-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "dark instructions modal", 10*time.Second)
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');if(!m)return false;var p=m.querySelector('pre.notice-fixed');if(!p)return false;var t=p.textContent;return t.indexOf('Reading')!==0&&t.indexOf('could not be read')!==0;})()`, "dark fixed notice loaded", 15*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("k04-modal-instructions-dark")
	tab.modalClick("Cancel", "gallery-dark-instructions-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "dark instructions modal closed", 10*time.Second)

	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-dark-palette-home")
	tab.waitExpr(`location.hash==='#/'`, "dark dashboard hash", 10*time.Second)
	tab.call(`jsClick('#command-trigger')`, "gallery-dark-palette-open")
	tab.waitExpr(`!document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "dark palette open", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("k05-palette-dark")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "dark palette closed", 10*time.Second)

	// Assistant window 2: the settings panel over the frame in dark.
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	tab.call(`(function(){location.hash='#/s/`+alphaID+`/assistant';return 'OK';})()`, "gallery-dark-assistant")
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "dark assistant frame loaded", 30*time.Second)
	tab.call(gearOpenExpr, "gallery-dark-panel-open")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "dark panel open", 20*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("k06-panel-dark")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "dark panel closed", 10*time.Second)
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-dark-assistant-exit")
	tab.waitExpr(`location.hash==='#/'`, "dark dashboard hash 2", 20*time.Second)
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()

	// Theme back to auto (the cycle's third step).
	tab.call(`jsClick('#theme-toggle')`, "gallery-theme-auto")
	tab.waitExpr(`!document.documentElement.hasAttribute('data-theme')`, "theme auto", 10*time.Second)

	// ------------------------------ phone 390x844 --------------------------------
	tab.setViewport(390, 844)
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar-toggle')).display !== 'none'`, "phone drawer toggle", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m01-dashboard-phone")

	tab.call(`jsClick('#sidebar-toggle')`, "gallery-phone-drawer-open")
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, "phone drawer visible", 5*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("m02-drawer-phone")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "phone drawer closed", 5*time.Second)

	tab.call(`jsClick('#command-trigger')`, "gallery-phone-palette-open")
	tab.waitExpr(`!document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "phone palette open", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m03-palette-phone")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "phone palette closed", 10*time.Second)

	tab.call(`jsClick('#new-sandbox')`, "gallery-phone-wizard-open")
	tab.wantText("Step 1 of 5 — Name", "gallery-phone-wizard-step1")
	tab.settle(1200 * time.Millisecond)
	tab.shot("m04-wizard-phone")
	tab.clickText("button", "Cancel", "gallery-phone-wizard-cancel")
	tab.waitExpr(`all('.overlay-backdrop').length===0`, "phone wizard closed", 10*time.Second)

	tab.call(`(function(){location.hash='#/s/`+betaID+`';return 'OK';})()`, "gallery-phone-beta")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='beta');})()`, "phone beta header", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m05-sandbox-phone")

	// Assistant window 3: the settings panel over the frame on a phone.
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	tab.call(`(function(){location.hash='#/s/`+alphaID+`/assistant';return 'OK';})()`, "gallery-phone-assistant")
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "phone assistant frame loaded", 30*time.Second)
	tab.call(gearOpenExpr, "gallery-phone-panel-open")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, "phone panel open", 20*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot("m06-panel-phone")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "phone panel closed", 10*time.Second)
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-phone-assistant-exit")
	tab.waitExpr(`location.hash==='#/'`, "phone dashboard hash", 20*time.Second)
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.setViewport(1280, 800)

	// ------------------------------ final traps ----------------------------------
	tab.checkAirGap()
	tab.checkNoDialogs()
}

// setPaletteQuery drives the palette search input through its own input
// event (the filter path) — a gallery convenience, not a pin.
func (b *browserTab) setPaletteQuery(query string) {
	b.t.Helper()
	b.call(`(function(){var i=document.getElementById('command-palette-input');if(!i)return 'NOINPUT';i.value=`+q(query)+`;i.dispatchEvent(new Event('input',{bubbles:true}));return 'OK';})()`, "palette-query")
}

// seedGalleryFiles adds the gallery's read-only seed content to a freshly
// seeded fake pair (runs inside BeforeDaemon, before the daemon boots):
//
//   - alpha's project folder: a real listing for the Files page (two files,
//     a subfolder with a file, and one deliberately long name to show how
//     the list handles wide rows);
//   - beta's instance: a boot-console log (the Logs page's "System startup"
//     tab) and two fake home backups (the Restore modal's list).
//
// Nothing here is ever booted, served, or written by production code paths
// beyond the read-only GET routes the pages already use.
func seedGalleryFiles(stateDir string) error {
	proj := filepath.Join(stateDir, "projects", alphaID)
	files := map[string]string{
		"notes.txt": "Buy milk\nWalk the dog before sunset\n",
		"README.md": "# gallery sandbox\n\nA seeded project folder for the visual gallery run.\n",
		"a-fairly-long-file-name-to-check-how-the-files-list-handles-wide-rows-and-overflow.txt": "The quick brown fox jumps over the lazy dog.\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(proj, name), []byte(body), 0644); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(proj, "src"), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(proj, "src", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0644); err != nil {
		return err
	}

	inst := filepath.Join(stateDir, "instances", betaID)
	bootLog := "SeaBIOS (version 1.16.0)\nBooting from Hard Disk...\n" +
		"[    0.523411] Linux version 6.8.0 (gallery seed)\n" +
		"[    1.204882] systemd[1]: Detected virtualization qemu.\n" +
		"[    3.887104] gallery: fake boot console for the visual gallery\n" +
		"gallery login: agent\n"
	if err := os.WriteFile(filepath.Join(inst, "qemu.log"), []byte(bootLog), 0644); err != nil {
		return err
	}
	hb := filepath.Join(inst, "home-backups")
	if err := os.MkdirAll(hb, 0700); err != nil {
		return err
	}
	for _, name := range []string{"2026-12-18T10-00-00Z.tar.gz", "2026-12-19T10-00-00Z.tar.gz"} {
		if err := os.WriteFile(filepath.Join(hb, name), []byte("gallery fake home-backup seed\n"), 0600); err != nil {
			return err
		}
	}
	return nil
}
