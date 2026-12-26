// visual_gallery_test.go — TestVisualGallery (Phase B Task 7): the evidence
// harness. It walks EVERY user-visible surface of the panel on VM-free
// fixtures and writes one screenshot per surface — desktop 1280x800 in
// light, the same surface set again in DARK via the real toggle cycle, and
// the phone-critical set at 390x844 — so implementers and reviewers can audit
// the UI as the operator experiences it before the Phase B polish tasks
// reshape it (the fix round extended dark+phone to every distinct page,
// modal and panel per the Task 7 review). A THIRD fixture (round 4,
// "gallery-wizard-walk") seeds the minimum honest golden state so the
// create wizard's UNGATED walk — steps 1-5 + the name refusal — stays in
// the evidence set while the cold/main fixtures keep the honest no-golden
// gate shots (interim MIN-3 gates the walk while golden.present is false).
//
// It is NOT an acceptance pin: the only assertions are setup sanity (the
// waits below), the JS-dialog tripwire, the air-gap policy, the
// danger-group scroll readback (Minor 2 of the review: the shot must never
// repeat the previous frame), and the phone files-row verb-attachment
// tripwire (final re-review MIN-5/CAR-1: the verbs must ride the name row).
// The product of the run is the screenshot inventory itself (audit-phase-b.md
// reads it). Round 5 added six frames: the ungated dark wizard steps 2-5
// (w08-w11, GAP-2), the amber commit's hover on the fixed paper in dark
// (k10b, RES-3), and the phone assistant-stopped frame (m12, GAP-1).
//
// Safety contract (same class as (a)/(d)/(e) and the Homebase scenarios):
//
//   - VM-free: the "running" sandbox is the seeded fake sleep process
//     (seedFakeSandboxes) and the agent is the loopback fake (startFakeAgent);
//     NO real golden image is ever seeded and NO sandbox lifecycle verb is
//     ever POSTed (no create/start/stop/restart/reset/restore/delete/
//     rotate-password). The wizard-walk fixture seeds the minimum honest
//     DUMMY golden state (seedGalleryGolden: a readable vm-image.stamp — the
//     only file the present flag reads — plus a placeholder under the
//     golden's name that says it is a placeholder) so GET /api/state reports
//     golden.present=true and the create gate stays off; nothing boots (the
//     create verb is never POSTed, so no code path ever opens the
//     placeholder). Every modal is opened and then CANCELLED/Escape-closed —
//     the Save/Set/Stop/Reset/Delete/Restore/Create verbs inside are never
//     clicked.
//   - No secret ever reaches a screenshot: the Password card's Reveal is
//     never clicked (the gallery only opens the "Set the password" modal).
//   - No real external URL is ever opened: the only cross-origin surface is
//     the framed fake agent, and the agent origin is opted into (setAgent-
//     Origin) ONLY while an assistant route is framed and cleared right
//     after (the strict panel-only policy holds everywhere else).
//   - Gated twice: ASB_BROWSER_E2E=1 AND ASB_VISUAL_GALLERY=1 (it skips
//     otherwise, so the normal suite never pays for it).
//   - Deterministic run dir (Minor 1 of the review): at start the harness
//     removes the PREVIOUS run's *.png from the resolved shots dir — scoped
//     to exactly $ASB_SHOTS_DIR/$ASB_SHOTS_RUNID (never any other path) —
//     and logs the count, so a reused label never keeps stale evidence.
//
// Run recipe (deterministic directory via ASB_SHOTS_RUNID):
//
//	cd tests/browser && ASB_BROWSER_E2E=1 ASB_VISUAL_GALLERY=1 \
//	  ASB_SHOTS_DIR=/tmp/opencode/ui-gallery ASB_SHOTS_RUNID=gallery-baseline \
//	  go test -count=1 -run TestVisualGallery -v -timeout 8m
package browser

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

	// --------------------- deterministic run-dir hygiene ---------------------
	// Scoped to the exact resolved run dir: only top-level *.png entries of
	// $ASB_SHOTS_DIR/$ASB_SHOTS_RUNID are removed, and the count is logged.
	// Anything else (other labels, subdirs, non-PNG files) is untouched.
	dir, err := shotsDir()
	if err != nil {
		t.Fatalf("resolve shots dir: %v", err)
	}
	removed := 0
	if entries, rerr := os.ReadDir(dir); rerr == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".png") {
				continue
			}
			if rerr := os.Remove(filepath.Join(dir, e.Name())); rerr == nil {
				removed++
			}
		}
	}
	t.Logf("gallery: cleared %d stale PNG(s) from the run dir %s", removed, dir)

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

	// Task 9 review minor: the dark pass used to start post-sign-in, leaving
	// the guest screens unproven in dark. The theme toggle IS guest chrome
	// (pinned visible in the minimal strip), so cycle it auto -> light ->
	// dark on the sign-in screen, capture, then cycle back to auto so the
	// rest of the cold walk starts from the default theme.
	coldTab.call(`jsClick('#theme-toggle')`, "gallery-cold-theme-light")
	coldTab.waitExpr(`document.documentElement.getAttribute('data-theme')==='light'`, "cold theme light", 10*time.Second)
	coldTab.call(`jsClick('#theme-toggle')`, "gallery-cold-theme-dark")
	coldTab.waitExpr(`document.documentElement.getAttribute('data-theme')==='dark'`, "cold theme dark", 10*time.Second)
	coldTab.settle(1200 * time.Millisecond)
	coldTab.shot("c01b-signin-dark")
	coldTab.call(`jsClick('#theme-toggle')`, "gallery-cold-theme-auto")
	coldTab.waitExpr(`!document.documentElement.hasAttribute('data-theme')`, "cold theme auto", 10*time.Second)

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
			// The seed's own contract (review Minor 3): a seedGalleryFiles
			// failure must reap the fake child here, not lean on the fixture
			// teardown's generic safety net.
			if err := seedGalleryFiles(stateDir); err != nil {
				s.cleanup()
				return err
			}
			writeMonitoringFixture(t, stateDir, s.Alpha.ID, s.Beta.ID)
			return nil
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
	galleryWizardWalk(tab, wizardSlugs{
		step1: "d02-wizard-name", step1Error: "d02b-wizard-name-error",
		step2: "d03-wizard-assistant", step3: "d04-wizard-internet",
		step4: "d05-wizard-sizing", step5: "d06-wizard-addons",
	}, true)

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
	galleryRunSandboxModals(tab, "d09", "")
	// Task 10 fix round I-2 evidence: the danger dialogs' neutral Cancel
	// HOVER on the fixed-light paper (real pointer + computed-bg readback).
	galleryDangerHoverWalk(tab, "d09b", "")

	// --------------------- alpha: the RUNNING sandbox page ----------------------
	// Read-only visit: NO lifecycle verb is clicked (Restart/Stop/Open
	// assistant all stay untouched — the page shot is the surface).
	galleryAlphaPage(tab, "d08-sandbox-running")
	galleryRunStopModal(tab, "d15-modal-stop")

	// --------------------------- files and logs --------------------------------
	galleryFilesPage(tab, "d20-files")
	galleryLogsPage(tab, "d21-logs")

	// --------------------------- System Settings --------------------------------
	galleryServerPage(tab, "d22-server")
	galleryServerScrolledShot(tab, "d22b-server-cards-bottom")
	galleryRunServerModals(tab, "d23", "")
	galleryMonitoringPage(tab, "d24-monitoring")
	galleryMonitoringUsageModal(tab, "d25-monitoring-usage-modal")

	// --------------------------- command palette --------------------------------
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-palette-home")
	tab.waitExpr(`location.hash==='#/'`, "dashboard hash", 10*time.Second)
	galleryPaletteWalk(tab, "d28", "")

	// ------------------- assistant window 1: framed + hover rail + panel --------
	// The ONE relaxed-air-gap window of the light walk: the agent origin rides
	// only while the assistant route is framed.
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	galleryEnterAssistant(tab)
	tab.settle(2 * time.Second)
	tab.shot("e01-assistant-framed")
	galleryDrawerShot(tab, "e02-assistant-sidebar", "rail")
	galleryPanelTopShot(tab, "e03-panel-top")
	galleryPanelDangerShot(tab, "e04-panel-danger")
	// The nested Internet modal over the panel; one Escape closes one layer.
	tab.cardAction("Internet access", "Change", "gallery-panel-modal-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "nested modal", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("e05-panel-nested-modal")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "nested modal closed", 10*time.Second)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('sandbox-settings-panel')`, "panel closed", 10*time.Second)
	galleryLeaveAssistant(tab)

	// ------------------- honest stopped / missing states ------------------------
	galleryStoppedState(tab, "f01-assistant-stopped")
	galleryMissingState(tab, "f02-assistant-missing")

	// ------------------------------ dark theme ----------------------------------
	// The REAL cycle: the sidebar-footer toggle (auto -> light -> dark). Every
	// distinct page, modal and panel is recaptured in dark; the theme returns
	// to auto afterwards (the cycle's third step).
	tab.call(`jsClick('#theme-toggle')`, "gallery-theme-light")
	tab.waitExpr(`document.documentElement.getAttribute('data-theme')==='light'`, "theme light", 10*time.Second)
	tab.call(`jsClick('#theme-toggle')`, "gallery-theme-dark")
	tab.waitExpr(`document.documentElement.getAttribute('data-theme')==='dark'`, "theme dark", 10*time.Second)

	tab.waitExpr(`all('a.dash-name').length===2`, "dark dashboard cards", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("k01-dashboard-dark")
	galleryWizardWalk(tab, wizardSlugs{
		step1: "k02-wizard-name-dark", step2: "k03-wizard-assistant-dark",
		step3: "k04-wizard-internet-dark", step4: "k05-wizard-sizing-dark",
		step5: "k06-wizard-addons-dark",
	}, false)
	tab.call(`(function(){location.hash='#/s/`+betaID+`';return 'OK';})()`, "gallery-dark-beta")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='beta');})()`, "dark beta header", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("k07-sandbox-stopped-dark")
	galleryRunSandboxModals(tab, "k08", "-dark")
	// I-2 evidence in dark — the ramp where the theme-flipped hover wash
	// used to swallow the fixed paper ink at ~1.01:1.
	galleryDangerHoverWalk(tab, "k08b", "-dark")
	galleryAlphaPage(tab, "k09-sandbox-running-dark")
	galleryRunStopModal(tab, "k10-modal-stop-dark")
	// RES-3 evidence: the amber paper's own hover wash under the amber
	// commit in dark — the ramp where the theme-flipped --surface-raised
	// used to leak a dark slab under fixed-light paper ink (the M2 class).
	galleryAmberCommitHoverShot(tab, "k10b-modal-stop-commit-hover-dark")
	galleryFilesPage(tab, "k11-files-dark")
	galleryLogsPage(tab, "k12-logs-dark")
	galleryServerPage(tab, "k13-server-dark")
	galleryServerScrolledShot(tab, "k14-server-cards-bottom-dark")
	galleryRunServerModals(tab, "k15", "-dark")
	galleryMonitoringPage(tab, "k15b-monitoring-dark")
	galleryMonitoringUsageModal(tab, "k15c-monitoring-usage-modal-dark")

	// Assistant window 2 (dark): framed + expanded sidebar + panel top + panel danger.
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	galleryEnterAssistant(tab)
	tab.settle(2 * time.Second)
	tab.shot("k16-assistant-framed-dark")
	galleryDrawerShot(tab, "k17-assistant-sidebar-dark", "rail")
	galleryPanelTopShot(tab, "k18-panel-top-dark")
	galleryPanelDangerShot(tab, "k19-panel-danger-dark")
	galleryLeaveAssistant(tab)

	galleryStoppedState(tab, "k20-assistant-stopped-dark")
	galleryMissingState(tab, "k21-assistant-missing-dark")
	galleryPaletteWalk(tab, "k22", "-dark")

	// Theme back to auto before the phone walk (which renders light).
	tab.call(`jsClick('#theme-toggle')`, "gallery-theme-auto")
	tab.waitExpr(`!document.documentElement.hasAttribute('data-theme')`, "theme auto", 10*time.Second)

	// ------------------------------ phone 390x844 --------------------------------
	tab.setViewport(390, 844)
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar-toggle')).display !== 'none'`, "phone drawer toggle", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m01-dashboard-phone")

	galleryDrawerShot(tab, "m02-drawer-phone", "toggle")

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

	tab.call(`(function(){location.hash='#/server';return 'OK';})()`, "gallery-phone-server")
	tab.wantText("System image", "gallery-phone-server-page")
	tab.settle(1200 * time.Millisecond)
	tab.shot("m06-server-phone")

	tab.call(`(function(){location.hash='#/monitoring';return 'OK';})()`, "gallery-phone-monitoring")
	tab.waitExpr(`document.querySelectorAll('.monitor-server svg.chart-svg').length===3`, "phone monitoring charts", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m06b-monitoring-phone")

	tab.call(`(function(){location.hash='#/s/`+alphaID+`/files';return 'OK';})()`, "gallery-phone-files")
	tab.waitExpr(`all('.file-row').length>=4`, "phone files listing", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m07-files-phone")
	// MIN-5/CAR-1 tripwire: on the phone the verb group rides the NAME row —
	// the actions' box overlaps the name's vertical span, stops above the
	// meta line, and sits flush to the row's right edge. The old full-width
	// name wrap dropped Download/Delete onto the meta line below a wrapped
	// name (shot 83-m07); a detached verb group fails here, not by eye.
	if got := tab.jsStr(`(function(){var r=all('.file-row').find(function(x){return x.querySelector('.file-actions');});if(!r)return 'NOROW';var a=r.querySelector('.file-actions').getBoundingClientRect();var m=r.querySelector('.file-meta');if(!m)return 'NOMETA';var mr=m.getBoundingClientRect();var n=r.querySelector('.file-name').getBoundingClientRect();if(!(a.top<n.bottom&&a.bottom>n.top))return 'DETACHED';if(a.bottom>mr.top+4)return 'BELOW-META';var rr=r.getBoundingClientRect();if(rr.right-a.right>24)return 'NOT-FLUSH';return 'OK';})()`); got != "OK" {
		t.Fatalf("phone files row verb attachment = %q, want OK — the verbs must ride the name row (final re-review MIN-5/CAR-1)", got)
	}

	tab.call(`(function(){location.hash='#/s/`+betaID+`/logs';return 'OK';})()`, "gallery-phone-logs")
	tab.wantText("System startup", "gallery-phone-logs-tab")
	tab.settle(1200 * time.Millisecond)
	tab.shot("m08-logs-phone")

	// Phone modals: the two cramped ones — Internet (with the sites editor
	// mounted) and Global instructions (fixed notice loaded).
	tab.call(`(function(){location.hash='#/s/`+betaID+`';return 'OK';})()`, "gallery-phone-beta-2")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='beta');})()`, "phone beta header 2", 20*time.Second)
	tab.cardAction("Internet access", "Change", "gallery-phone-internet-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "phone internet modal", 10*time.Second)
	gallerySitesStep(tab)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m09-modal-internet-phone")
	tab.modalClick("Cancel", "gallery-phone-internet-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "phone internet modal closed", 10*time.Second)

	tab.cardAction("Global instructions", "Manage", "gallery-phone-instructions-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, "phone instructions modal", 10*time.Second)
	galleryNoticeStep(tab)
	tab.settle(1200 * time.Millisecond)
	tab.shot("m10-modal-instructions-phone")
	tab.modalClick("Cancel", "gallery-phone-instructions-cancel")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, "phone instructions modal closed", 10*time.Second)

	// Assistant window 3 (phone): the 48px top strip with the framed agent
	// full-width under it, the tap-opened top sheet over the frame, then the
	// settings panel over the frame.
	tab.setAgentOrigin(seed.Alpha.Ports.AgentWeb)
	galleryEnterAssistant(tab)
	tab.shot("m13-assistant-phone-strip")
	tab.call(`(function(){var sb=document.getElementById('sidebar');if(!sb)return 'NOSB';sb.dispatchEvent(new MouseEvent('click',{bubbles:true,cancelable:true}));return 'OK';})()`, "gallery-phone-strip-open")
	tab.waitExpr(`document.getElementById('app').classList.contains('drawer-open')`, "phone assistant sheet open", 10*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.shot("m14-assistant-phone-sheet")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "phone assistant sheet closed", 10*time.Second)
	galleryPanelTopShot(tab, "m11-panel-phone")
	galleryLeaveAssistant(tab)
	// GAP-1 closed (round 5): the stopped assistant's Start door on the
	// phone — the round-4 phone set had no stopped frame, so the new door's
	// phone rendering was unverified (desktop light+dark: 40, 72).
	galleryStoppedState(tab, "m12-assistant-stopped-phone")

	// Phone DARK pair (review round 1, evidence gap #6): the k-series dark
	// recaptures are desktop-only. The phone blocks are geometry-only over
	// the root token swap, but a phone-dark capture closes the loop the way
	// light has. The real toggle cycle: auto -> light -> dark, capture,
	// back to auto for the wizard-walk fixture's phone step.
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-phone-dark-home")
	tab.waitExpr(`location.hash==='#/'`, "gallery-phone-dark-dashboard", 20*time.Second)
	tab.call(`jsClick('#sidebar-toggle')`, "gallery-phone-dark-open")
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, "gallery-phone-dark-drawer", 10*time.Second)
	tab.call(`jsClick('#theme-toggle')`, "gallery-phone-dark-t1")
	tab.waitExpr(`document.documentElement.getAttribute('data-theme')==='light'`, "gallery-phone-dark-light", 10*time.Second)
	tab.call(`jsClick('#theme-toggle')`, "gallery-phone-dark-t2")
	tab.waitExpr(`document.documentElement.getAttribute('data-theme')==='dark'`, "gallery-phone-dark-set", 10*time.Second)
	tab.call(`jsClick('#sidebar-close')`, "gallery-phone-dark-close")
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "gallery-phone-dark-closed", 10*time.Second)
	tab.settle(700 * time.Millisecond)
	tab.shot("m15-dashboard-phone-dark")
	tab.call(`jsClick('#sidebar-toggle')`, "gallery-phone-dark-open2")
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, "gallery-phone-dark-drawer2", 10*time.Second)
	tab.settle(700 * time.Millisecond)
	tab.shot("m16-drawer-phone-dark")
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "gallery-phone-dark-closed2", 10*time.Second)
	tab.call(`jsClick('#sidebar-toggle')`, "gallery-phone-dark-open3")
	tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, "gallery-phone-dark-drawer3", 10*time.Second)
	tab.call(`jsClick('#theme-toggle')`, "gallery-phone-auto-back")
	tab.waitExpr(`!document.documentElement.hasAttribute('data-theme')`, "gallery-phone-dark-auto", 10*time.Second)
	tab.call(`jsClick('#sidebar-close')`, "gallery-phone-dark-close3")
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, "gallery-phone-dark-closed3", 10*time.Second)

	tab.setViewport(1280, 800)

	// ------------------ wizard-walk fixture: seeded golden -------------------
	// Interim MIN-3 gates the create wizard while golden.present is false, so
	// the shots above honestly stop the walk at step 1 (the gate + the
	// disabled Next). The wizard steps are a real product surface, so a THIRD
	// fixture seeds the minimum honest golden state (seedGalleryGolden: a
	// readable vm-image.stamp — the only file the present flag reads — plus a
	// placeholder under the golden's name) in BeforeDaemon and walks the
	// UNGATED wizard here: steps 1→5 + the name refusal in desktop light, one
	// dark and one phone step. No VM verb is ever POSTed; every open ends at
	// Escape/Cancel (Create is never clicked).
	walk := startFixtureWithOptions(t, "gallery-wizard-walk", &modelCfg{}, fixtureOptions{
		BeforeDaemon: func(stateDir string, panelPort int) error {
			return seedGalleryGolden(stateDir)
		},
	})
	defer walk.teardown()

	walk.bootstrapPassphrase(t, galleryPass)
	walk.clientSignIn(t)

	// Verify the seed flipped golden.present BEFORE any walking: the Go
	// client reads the same GET /api/state DTO the wizard gate reads, so a
	// false here would mean the walk silently records the gate again.
	presentDeadline := time.Now().Add(15 * time.Second)
	for !walk.state().Golden.Present {
		if time.Now().After(presentDeadline) {
			t.Fatalf("gallery-wizard-walk: golden.present never flipped true (seeded stamp unreadable; daemon log tail: %s)", walk.tail())
		}
		time.Sleep(200 * time.Millisecond)
	}

	walkAlloc, cancelWalkAlloc := chromeAllocator(t)
	defer cancelWalkAlloc()
	walkTab := openTab(t, walkAlloc, walk.panelHost())
	defer walkTab.cancelTab()

	walkTab.navigate(walk.baseURL + "/")
	walkTab.signInUI(galleryPass)
	walkTab.waitForShellAuthed("true")
	// The seeded regime, browser-side: the empty dashboard's no-golden hint
	// (the wizard gate's sibling surface) must be ABSENT.
	walkTab.wantAbsent("The server has no system image yet", "walk-no-golden-hint", 10*time.Second)

	// Light: the full ungated walk — step 1, the honest name refusal, then
	// steps 2→5, Escape-closed at the end.
	galleryWizardWalk(walkTab, wizardSlugs{
		step1: "w01-wizard-name", step1Error: "w01b-wizard-name-error",
		step2: "w02-wizard-assistant", step3: "w03-wizard-internet",
		step4: "w04-wizard-sizing", step5: "w05-wizard-addons",
	}, true)

	// Dark: one ungated step — step 1, the pair with the main fixture's
	// gated k02 shows the gate notice on/off in the dark ramp. The REAL
	// toggle cycle auto -> light -> dark, capture, back to auto.
	walkTab.call(`jsClick('#theme-toggle')`, "walk-theme-light")
	walkTab.waitExpr(`document.documentElement.getAttribute('data-theme')==='light'`, "walk theme light", 10*time.Second)
	walkTab.call(`jsClick('#theme-toggle')`, "walk-theme-dark")
	walkTab.waitExpr(`document.documentElement.getAttribute('data-theme')==='dark'`, "walk theme dark", 10*time.Second)
	galleryWizardOpenShot(walkTab, "w06-wizard-name-dark", "escape")
	// GAP-2 closed (round 5): the dark ramp now carries the ungated walk's
	// tail — steps 2-5 — not only step 1. The round-4 report queued exactly
	// this ("extend the fixture's dark capture to steps 2-5").
	galleryWizardDarkSteps(walkTab, wizardSlugs{
		step2: "w08-wizard-assistant-dark", step3: "w09-wizard-internet-dark",
		step4: "w10-wizard-sizing-dark", step5: "w11-wizard-addons-dark",
	})
	walkTab.call(`jsClick('#theme-toggle')`, "walk-theme-auto")
	walkTab.waitExpr(`!document.documentElement.hasAttribute('data-theme')`, "walk theme auto", 10*time.Second)

	// Phone: one ungated step at 390x844 — the pair with the gated m04.
	// Closes the way the phone walk does (step 1's Cancel).
	walkTab.setViewport(390, 844)
	galleryWizardOpenShot(walkTab, "w07-wizard-name-phone", "cancel")
	// Review round 1, evidence gap #7: the TALLEST wizard step on a phone —
	// step 4's stacked sizing tiles + model/context fields inside the
	// scrolling sheet with the pinned action row. The structure says it
	// fits; one capture with a fit readback pins it visually.
	galleryWizardPhoneSizingShot(walkTab, "w12-wizard-sizing-phone")
	walkTab.setViewport(1280, 800)

	walkTab.checkAirGap()
	walkTab.checkNoDialogs()

	// ------------------------------ final traps ----------------------------------
	tab.checkAirGap()
	tab.checkNoDialogs()
}

// ------------------------------ gallery helpers -------------------------------

// wizardSlugs names the wizard's six evidence shots (the error shot is
// optional — only the light walk reproduces the name refusal).
type wizardSlugs struct{ step1, step1Error, step2, step3, step4, step5 string }

// galleryWizardWalk steps the create wizard 1→5, shooting each step, and
// closes with Escape at step 5 (its footer is Back + Create sandbox — there
// is no Cancel there, and Create is never clicked).
func galleryWizardWalk(tab *browserTab, sl wizardSlugs, withError bool) {
	p := sl.step1 + "-open"
	tab.clickText("button", "New sandbox", p)
	tab.wantText("Step 1 of 5 — Name", sl.step1)
	tab.settle(1200 * time.Millisecond)
	// Interim MIN-3: the main/cold fixtures seed no golden, so the create gate
	// shows and the footer verb is DISABLED on every step — the gate blocks
	// the walk, not only the final CTA, and the notice's System Settings link
	// is the way forward. The walk therefore stops at step 1 there (the shot
	// records the gate + the disabled Next); the round-4 wizard-walk fixture
	// seeds a dummy golden state and runs the full walk there, so the step
	// shots stay in the evidence set.
	if got := tab.jsStr(`(function(){var g=document.querySelector('.overlay-sheet .wiz-gate');var b=matchEl(Array.from(document.querySelectorAll('.overlay-sheet .wiz-nav button')),'Next',false);return (g?'GATE':'NOGATE')+'|'+(b?String(b.disabled):'NONEXT');})()`); got == "GATE|true" {
		tab.shot(sl.step1)
		tab.pressKey(kb.Escape)
		tab.waitExpr(`all('.overlay-backdrop').length===0`, sl.step1+"-closed", 10*time.Second)
		return
	}
	tab.shot(sl.step1)
	if withError {
		// The honest name refusal: the slug rules refuse inline, no dialog.
		tab.setField("Sandbox name", "Bad Name!!")
		tab.clickText("button", "Next", sl.step1Error+"-refuse")
		tab.wantText("Use letters, digits, spaces or hyphens, and a letter or digit at each end.", sl.step1Error)
		tab.settle(800 * time.Millisecond)
		tab.shot(sl.step1Error)
	}
	tab.setField("Sandbox name", "gallery-probe")
	tab.clickText("button", "Next", sl.step1+"-next")

	tab.wantText("Step 2 of 5 — Pick your assistant", sl.step2)
	tab.pickTile("OpenCode")
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step2)
	tab.clickText("button", "Next", sl.step2+"-next")

	tab.wantText("Step 3 of 5 — Internet", sl.step3)
	tab.pickTile("Nothing but the model (default)")
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step3)
	tab.clickText("button", "Next", sl.step3+"-next")

	tab.wantText("Step 4 of 5 — Sizing", sl.step4)
	tab.pickTile("Standard")
	galleryWaitModelOptions(tab)
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step4)
	tab.clickText("button", "Next", sl.step4+"-next")

	tab.wantText("Step 5 of 5 — Add-ons", sl.step5)
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step5)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`all('.overlay-backdrop').length===0`, sl.step5+"-closed", 10*time.Second)
}

// galleryWizardOpenShot opens the create wizard from the topbar, VERIFIES the
// gate notice is absent (the seeded regime — a gated frame here would mean
// the seed did not take), shoots the step-1 frame, and closes the overlay.
// closer names the way out: "escape" (the desktop dark capture) or "cancel"
// (step 1's Cancel — the phone walk's proven close at 390x844).
// galleryWizardPhoneSizingShot walks the ungated wizard to step 4 (Sizing —
// the tallest step: stacked tiles, model select, context field) on a phone
// viewport and shoots it with a fit readback: the sheet stays inside the
// viewport, nothing overflows sideways, and the body scrolls internally.
// Evidence for review round 1's gap #7 (structure said it fits; this pins it).
func galleryWizardPhoneSizingShot(tab *browserTab, slug string) {
	tab.call(`jsClick('#new-sandbox')`, slug+"-open")
	tab.wantText("Step 1 of 5 — Name", slug+"-step1")
	tab.setField("Sandbox name", "gallery-probe")
	tab.clickText("button", "Next", slug+"-next1")
	tab.wantText("Step 2 of 5 — Pick your assistant", slug+"-step2")
	tab.pickTile("OpenCode")
	tab.clickText("button", "Next", slug+"-next2")
	tab.wantText("Step 3 of 5 — Internet", slug+"-step3")
	tab.pickTile("Nothing but the model (default)")
	tab.clickText("button", "Next", slug+"-next3")
	tab.wantText("Step 4 of 5 — Sizing", slug+"-step4")
	tab.pickTile("Standard")
	galleryWaitModelOptions(tab)
	tab.settle(800 * time.Millisecond)
	got := tab.jsStr(`(function(){var s=document.querySelector('.overlay-sheet');var r=s.getBoundingClientRect();var se=document.scrollingElement;return [String(Math.round(r.top)),String(Math.round(r.bottom)),String(window.innerHeight),String(se.scrollWidth),String(window.innerWidth),String(s.scrollHeight>s.clientHeight)].join('|');})()`)
	f := strings.Split(got, "|")
	if len(f) != 6 {
		tab.t.Fatalf("%s: unexpected fit shape %q", slug, got)
	}
	top, _ := strconv.Atoi(f[0])
	bottom, _ := strconv.Atoi(f[1])
	innerH, _ := strconv.Atoi(f[2])
	scrollW, _ := strconv.Atoi(f[3])
	innerW, _ := strconv.Atoi(f[4])
	if top < 0 || bottom > innerH+1 || scrollW > innerW {
		tab.t.Fatalf("%s: wizard sheet (top %d bottom %d of %d, scrollWidth %d of %d) does not fit the phone viewport", slug, top, bottom, innerH, scrollW, innerW)
	}
	tab.shot(slug)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`all('.overlay-backdrop').length===0`, slug+"-closed", 10*time.Second)
}

func galleryWizardOpenShot(tab *browserTab, slug, closer string) {
	tab.call(`jsClick('#new-sandbox')`, slug+"-open")
	tab.wantText("Step 1 of 5 — Name", slug+"-step1")
	tab.waitExpr(`!document.querySelector('.overlay-sheet .wiz-gate')`, slug+"-ungated", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
	if closer == "cancel" {
		tab.clickText("button", "Cancel", slug+"-cancel")
	} else {
		tab.pressKey(kb.Escape)
	}
	tab.waitExpr(`all('.overlay-backdrop').length===0`, slug+"-closed", 10*time.Second)
}

// galleryWizardDarkSteps walks steps 2→5 of the seeded (ungated) wizard in
// the live theme and shoots each: GAP-2 closed — the round-4 fixture scoped
// the dark capture to step 1 (w06), so the dark ramp carried no ungated
// steps 2-5. It reopens from the topbar, RE-VERIFIES the ungated regime (a
// gated open fails loudly instead of silently shooting gate frames as the
// walk), passes step 1's name, and closes at step 5 with Escape — Create is
// never clicked, same safety contract as the light walk.
func galleryWizardDarkSteps(tab *browserTab, sl wizardSlugs) {
	tab.clickText("button", "New sandbox", "wizard-dark-steps-open")
	tab.wantText("Step 1 of 5 — Name", "wizard-dark-steps-step1")
	tab.waitExpr(`!document.querySelector('.overlay-sheet .wiz-gate')`, "wizard-dark-steps-ungated", 10*time.Second)
	tab.setField("Sandbox name", "gallery-probe")
	tab.clickText("button", "Next", "wizard-dark-steps-next1")

	tab.wantText("Step 2 of 5 — Pick your assistant", sl.step2)
	tab.pickTile("OpenCode")
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step2)
	tab.clickText("button", "Next", sl.step2+"-next")

	tab.wantText("Step 3 of 5 — Internet", sl.step3)
	tab.pickTile("Nothing but the model (default)")
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step3)
	tab.clickText("button", "Next", sl.step3+"-next")

	tab.wantText("Step 4 of 5 — Sizing", sl.step4)
	tab.pickTile("Standard")
	galleryWaitModelOptions(tab)
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step4)
	tab.clickText("button", "Next", sl.step4+"-next")

	tab.wantText("Step 5 of 5 — Add-ons", sl.step5)
	tab.settle(800 * time.Millisecond)
	tab.shot(sl.step5)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`all('.overlay-backdrop').length===0`, sl.step5+"-closed", 10*time.Second)
}

// galleryAmberCommitHoverShot is the RES-3 evidence: the amber paper's hover
// wash under the amber COMMIT in the live theme. The pointer parks on the
// Stop commit (hover only — the verb is never clicked) and the computed
// background is read back against --amber-tile, the paper's own fixed wash
// (the red paper's I-2 readback's amber sibling): a hover that leaks the
// theme-flipped --surface-raised — a dark slab under fixed-light paper ink,
// the M2 class — fails the readback instead of shooting a rest-state frame.
// The dialog closes with Cancel; the commit is never touched.
func galleryAmberCommitHoverShot(tab *browserTab, slug string) {
	tab.cardAction("Stop sandbox", "Stop", slug+"-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, slug+"-backdrop", 10*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.hoverModalButton("Stop", "--amber-tile", slug+"-hover-locate")
	tab.settle(800 * time.Millisecond) // the hover background transition finishes before the shot
	tab.shot(slug)
	tab.parkPointer()
	tab.modalClick("Cancel", slug+"-close")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, slug+"-closed", 10*time.Second)
}

// galleryWaitModelOptions gives the live endpoint probe a bounded, lenient
// wait (the gallery shoots whatever landed; it does not fail on a slow probe).
func galleryWaitModelOptions(tab *browserTab) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		v, err := tab.jsErr(`(function(){var o=fieldOptionLabels('Model');return o?o:[];})()`)
		if err == nil {
			if opts, ok := v.([]any); ok && len(opts) == 2 {
				return
			}
		}
		if time.Now().After(deadline) {
			tab.t.Logf("model select never offered the stub models — shooting the current state")
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// galleryModalSpec is one card-opened modal in a walk: card title, the verb
// that opens it, the verb that closes it, the slug stem, and optional draft
// steps that run after the backdrop appears and before the shot.
type galleryModalSpec struct {
	card, verb, closeVerb, slug string
	pre                         func(tab *browserTab)
}

// galleryRunSandboxModals walks the ten sandbox-page modals (open → draft
// steps → shot → Cancel). theme is "" for light, "-dark" for the dark pass.
func galleryRunSandboxModals(tab *browserTab, prefix, theme string) {
	specs := []galleryModalSpec{
		{"Internet access", "Change", "Cancel", prefix + "-modal-internet" + theme, nil},
		{"Internet access", "Change", "Cancel", prefix + "-modal-internet-sites" + theme, gallerySitesStep},
		{"Assistant", "Change", "Cancel", prefix + "-modal-assistant" + theme, nil},
		{"Port forwarding", "Manage", "Cancel", prefix + "-modal-ports" + theme, nil},
		{"Global instructions", "Manage", "Cancel", prefix + "-modal-instructions" + theme, galleryNoticeStep},
		{"Password", "Change", "Cancel", prefix + "-modal-password" + theme, nil},
		{"Reset to clean state", "Reset", "Cancel", prefix + "-modal-reset" + theme, nil},
		{"Reset to clean state", "Restore a backup", "Cancel", prefix + "-modal-restore" + theme, galleryRestoreStep},
		{"Delete sandbox", "Delete", "Cancel", prefix + "-modal-delete" + theme, nil},
		{"Add-ons", "Manage", "Cancel", prefix + "-modal-addons" + theme, nil},
	}
	for _, s := range specs {
		tab.cardAction(s.card, s.verb, s.slug+"-open")
		tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, s.slug+"-backdrop", 10*time.Second)
		if s.pre != nil {
			s.pre(tab)
		}
		tab.settle(1200 * time.Millisecond)
		tab.shot(s.slug)
		tab.modalClick(s.closeVerb, s.slug+"-close")
		tab.waitExpr(`!document.querySelector('.modal-backdrop')`, s.slug+"-closed", 10*time.Second)
	}
}

// galleryRunServerModals walks the five System Settings dialogs (open →
// shot → Close/Cancel). The health modal logs its prerequisite-row count and
// the passphrase modal logs its action labels (audit Minor 4 evidence).
func galleryRunServerModals(tab *browserTab, prefix, theme string) {
	specs := []galleryModalSpec{
		{"Docker images", "Manage", "Close", prefix + "-modal-docker" + theme, nil},
		{"Health & diagnostics", "Details", "Close", prefix + "-modal-health" + theme, func(tab *browserTab) {
			tab.t.Logf("health modal prerequisite rows: %s", tab.jsStr(`all('.modal .detail-row').length`))
		}},
		{"The model", "Change", "Cancel", prefix + "-modal-model" + theme, nil},
		{"Household passphrase", "Change", "Cancel", prefix + "-modal-passphrase" + theme, func(tab *browserTab) {
			tab.t.Logf("passphrase modal actions: %s", tab.jsStr(`Array.from(document.querySelectorAll('.modal .modal-actions button')).map(function(b){return norm(b.textContent);}).join('|')`))
		}},
		// Interim D-1: the gallery fixture seeds no golden, so the card's
		// door says "Build" (the seeded regime's "Rebuild" pin lives in (e)).
		{"System image", "Build", "Cancel", prefix + "-modal-rebuild" + theme, nil},
	}
	for _, s := range specs {
		tab.cardAction(s.card, s.verb, s.slug+"-open")
		tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, s.slug+"-backdrop", 10*time.Second)
		if s.pre != nil {
			s.pre(tab)
		}
		tab.settle(1200 * time.Millisecond)
		tab.shot(s.slug)
		tab.modalClick(s.closeVerb, s.slug+"-close")
		tab.waitExpr(`!document.querySelector('.modal-backdrop')`, s.slug+"-closed", 10*time.Second)
	}
}

// gallerySitesStep mounts the sites editor and adds one chip (draft only —
// the modal is cancelled, never saved).
func gallerySitesStep(tab *browserTab) {
	tab.pickTile("Only these sites")
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');if(!m)return false;return Array.from(m.querySelectorAll('button')).some(function(b){return b.textContent==='+ add site';});})()`, "sites-editor", 5*time.Second)
	tab.setField("Site address", "example.com")
	tab.modalClick("+ add site", "gallery-add-site")
	tab.waitExpr(`all('.modal .chip-item').length===1`, "site-chip", 5*time.Second)
}

