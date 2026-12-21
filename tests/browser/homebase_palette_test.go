// homebase_palette_test.go — TestHomebasePalette (Task 4.3): the command
// palette end-to-end plus the phone palette fit, VM-free. ONE stopped
// sandbox (beta) is seeded through the pre-daemon hook — files only, no
// fake process, no golden image, no sandbox verb — so the palette's
// state-dependent actions are real without booting anything: "Open beta"
// is present, "Open assistant for beta" is absent (command.js gates that
// entry on status==="on" && agentWebPort).
//
// Every key below is a REAL CDP keyboard event (tab.pressKey/typeText —
// never a synthetic JS KeyboardEvent): arrows, Enter, Escape and the
// Ctrl+K chord all ride Chrome's real input pipeline, and the modified
// chord provably types no stray character (the search input stays empty).
//
// Sequence:
//
//  1. cold fixture → passphrase → sign in; the topbar trigger carries its
//     verbatim label and the platform-true kbd hint (⌘K / Ctrl K)
//  2. trigger click → the palette: role=dialog aria-modal, focused
//     combobox, the grouped listbox (Navigation/Actions/Sandboxes) with
//     NO assistant entry for the stopped beta; #app goes inert
//  3. real ArrowDown/ArrowUp walk the active option (aria-activedescendant,
//     aria-selected and .is-active move together)
//  4. real typing ("sett") filters to exactly Go to System Settings; real
//     Enter navigates #/server and closes the palette (no JS dialog)
//  5. real Ctrl+K opens from the System Settings page (focus released from
//     any field first; no stray chord text); "zzzz" → the honest "No
//     matches." with the empty status and no active descendant; real Escape
//     closes and restores focus to the trigger; the backdrop click closes too
//  6. the New sandbox action opens the EXISTING create overlay over the
//     current page (one dialog at a time, focus into the wizard); a real
//     Escape closes the wizard; the route never changed and the no-reload
//     sentinel survived
//  7. the beta action navigates to the STOPPED sandbox page: no assistant
//     frame, panel shell, sentinel intact
//  8. the Theme action cycles auto → light through the REAL shared theme
//     mechanism (palette option → app.js cycleTheme), persisting to
//     localStorage and updating the toggle's accessible name
//  9. phone viewport (390×844): the palette fits the viewport, the Esc
//     kbd chip stays visible while the trigger's own kbd collapses, no
//     horizontal overflow, the list scrolls; a real Escape closes
//  10. strict panel-only air-gap + JS-dialog tripwire (this scenario never
//     sets an agent origin), sentinel still present (single page, no
//     reloads)
package browser

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"
)

const palettePass = "household-e2e-palette-pass"

// paletteClosedExpr reports the palette's closed-state contract in one
// string: backdrop hidden | input aria-expanded | #app inert. "closed"
// means the palette left NO chrome or focus barrier behind.
const paletteClosedExpr = `(function(){var bd=document.getElementById('command-palette-backdrop');var i=document.getElementById('command-palette-input');return [bd.hasAttribute('hidden')?'bd-hidden':'bd-visible',i.getAttribute('aria-expanded'),String(document.getElementById('app').hasAttribute('inert'))].join('|');})()`

// paletteActiveExpr reports the active option's identity and the three
// things that must move together: aria-activedescendant on the input,
// aria-selected + .is-active on the option node, and exactly ONE active
// node in the list.
const paletteActiveExpr = `(function(){var i=document.getElementById('command-palette-input');var id=i.getAttribute('aria-activedescendant');var n=id?document.getElementById(id):null;return id+'|'+String(n?n.classList.contains('is-active'):false)+'|'+String(n?n.getAttribute('aria-selected'):null)+'|'+String(all('.palette-option.is-active').length);})()`

// paletteOptionsExpr joins the visible option labels in order.
const paletteOptionsExpr = `all('.palette-option').map(function(o){return norm(o.textContent);}).join('|')`

// blurActiveExpr releases focus from any field (the Ctrl+K shortcut yields
// while the user is typing, so the chord test starts from a released body).
const blurActiveExpr = `(function(){var ae=document.activeElement;if(ae&&ae!==document.body&&typeof ae.blur==='function')ae.blur();return 'OK';})()`

func TestHomebasePalette(t *testing.T) {
	gate(t)

	// The seed runs BEFORE the daemon exec (the registry is loaded once at
	// startup): one STOPPED sandbox, files only — no fake process, so the
	// seed cleanup is a no-op and the fixture teardown owns all removal.
	// Captured in the outer var for the state-API assertion below.
	var seed *fakeSandboxSeed
	fix := startFixtureWithOptions(t, "palette", &modelCfg{}, fixtureOptions{
		BeforeDaemon: func(stateDir string, panelPort int) error {
			s, err := seedStoppedSandbox(t, stateDir, betaID, "beta")
			if err != nil {
				return err
			}
			seed = s
			return nil
		},
	})
	defer fix.teardown()
	defer seed.cleanup()

	// Bootstrap the passphrase and the Go-side polling session FIRST (the
	// state API is behind the session cookie); the browser keeps its own.
	fix.bootstrapPassphrase(t, palettePass)
	fix.clientSignIn(t)
	betaRow := fix.waitSandboxStatus(t, "beta", "off", 30*time.Second)
	if betaRow.AgentWebPort != seed.Beta.Ports.AgentWeb {
		t.Fatalf("state API agentWebPort for beta = %d, want the seeded %d", betaRow.AgentWebPort, seed.Beta.Ports.AgentWeb)
	}

	alloc, cancelAlloc := chromeAllocator(t)
	defer cancelAlloc()
	tab := openTab(t, alloc, fix.panelHost())
	defer tab.cancelTab()

	// ------------------------------ step 1 --------------------------------
	// Sign in through the panel's own form; the dashboard shows the seeded
	// stopped card before any palette action depends on it.
	tab.navigate(fix.baseURL + "/")
	tab.signInUI(palettePass)
	tab.waitForShellAuthed("true")
	tab.wantText("Your sandboxes", "p-dashboard-header")
	tab.waitExpr(`(function(){var l=all('a.dash-name').find(function(a){return norm(a.textContent).indexOf('beta')===0;});if(!l)return false;var c=l.closest('section.card');var m=c&&c.querySelector('.dash-meta');return !!(m&&norm(m.textContent)==='Stopped');})()`, "beta stopped card", 20*time.Second)
	tab.shot("p00-dashboard")

	// The no-reload sentinel: every palette action below is hash nav — a
	// reload would wipe it.
	tab.call(`(function(){window.__homebaseNoReload=`+q(noReloadSentinel)+`;return 'OK';})()`, "p-sentinel")

	// The trigger: present, visible on desktop, verbatim label, and the
	// platform-true kbd hint (shell.js rewrites ⌘K → Ctrl K off macOS —
	// the expected value is derived from the page's own navigator, never
	// hardcoded to this host).
	wantKbd := tab.jsStr(`/Mac|iP(hone|ad|od)/.test(navigator.platform||navigator.userAgent)?'\u2318K':'Ctrl K'`)
	trig := tab.jsStr(`(function(){var t=document.getElementById('command-trigger');if(!t)return 'NOTRIGGER';var s=getComputedStyle(t);if(s.display==='none')return 'DISPLAY-NONE';if(s.visibility==='hidden')return 'VIS-HIDDEN';if(t.getClientRects().length===0)return 'NO-RECTS';var l=t.querySelector('.command-trigger-label');var k=t.querySelector('.command-kbd');return (l?norm(l.textContent):'NOLABEL')+'|'+(k?norm(k.textContent):'NOKBD')+'|'+String(t.getAttribute('aria-label'));})()`)
	if want := "Search or jump to…|" + wantKbd + "|Search or jump to"; trig != want {
		t.Fatalf("command trigger = %q, want %q", trig, want)
	}

	// ------------------------------ step 2 --------------------------------
	// The trigger opens the palette: backdrop visible, the dialog carries
	// role/aria-modal/label, the combobox input holds focus and is
	// expanded, the list is a listbox, and #app goes inert behind it.
	tab.call(`jsClick('#command-trigger')`, "p-open")
	if got := tab.jsStr(`String(!document.getElementById('command-palette-backdrop').hasAttribute('hidden'))`); got != "true" {
		t.Fatalf("palette backdrop not visible after the trigger click (%s)", got)
	}
	if got := tab.jsStr(`(function(){var d=document.getElementById('command-palette');if(!d)return 'NODIALOG';return d.getAttribute('role')+'|'+d.getAttribute('aria-modal')+'|'+d.getAttribute('aria-label');})()`); got != "dialog|true|Command palette" {
		t.Fatalf("palette dialog attrs = %q, want dialog|true|Command palette", got)
	}
	if got := tab.jsStr(`String(document.activeElement===document.getElementById('command-palette-input'))`); got != "true" {
		t.Fatal("the palette input did not take focus on open")
	}
	if got := tab.jsStr(`(function(){var i=document.getElementById('command-palette-input');return i.getAttribute('role')+'|'+i.getAttribute('aria-expanded')+'|'+i.placeholder;})()`); got != "combobox|true|Search or jump to…" {
		t.Fatalf("palette input role/aria-expanded/placeholder = %q, want combobox|true|Search or jump to…", got)
	}
	if got := tab.jsStr(`String(document.getElementById('command-palette-list').getAttribute('role'))`); got != "listbox" {
		t.Fatalf("palette list role = %q, want listbox", got)
	}
	if got := tab.jsStr(`String(document.getElementById('app').hasAttribute('inert'))`); got != "true" {
		t.Fatal("#app is not inert while the palette is open (the focus barrier leaked)")
	}
	// The grouped action list, verbatim and in order; the STOPPED beta has
	// NO assistant entry (the buildActions truth gate).
	if got := tab.jsStr(paletteOptionsExpr); got != "Go to Sandboxes|Go to Monitoring|Go to System Settings|New sandbox|Theme: auto|Open beta" {
		t.Fatalf("palette options = %q, want the full grouped list with Open beta and no assistant entry", got)
	}
	if got := tab.jsStr(`String(document.getElementById('command-palette').textContent.indexOf('Open assistant for beta')>=0)`); got != "false" {
		t.Fatal("the stopped beta offered an Open assistant palette entry")
	}
	tab.settle(2 * time.Second)
	tab.shot("p01-palette-open")

	// ------------------------------ step 3 --------------------------------
	// The real arrow keys walk the active option: option-0 → option-1 →
	// option-0, with aria-activedescendant, aria-selected and .is-active
	// moving together (exactly one active node at all times).
	if got := tab.jsStr(paletteActiveExpr); got != "command-palette-option-0|true|true|1" {
		t.Fatalf("initial active option = %q, want option-0 active", got)
	}
	tab.pressKey(kb.ArrowDown)
	if got := tab.jsStr(paletteActiveExpr); got != "command-palette-option-1|true|true|1" {
		t.Fatalf("after ArrowDown = %q, want option-1 active", got)
	}
	tab.pressKey(kb.ArrowUp)
	if got := tab.jsStr(paletteActiveExpr); got != "command-palette-option-0|true|true|1" {
		t.Fatalf("after ArrowUp = %q, want option-0 active again", got)
	}

	// ------------------------------ step 4 --------------------------------
	// Real typing filters the list (the input holds focus from open); the
	// single match becomes the active option.
	tab.typeText("sett")
	if got := tab.jsStr(`document.getElementById('command-palette-input').value`); got != "sett" {
		t.Fatalf("palette input value after typing = %q, want sett", got)
	}
	if got := tab.jsStr(paletteOptionsExpr); got != "Go to System Settings" {
		t.Fatalf("filtered options = %q, want exactly Go to System Settings", got)
	}
	if got := tab.jsStr(paletteActiveExpr); got != "command-palette-option-0|true|true|1" {
		t.Fatalf("active option after filtering = %q, want option-0 (= Go to System Settings)", got)
	}
	// Real Enter executes it: the palette closes and the route lands on
	// System Settings — no JS dialog, sentinel intact. (pressKey's
	// keyDown/keyUp pair is deliberate: the Enter char event would activate
	// the #command-trigger that closePalette just focused and REOPEN the
	// palette — a harness artifact a real browser never produces.)
	tab.pressKey(kb.Enter)
	tab.waitExpr(`location.hash === '#/server'`, "settings hash", 20*time.Second)
	tab.wantTextTimeout("System image", "p-server-page", 30*time.Second)
	if got := tab.jsStr(`norm(document.querySelector('.srv-title') ? document.querySelector('.srv-title').textContent : '')`); got != "System Settings" {
		t.Fatalf("landed page h1 = %q, want System Settings", got)
	}
	if got := tab.jsStr(paletteClosedExpr); got != "bd-hidden|false|false" {
		t.Fatalf("palette after Enter = %q, want bd-hidden|false|false", got)
	}
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost after the Enter navigation (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.shot("p02-palette-settings")

	// ------------------------------ step 5 --------------------------------
	// The REAL Ctrl+K shortcut opens the palette from anywhere on an
	// authenticated page. Focus is released from any field first (the
	// shortcut yields while typing), and the modified chord must NOT type
	// a stray "k" into the freshly focused search.
	tab.js(blurActiveExpr)
	tab.pressKey("k", "ctrl")
	tab.waitExpr(`!document.getElementById('command-palette-backdrop').hasAttribute('hidden')`, "palette open via Ctrl+K", 10*time.Second)
	if got := tab.jsStr(`document.getElementById('command-palette-input').value`); got != "" {
		t.Fatalf("the Ctrl+K chord typed %q into the palette input (want empty — a modified chord never inserts text)", got)
	}
	if got := tab.jsStr(`String(document.activeElement===document.getElementById('command-palette-input'))`); got != "true" {
		t.Fatal("the palette input did not take focus on the Ctrl+K open")
	}
	// The honest empty state for a query nothing matches: the status line,
	// zero options, NO active descendant, still expanded.
	tab.typeText("zzzz")
	if n := tab.jsStr(`String(all('.palette-option').length)`); n != "0" {
		t.Fatalf("options after zzzz = %s, want 0", n)
	}
	if got := tab.jsStr(`(function(){var e=document.querySelector('.palette-empty');if(!e)return 'NOEMPTY';var i=document.getElementById('command-palette-input');return norm(e.textContent)+'|'+String(e.getAttribute('role'))+'|'+String(i.hasAttribute('aria-activedescendant'))+'|'+i.getAttribute('aria-expanded');})()`); got != "No matches.|status|false|true" {
		t.Fatalf("empty state = %q, want No matches.|status|false|true", got)
	}
	tab.settle(2 * time.Second)
	tab.shot("p03-palette-empty")
	// A REAL Escape closes the palette and restores focus to the trigger
	// (closePalette prefers the visible trigger over the stale opener).
	tab.pressKey(kb.Escape)
	if got := tab.jsStr(paletteClosedExpr); got != "bd-hidden|false|false" {
		t.Fatalf("palette after Escape = %q, want bd-hidden|false|false", got)
	}
	if got := tab.jsStr(`document.activeElement ? document.activeElement.id : 'NONE'`); got != "command-trigger" {
		t.Fatalf("focus after Escape = %q, want command-trigger (focus restored)", got)
	}
	tab.shot("p03b-palette-escape-focus")
	// The backdrop click closes too — and only a click on the backdrop
	// itself (the dialog swallows its own clicks).
	tab.call(`jsClick('#command-trigger')`, "p-reopen-backdrop")
	tab.call(`(function(){var bd=document.getElementById('command-palette-backdrop');if(!bd)return 'NOBACKDROP';if(bd.hasAttribute('hidden'))return 'HIDDEN';bd.click();return 'OK';})()`, "p-backdrop-close")
	if got := tab.jsStr(paletteClosedExpr); got != "bd-hidden|false|false" {
		t.Fatalf("palette after the backdrop click = %q, want bd-hidden|false|false", got)
	}

	// ------------------------------ step 6 --------------------------------
	// The create action: the palette closes, the EXISTING create overlay
	// opens over the current page (one dialog at a time), focus moves into
	// the wizard, and a real Escape closes it — the route never changed.
	hashBefore := tab.jsStr(`location.hash`)
	if hashBefore != "#/server" {
		t.Fatalf("hash before the create action = %q, want #/server", hashBefore)
	}
	tab.call(`jsClick('#command-trigger')`, "p-open-create")
	tab.typeText("new")
	if got := tab.jsStr(paletteOptionsExpr); got != "New sandbox" {
		t.Fatalf("options after typing new = %q, want exactly New sandbox", got)
	}
	tab.pressKey(kb.Enter)
	tab.wantTextTimeout("Step 1 of 5 — Name", "p-create-overlay", 20*time.Second)
	if got := tab.jsStr(paletteClosedExpr); got != "bd-hidden|false|false" {
		t.Fatalf("palette after the create action = %q, want it closed before the wizard opens", got)
	}
	if got := tab.jsStr(`String(document.querySelector('.overlay-backdrop').contains(document.activeElement))`); got != "true" {
		t.Fatal("the create overlay did not move focus into the wizard")
	}
	// A real Escape closes the wizard; the route is untouched and the
	// sentinel survived (no reload anywhere in this action).
	tab.pressKey(kb.Escape)
	tab.waitExpr(`all('.overlay-backdrop').length===0`, "create overlay closed", 10*time.Second)
	if got := tab.jsStr(`location.hash`); got != hashBefore {
		t.Fatalf("hash after the wizard Escape = %q, want it unchanged (%q)", got, hashBefore)
	}
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost in the create action (%q)", got)
	}

	// ------------------------------ step 7 --------------------------------
	// Back to the dashboard, then the beta action: the STOPPED sandbox's
	// page — no assistant frame, panel shell, sentinel intact.
	tab.clickText(`a.nav-link[href="#/"]`, "Sandboxes", "p-nav-home")
	tab.wantTextTimeout("Your sandboxes", "p-dashboard-back", 30*time.Second)
	tab.call(`jsClick('#command-trigger')`, "p-open-beta")
	tab.typeText("beta")
	if got := tab.jsStr(paletteOptionsExpr); got != "Open beta" {
		t.Fatalf("options after typing beta = %q, want exactly Open beta", got)
	}
	tab.pressKey(kb.Enter)
	tab.waitExpr(`location.hash === '#/s/`+betaID+`'`, "beta sandbox hash", 20*time.Second)
	tab.waitExpr(`(function(){var n=document.querySelector('.sb-name');return !!(n&&norm(n.textContent)==='beta');})()`, "beta page header", 30*time.Second)
	if got := tab.jsStr(`(function(){var s=document.querySelector('.sb-status');return s?norm(s.textContent):'NOSTATUS';})()`); got != "Stopped" {
		t.Fatalf("beta page status = %q, want Stopped", got)
	}
	if got := tab.jsStr(paletteClosedExpr); got != "bd-hidden|false|false" {
		t.Fatalf("palette after the beta action = %q, want closed", got)
	}
	if got := tab.jsStr(`String(document.getElementById('assistant-frame')===null)`); got != "true" {
		t.Fatal("the beta palette action mounted an assistant frame")
	}
	if got := tab.jsStr(`String(document.getElementById('app').getAttribute('data-shell'))`); got != "panel" {
		t.Fatalf("data-shell on the stopped sandbox page = %q, want panel", got)
	}
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost in the beta action (%q)", got)
	}
	tab.settle(2 * time.Second)
	tab.shot("p03c-beta-sandbox-page")
	tab.clickText(`a.nav-link[href="#/"]`, "Sandboxes", "p-nav-home-2")
	tab.wantTextTimeout("Your sandboxes", "p-dashboard-back-2", 30*time.Second)

	// ------------------------------ step 8 --------------------------------
	// The theme action rides the REAL shared cycle (palette option →
	// app.js cycleTheme → persistTheme/applyTheme): auto → light, persisted
	// under asb-theme, and the toggle's accessible name follows. Nothing
	// here reimplements or calls the theme logic directly — the palette
	// option click IS the mechanism.
	if got := tab.jsStr(`document.documentElement.getAttribute('data-theme') || 'auto'`); got != "auto" {
		t.Fatalf("theme before the action = %q, want auto (nothing cycled it in this scenario)", got)
	}
	if got := tab.jsStr(`document.getElementById('theme-toggle').getAttribute('aria-label')`); !strings.Contains(got, "Theme: auto") {
		t.Fatalf("toggle aria-label before the action = %q, want it to announce auto", got)
	}
	tab.call(`jsClick('#command-trigger')`, "p-open-theme")
	tab.call(`(function(){var o=matchEl(all('.palette-option'),'Theme: auto',false);if(!o)return 'NOOPTION';o.click();return 'OK';})()`, "p-theme-click")
	tab.waitExpr(`document.documentElement.getAttribute('data-theme')==='light'`, "theme light", 10*time.Second)
	if got := tab.jsStr(`localStorage.getItem('asb-theme') || ''`); got != "light" {
		t.Fatalf("localStorage asb-theme after the palette action = %q, want light", got)
	}
	if got := tab.jsStr(`document.getElementById('theme-toggle').getAttribute('aria-label')`); !strings.Contains(got, "Theme: light") {
		t.Fatalf("toggle aria-label after the action = %q, want it to announce light", got)
	}
	if got := tab.jsStr(paletteClosedExpr); got != "bd-hidden|false|false" {
		t.Fatalf("palette after the theme action = %q, want closed", got)
	}
	tab.settle(2 * time.Second)
	tab.shot("p04-palette-theme")

	// ------------------------------ step 9 --------------------------------
	// Phone fit (Tasks 3.4/3.5): the palette fits the 390px viewport, the
	// Esc kbd chip stays visible (the hide rule is scoped to the trigger),
	// the trigger's own kbd collapses, nothing overflows horizontally, and
	// the list can scroll. A real Escape closes it; the viewport returns.
	tab.setViewport(390, 844)
	tab.waitExpr(`getComputedStyle(document.getElementById('command-trigger')).display !== 'none'`, "phone trigger visible", 10*time.Second)
	tab.call(`jsClick('#command-trigger')`, "p-phone-open")
	fit := tab.jsStr(`(function(){var d=document.getElementById('command-palette');var r=d.getBoundingClientRect();return [String(Math.round(r.left)),String(Math.round(r.top)),String(Math.round(r.right)),String(Math.round(r.bottom)),String(window.innerWidth),String(window.innerHeight)].join('|');})()`)
	fitFields := strings.Split(fit, "|")
	if len(fitFields) != 6 {
		t.Fatalf("unexpected palette fit shape: %q", fit)
	}
	left, _ := strconv.Atoi(fitFields[0])
	top, _ := strconv.Atoi(fitFields[1])
	right, _ := strconv.Atoi(fitFields[2])
	bottom, _ := strconv.Atoi(fitFields[3])
	innerW, _ := strconv.Atoi(fitFields[4])
	innerH, _ := strconv.Atoi(fitFields[5])
	if left < 0 || top < 0 || right > innerW+1 || bottom > innerH+1 {
		t.Fatalf("palette dialog rect (left %d, top %d)-(right %d, bottom %d) does not fit the %dx%d viewport", left, top, right, bottom, innerW, innerH)
	}
	// The palette's own Esc chip (scoped rule keeps it visible on phones).
	if got := tab.jsStr(`(function(){var k=document.querySelector('.palette-search .command-kbd');if(!k)return 'NOESC';var s=getComputedStyle(k);if(s.display==='none')return 'DISPLAY-NONE';if(s.visibility==='hidden')return 'VIS-HIDDEN';if(k.getClientRects().length===0)return 'NO-RECTS';return norm(k.textContent);})()`); got != "Esc" {
		t.Fatalf("phone palette Esc chip = %q, want a visible Esc", got)
	}
	// The trigger's own kbd collapses with the label (phone rule).
	if got := tab.jsStr(`(function(){var k=document.querySelector('.command-trigger .command-kbd');if(!k)return 'NOTRIGKBD';return getComputedStyle(k).display;})()`); got != "none" {
		t.Fatalf("phone trigger kbd display = %q, want none (the trigger collapses)", got)
	}
	if over := tab.jsStr(`String(document.documentElement.scrollWidth - document.documentElement.clientWidth)`); over != "0" {
		t.Fatalf("phone viewport overflows horizontally by %s px with the palette open", over)
	}
	if got := tab.jsStr(`getComputedStyle(document.getElementById('command-palette-list')).overflowY`); got != "auto" {
		t.Fatalf("palette list overflow-y = %q, want auto (the list scrolls)", got)
	}
	tab.settle(2 * time.Second)
	// Coverage I-1: the 44px phone touch floor — the palette options and the
	// trigger meet the same floor as the rest of the phone UI. Measured
	// after the entrance animation settles (mid-scale the dialog reads ~2%
	// short of its rest size).
	if got := tab.jsStr(`(function(){var bad=[];var t=document.getElementById('command-trigger');var tr=t.getBoundingClientRect();if(tr.width<44-0.5||tr.height<44-0.5)bad.push('trigger:'+Math.round(tr.width)+'x'+Math.round(tr.height));Array.from(document.querySelectorAll('.palette-option')).forEach(function(o){var r=o.getBoundingClientRect();if(r.height<44-0.5)bad.push('option:'+Math.round(r.height));});return bad.length?bad.join(','):'OK';})()`); got != "OK" {
		t.Fatalf("phone palette touch targets below 44px: %s (coverage I-1)", got)
	}
	tab.shot("p05-phone-palette")
	tab.pressKey(kb.Escape)
	if got := tab.jsStr(paletteClosedExpr); got != "bd-hidden|false|false" {
		t.Fatalf("phone palette after Escape = %q, want closed", got)
	}
	tab.setViewport(1280, 800)

	// ------------------------------ step 10 -------------------------------
	// The sentinel survived the whole walk (single-page, no reloads), and
	// the STRICT panel-only air-gap + dialog tripwire held throughout —
	// this scenario never sets an agent origin.
	if got := tab.jsStr(`window.__homebaseNoReload || ''`); got != noReloadSentinel {
		t.Fatalf("no-reload sentinel lost at the end of the walk (%q)", got)
	}
	tab.checkAirGap()
	tab.checkNoDialogs()
	tab.shot("p06-final")
}