// galleryNoticeStep waits for the instructions modal's lazy fixed notice.
func galleryNoticeStep(tab *browserTab) {
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');if(!m)return false;var p=m.querySelector('pre.notice-fixed');if(!p)return false;var t=p.textContent;return t.indexOf('Reading')!==0&&t.indexOf('could not be read')!==0;})()`, "fixed-notice", 15*time.Second)
}

// galleryRestoreStep waits for the seeded backup list and chooses the first
// radio (local draft only — Restore is never clicked).
func galleryRestoreStep(tab *browserTab) {
	tab.waitExpr(`(function(){var m=document.querySelector('.modal');return !!(m&&m.querySelector('.img-row input[type=radio]'));})()`, "restore-list", 15*time.Second)
	tab.call(`(function(){var m=document.querySelector('.modal');var r=m.querySelector('.img-row input[type=radio]');r.click();return 'OK';})()`, "gallery-restore-choose")
}

// galleryAlphaPage enters alpha's running page and waits for its detail.
func galleryAlphaPage(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/s/`+alphaID+`';return 'OK';})()`, "gallery-alpha-page")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='alpha');})()`, "alpha page header", 20*time.Second)
	tab.waitExpr(`!!document.querySelector('a.sb-open')`, "alpha detail loaded", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
}

// galleryRunStopModal captures the amber Stop modal from the running page
// (a stopped box disables Stop honestly) and cancels it.
func galleryRunStopModal(tab *browserTab, slug string) {
	tab.cardAction("Stop sandbox", "Stop", slug+"-open")
	tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, slug+"-backdrop", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
	tab.modalClick("Cancel", slug+"-close")
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, slug+"-closed", 10*time.Second)
}

// galleryDangerHoverWalk is the Task 10 fix-round I-2 evidence: the danger
// dialogs' neutral Cancel HOVER on the FIXED-light paper. The old hover
// inherited the theme-flipped --surface-raised wash, which in dark swallowed
// the fixed paper ink at ~1.01:1 — the button vanished under the pointer.
// The walk opens each danger dialog, parks the REAL pointer on Cancel (CDP
// mouseMoved — genuine :hover state), verifies the computed background is
// the paper's fixed wash (--red-tile, read back from the token itself — a
// dead hover fails instead of shooting a rest-state frame), settles the
// background transition, shoots, parks the pointer away, and closes with
// Cancel. The commit verb is never touched; the dialogs stay GET-only.
func galleryDangerHoverWalk(tab *browserTab, prefix, theme string) {
	for _, d := range []struct{ card, verb, stem string }{
		{"Reset to clean state", "Reset", "reset"},
		{"Delete sandbox", "Delete", "delete"},
	} {
		slug := prefix + "-modal-" + d.stem
		tab.cardAction(d.card, d.verb, slug+"-hover-open")
		tab.waitExpr(`!!document.querySelector('.modal-backdrop')`, slug+"-hover-backdrop", 10*time.Second)
		tab.settle(600 * time.Millisecond)
		tab.hoverModalButton("Cancel", "--red-tile", slug+"-hover-locate")
		tab.settle(800 * time.Millisecond) // the hover background transition finishes before the shot
		tab.shot(slug + "-cancel-hover" + theme)
		tab.parkPointer()
		tab.modalClick("Cancel", slug+"-hover-close")
		tab.waitExpr(`!document.querySelector('.modal-backdrop')`, slug+"-hover-closed", 10*time.Second)
	}
}

func galleryFilesPage(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/s/`+alphaID+`/files';return 'OK';})()`, "gallery-files")
	tab.waitExpr(`all('.file-row').length>=4`, "files listing", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
}

func galleryLogsPage(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/s/`+betaID+`/logs';return 'OK';})()`, "gallery-logs")
	tab.wantText("System startup", "gallery-logs-tab")
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
}

func galleryServerPage(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/server';return 'OK';})()`, "gallery-server")
	tab.wantText("System image", "gallery-server-page")
	tab.settle(1500 * time.Millisecond)
	tab.shot(slug)
}

func galleryMonitoringPage(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/monitoring';return 'OK';})()`, "gallery-monitoring")
	tab.waitExpr(`document.querySelectorAll('.monitor-server svg.chart-svg').length===3`, "gallery-monitoring-charts", 20*time.Second)
	tab.waitExpr(`document.querySelectorAll('section.monitor-sandbox').length===2`, "gallery-monitoring-sandboxes", 20*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
}

func galleryMonitoringUsageModal(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/s/`+alphaID+`';return 'OK';})()`, "gallery-monitoring-usage-alpha")
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='alpha');})()`, "alpha page for usage modal", 20*time.Second)
	tab.cardAction("Usage", "View history", slug+"-open")
	tab.waitExpr(`document.querySelectorAll('.usage-charts svg.chart-svg').length===3`, slug+"-charts", 15*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.querySelector('.modal-backdrop')`, slug+"-closed", 10*time.Second)
}

// galleryServerScrolledShot scrolls the System Settings column to the About
// & updates card so the lower cards are actually captured (the unscrolled
// page shot stops mid-Health at 800px). The page re-renders as its loaders
// land and each render rebuilds the card nodes, so the scroll is retried
// until the loaders have settled and the card holds in view.
func galleryServerScrolledShot(tab *browserTab, slug string) {
	const scrollExpr = `(function(){var c=all('.mgmt .card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='About & updates';});if(!c)return 'NOCARD';c.scrollIntoView({block:'end'});return 'OK';})()`
	const viewExpr = `(function(){var c=all('.mgmt .card').find(function(x){var t=x.querySelector('.card-title');return t&&norm(t.textContent)==='About & updates';});if(!c)return 'NOCARD';var r=c.getBoundingClientRect();return (r.top<window.innerHeight&&r.bottom>0)?'INVIEW':'OUT';})()`
	deadline := time.Now().Add(8 * time.Second)
	inView := "OUT"
	for {
		tab.call(scrollExpr, slug+"-scroll")
		tab.jsAsync(`(function(){return new Promise(function(res){requestAnimationFrame(function(){requestAnimationFrame(function(){res(true);});});});})()`)
		inView = tab.jsStr(viewExpr)
		if inView == "INVIEW" {
			break
		}
		if time.Now().After(deadline) {
			tab.shot("FAILED-" + slug)
			tab.t.Fatalf("About & updates card not in view after scroll retries (%s)", inView)
		}
		time.Sleep(250 * time.Millisecond)
	}
	tab.settle(800 * time.Millisecond)
	tab.shot(slug)
}

// galleryPaletteWalk opens the palette and captures open/filtered/empty.
func galleryPaletteWalk(tab *browserTab, prefix, theme string) {
	tab.call(`jsClick('#command-trigger')`, prefix+"-palette-open")
	tab.waitExpr(`!document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, prefix+"-palette-backdrop", 10*time.Second)
	tab.settle(1200 * time.Millisecond)
	tab.shot(prefix + "-palette" + theme)
	tab.setPaletteQuery("se")
	tab.waitExpr(`all('.palette-option').length===1`, prefix+"-palette-filtered", 5*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.shot(prefix + "-palette-filtered" + theme)
	tab.setPaletteQuery("zzzz")
	tab.waitExpr(`all('.palette-option').length===0`, prefix+"-palette-empty", 5*time.Second)
	tab.settle(600 * time.Millisecond)
	tab.shot(prefix + "-palette-empty" + theme)
	tab.pressKey(kb.Escape)
	tab.waitExpr(`document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, prefix+"-palette-closed", 10*time.Second)
}

// galleryEnterAssistant hashes into alpha's framed assistant route and waits
// for the frame's load event. The caller owns setAgentOrigin (before) and the
// strict-policy return (galleryLeaveAssistant).
func galleryEnterAssistant(tab *browserTab) {
	tab.call(`(function(){location.hash='#/s/`+alphaID+`/assistant';return 'OK';})()`, "gallery-assistant-enter")
	tab.waitExpr(`(function(){var f=document.getElementById('assistant-frame');return !!(f&&f.dataset.loaded==='true');})()`, "assistant frame loaded", 30*time.Second)
	// A clean rest state on entry: focus carried over from the previous page
	// (the settings panel's folded-rail fallback lands on the wordmark) would
	// pin the rail open through the focus-expansion contract.
	galleryBlurSidebarFocus(tab, "assistant-entry")
}

// galleryLeaveAssistant exits to the dashboard, settles strays, and clears
// the agent origin (strict panel-only again).
func galleryLeaveAssistant(tab *browserTab) {
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, "gallery-assistant-exit")
	tab.waitExpr(`location.hash==='#/'`, "dashboard hash after assistant", 20*time.Second)
	tab.settle(2 * time.Second)
	tab.clearAgentOrigin()
	tab.checkAirGap()
}

// galleryDrawerShot opens the navigation from its opener — the fixed LEFT
// assistant sidebar expands on genuine hover (no arrow toggle), the topbar
// toggle opens the phone top-sheet drawer — shoots, and folds/closes it.
func galleryDrawerShot(tab *browserTab, slug, opener string) {
	if opener == "rail" {
		// A genuine boundary crossing: leave the rail first (whatever the
		// pointer's prior position is), let Chrome settle the leave, then
		// rest on the rail so the hover-intent timer fires. A pointer that
		// already sits inside the rail — or one that arrives in the same
		// tick as its own leave — never sees an enter, and the rail stays
		// folded under a shot that claims to show it expanded.
		tab.parkPointerAway()
		tab.settle(150 * time.Millisecond)
		tab.hoverSelector("#sidebar", slug+"-hover")
		tab.waitExpr(`document.getElementById('sidebar').getBoundingClientRect().width >= 259`, slug+"-expanded", 5*time.Second)
	} else {
		tab.call(`jsClick('#sidebar-toggle')`, slug+"-open")
		tab.waitExpr(`getComputedStyle(document.getElementById('sidebar')).visibility === 'visible'`, slug+"-visible", 5*time.Second)
	}
	tab.settle(1500 * time.Millisecond)
	tab.shot(slug)
	if opener == "rail" {
		tab.parkPointerAway()
		// Rest state, honestly: pointer away AND focus off the rail. The rail's
		// keyboard-focus expansion is a real contract, and the settings panel's
		// focus restore deliberately lands on the wordmark while the rail is
		// folded (so focus never strands on <body>) — a programmatic focus there
		// would pin the rail open in a rest-state shot. A real user who moved
		// the pointer away holds no focus in the rail; synthesize that.
		galleryBlurSidebarFocus(tab, slug)
		tab.waitExpr(`document.getElementById('sidebar').getBoundingClientRect().width <= 57`, slug+"-folded", 5*time.Second)
		return
	}
	tab.pressKey(kb.Escape)
	tab.waitExpr(`!document.getElementById('app').classList.contains('drawer-open')`, slug+"-closed", 5*time.Second)
}

// galleryBlurSidebarFocus releases focus from inside the sidebar — the
// synthetic rest-state release galleryDrawerShot and the assistant entry
// need so a stray programmatic focus (the panel's folded-rail fallback) can
// not stand in for a keyboard user parking on the rail.
func galleryBlurSidebarFocus(tab *browserTab, slug string) {
	tab.call(`(function(){var a=document.activeElement;if(a&&a.closest&&a.closest('#sidebar')){a.blur();}return 'OK';})()`, slug+"-blur")
}

// galleryPanelTopShot opens the gear settings panel and shoots its top.
func galleryPanelTopShot(tab *browserTab, slug string) {
	tab.call(gearOpenExpr, slug+"-open")
	tab.waitExpr(`!!document.getElementById('sandbox-settings-panel')`, slug+"-panel", 20*time.Second)
	tab.settle(1500 * time.Millisecond)
	tab.shot(slug)
}

// galleryPanelDangerShot scrolls the panel body to the danger group and
// VERIFIES the scroll landed before capturing (review Minor 2): two real
// requestAnimationFrame paints, then a readback asserting scrollTop>0 AND
// the danger group intersecting the body's viewport — a failure shoots
// FAILED-<slug> and fails loudly instead of silently duplicating the top shot.
func galleryPanelDangerShot(tab *browserTab, slug string) {
	tab.call(`(function(){var b=document.querySelector('#sandbox-settings-panel .sandbox-panel-body');if(!b)return 'NOBODY';b.scrollTop=b.scrollHeight;return 'OK';})()`, slug+"-scroll")
	tab.jsAsync(`(function(){return new Promise(function(res){requestAnimationFrame(function(){requestAnimationFrame(function(){res(true);});});});})()`)
	state := tab.jsStr(`(function(){var b=document.querySelector('#sandbox-settings-panel .sandbox-panel-body');if(!b)return 'NOBODY';var d=b.querySelector('.mgmt-danger');if(!d)return 'NODANGER';var br=b.getBoundingClientRect();var dr=d.getBoundingClientRect();return [String(b.scrollTop>0),String(dr.top<br.bottom&&dr.bottom>br.top)].join('|');})()`)
	tab.t.Logf("panel danger readback %s: %s", slug, state)
	if state != "true|true" {
		tab.shot("FAILED-" + slug)
		tab.t.Fatalf("danger group not scrolled into view before %s (readback %s)", slug, state)
	}
	tab.settle(600 * time.Millisecond)
	tab.shot(slug)
}

func galleryStoppedState(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/s/`+betaID+`/assistant';return 'OK';})()`, slug+"-enter")
	tab.wantText("This sandbox is not running. Start it to open the assistant.", slug)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
}

func galleryMissingState(tab *browserTab, slug string) {
	tab.call(`(function(){location.hash='#/s/no-such-id/assistant';return 'OK';})()`, slug+"-enter")
	tab.wantText("That sandbox was not found.", slug)
	tab.settle(1200 * time.Millisecond)
	tab.shot(slug)
	tab.call(`(function(){location.hash='#/';return 'OK';})()`, slug+"-home")
	tab.waitExpr(`location.hash==='#/'`, slug+"-hash", 10*time.Second)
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

// seedGalleryGolden seeds the wizard-walk fixture's state dir with the
// minimum honest golden state BEFORE the daemon boots (it runs inside
// fixtureOptions.BeforeDaemon). What the daemon actually requires for
// golden.present=true (read from internal/api/state.go + internal/api/
// diagnostics.go -> internal/build.ReadStamp): <stateDir>/vm-image.stamp
// must be READABLE — the present flag flips on a successful read alone; no
// field is required and no image file is consulted. The seed writes exactly
// what that contract names, plus the placeholder the stamp points at:
//
//   - vm-image.stamp (internal/build stamp.go's stampFile) in
//     build.WriteStamp's exact key=value shape, with clearly-seeded gallery
//     values (never a real build's provenance) and a valid RFC3339 built
//     stamp;
//   - vm-golden-image.qcow2 (build.go's goldenImageName) as a text file
//     that SAYS it is a placeholder, so the state dir is self-consistent
//     with the stamp. Nothing ever opens it: the gallery never POSTs a
//     create verb, and no daemon path reads the image file for the present
//     flag (only the build/clean paths and the create runner touch it).
//
// This is file seeding only — no API response is faked, no VM boots.
func seedGalleryGolden(stateDir string) error {
	stamp := strings.Join([]string{
		"base_image=gallery-fixture-seed (no base image downloaded)",
		"opencode=gallery-seed",
		"hermes=gallery-seed",
		"hermes-webui=gallery-seed",
		"built=" + time.Now().UTC().Format(time.RFC3339),
		"builder=go",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(stateDir, "vm-image.stamp"), []byte(stamp), 0600); err != nil {
		return err
	}
	placeholder := "Gallery fixture placeholder — NOT a bootable qcow2 image.\n" +
		"The wizard-walk fixture seeds this name plus vm-image.stamp so GET /api/state\n" +
		"reports golden.present=true and the create gate stays off. No VM is ever\n" +
		"booted from it (the gallery never POSTs a create verb).\n"
	return os.WriteFile(filepath.Join(stateDir, "vm-golden-image.qcow2"), []byte(placeholder), 0600)
}
