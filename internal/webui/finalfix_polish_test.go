package webui

// finalfix_polish_test.go — pins for the Final Review B fix rounds
// (.superpowers/sdd/2026-12-20-homebase-sandbox-nav-dock/final-review-b.md).
// The majors commit (M1 chip wrap) lands here; the minors commit extends
// this file with m1–m12. Rules honoured like every polish round: token ramp
// only (no new color tokens, no raw hex in any new/changed block — the sweep
// maps below are the round's inventory), pins in lockstep with the browser
// contract, existing tests never weakened.

import (
	"strings"
	"testing"
)

// TestFinalReviewM1ChipWrap pins the phone state-chip fix (final-review M1,
// shot 91-m06): the System Settings "Not built" chip rendered as a broken
// two-line oval on a 390px card because .state-chip could shrink and split
// its word while .card-title-row refused to wrap. The chip now keeps its
// measured width and whole word (flex:none + white-space:nowrap) and the
// title row wraps, so a narrow card drops the WHOLE chip below the title.
// Mutation-confirmed: removing either declaration fails this pin.
func TestFinalReviewM1ChipWrap(t *testing.T) {
	css := mustReadCSS(t)

	chip := cssBlock(t, css, ".state-chip {")
	if !strings.Contains(chip, "flex: none") {
		t.Errorf(".state-chip lost flex: none — the chip shrinks on a narrow card and the text inside it splits (final-review M1)")
	}
	if !strings.Contains(chip, "white-space: nowrap") {
		t.Errorf(".state-chip lost white-space: nowrap — the chip's word wraps to two lines instead of dropping whole (final-review M1)")
	}

	row := cssBlock(t, css, ".card-title-row {")
	if !strings.Contains(row, "flex-wrap: wrap") {
		t.Errorf(".card-title-row lost flex-wrap: wrap — a squeezed title row splits the chip instead of wrapping it whole below the title (final-review M1)")
	}

	// The round's inventory: no raw hex in the blocks M1 changed (the token
	// ramp is the only palette).
	for name, block := range map[string]string{
		".state-chip":     chip,
		".card-title-row": row,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the M1 fix stays on the token ramp", name)
		}
	}
}

// TestFinalReviewM1FirstRunSavePrimary pins the first-run hierarchy fix
// (final-review m1, shots 03-c02 vs 34-d23): the model section's Save is the
// section's filled CTA (the same verb in the model dialog is filled), and
// Test connection stays the outline probe — one filled verb per section, the
// pinned copy and ids untouched.
func TestFinalReviewM1FirstRunSavePrimary(t *testing.T) {
	fr := readWebFile(t, "js/views/first-run.js")
	if !strings.Contains(fr, `el("button", "btn btn-primary", "Save")`) {
		t.Errorf("first-run.js Save is not the filled primary — the model section's commit verb must match the model dialog's Save (final-review m1)")
	}
	if !strings.Contains(fr, `el("button", "btn btn-outline", "Test connection")`) {
		t.Errorf("first-run.js Test connection lost its outline treatment — the probe stays secondary to Save (final-review m1)")
	}
}

// TestFinalReviewM2WizardCreateGate pins the create gate (final-review m2,
// as amended by interim MIN-3): with no system image the wizard says so AT
// STEP 1 (blocking notice + System Settings link), the footer verb stays
// disabled on EVERY step (the gate blocks the walk, not only the final
// Create), and the gate blocks ONLY on a known-absent image (an unreadable
// state never blocks a create that might succeed). The nav CTAs OUTSIDE the
// wizard stay functional.
func TestFinalReviewM2WizardCreateGate(t *testing.T) {
	wiz := readWebFile(t, "js/views/wizard.js")

	// The gate reads the live state and blocks only on a KNOWN-absent image.
	if !strings.Contains(wiz, "function goldenMissing() {") {
		t.Fatalf("wizard.js has no goldenMissing() helper — the create gate would silently disappear (final-review m2)")
	}
	gm := jsSlice(t, wiz, "function goldenMissing() {", "\n  }")
	if !strings.Contains(gm, "ctx.state && ctx.state.golden") || !strings.Contains(gm, "golden.present === false") {
		t.Errorf("goldenMissing() does not read ctx.state.golden.present === false — an unreadable state must never block a create that might succeed (final-review m2)")
	}

	// The notice: a .wiz-gate box with the System Settings link.
	if !strings.Contains(wiz, "function goldenGateNotice() {") {
		t.Fatalf("wizard.js has no goldenGateNotice() helper — the step-1 blocking notice is gone (final-review m2)")
	}
	notice := jsSlice(t, wiz, "function goldenGateNotice() {", "\n  }")
	for _, want := range []string{`el("p", "wiz-gate")`, `link.href = "#/server"`, `"System Settings"`} {
		if !strings.Contains(notice, want) {
			t.Errorf("goldenGateNotice() lost %q — the blocking notice must carry the System Settings link (final-review m2)", want)
		}
	}

	// Step 1 carries the notice BEFORE the name field's own note, and step 5
	// carries it above the disabled Create verb.
	name := jsSlice(t, wiz, "function stepName(nextButton) {", "/* ------------------------ step 2")
	iGate := strings.Index(name, "if (goldenMissing()) panel.appendChild(goldenGateNotice());")
	iNote := strings.Index(name, "Letters, digits, spaces or hyphens.")
	if iGate < 0 {
		t.Errorf("stepName does not mount the create gate notice — the operator walks five steps to meet the refusal (final-review m2)")
	} else if iNote >= 0 && iGate > iNote {
		t.Errorf("stepName mounts the gate notice after the name note — the blocking notice leads the step (final-review m2)")
	}
	addons := jsSlice(t, wiz, "function stepAddons() {", "function imagePicker() {")
	if !strings.Contains(addons, "if (goldenMissing()) panel.appendChild(goldenGateNotice());") {
		t.Errorf("stepAddons does not carry the gate notice next to the Create verb (final-review m2)")
	}

	// The footer verb stays disabled while the image is absent — on EVERY
	// step (interim MIN-3: the gate blocks the walk, not only the final
	// CTA), so the wizard never offers a verb the server would refuse.
	nav := jsSlice(t, wiz, "function renderStep() {", "/* ------------------------------ create")
	if !strings.Contains(nav, "if (goldenMissing()) {") || !strings.Contains(nav, "next.disabled = true;") {
		t.Errorf("renderStep does not disable the footer verb while the system image is absent — a live-with-guaranteed-refusal walk is the m2/MIN-3 defect (final-review m2 + interim MIN-3)")
	}
	if strings.Contains(nav, "step === 4 && goldenMissing()") {
		t.Errorf("renderStep gates the disable on step === 4 only — interim MIN-3 blocks the WALK at step 1 too, not just the final Create")
	}
	// The step title sentence and the one-filled-primary contract survive.
	if !strings.Contains(wiz, `"Step " + (step + 1) + " of 5 \u2014 " + TITLES[step]`) {
		t.Errorf("wizard.js lost the pinned step-title sentence")
	}
	if n := strings.Count(nav, "btn-primary"); n != 1 {
		t.Errorf("renderStep builds %d btn-primary buttons, want exactly 1 — the gate must not add a second filled verb", n)
	}

	// The notice's CSS: the danger token (the wizard's refusal register), no
	// raw hex, and NOT the .error-line class (the step's own refusal line has
	// its separate mark/clear coupling the browser pin reads).
	css := mustReadCSS(t)
	gate := cssBlock(t, css, ".wiz-gate {")
	if !strings.Contains(gate, "var(--danger)") {
		t.Errorf(".wiz-gate does not use var(--danger) — the blocking notice must read in the wizard's refusal register on both ramps")
	}
	if strings.Contains(gate, "#") {
		t.Errorf(".wiz-gate uses a raw hex color — the gate stays on the token ramp")
	}
}

// TestFinalReviewM3HonestDigest pins the sidebar digest fix (final-review
// m3, shots 04-c03/05-c04): "ready" is claimed only once the system image
// exists (filled dot); until then the digest says "setting up" with a hollow
// one. The count stays honest either way.
func TestFinalReviewM3HonestDigest(t *testing.T) {
	shell := readWebFile(t, "js/shell.js")
	set := jsSlice(t, shell, "export function setStatus(state) {", "\n}")
	if !strings.Contains(set, "state.golden && state.golden.present") {
		t.Errorf("setStatus does not read the golden state — the digest would keep claiming \"ready\" on an unconfigured server (final-review m3)")
	}
	if !strings.Contains(set, `golden ? " ready " : " setting up "`) {
		t.Errorf("setStatus lost the honest ready/setting-up wording (final-review m3)")
	}
	if !strings.Contains(set, `golden ? "is-live" : "is-stopped"`) {
		t.Errorf("setStatus does not gate the dot on the golden state — a filled dot beside \"setting up\" contradicts itself (final-review m3)")
	}
}

// TestFinalReviewM4ProbeGated pins the model-card probe fix (final-review
// m4, shot 05-c04): with NO endpoint configured the card must not print
// "The endpoint is not answering." (it implies a failed probe of a
// configured endpoint). The probe line exists only once an endpoint is set;
// the verdict sentence itself stays for the set case.
func TestFinalReviewM4ProbeGated(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")
	sec := jsSlice(t, srv, "function modelCard() {", "\n  function dockerCard() {")
	// The probe line must be built AND appended INSIDE the set-gate block
	// (the slice runs to the block's own closing brace — an append moved out
	// of the block fails here, not just on index order).
	gate := jsSlice(t, sec, "if (set) {", "\n    }")
	if !strings.Contains(gate, "const probeLine = statusLine();") || !strings.Contains(gate, "extra.appendChild(probeLine);") {
		t.Errorf("modelCard does not gate the probe line on a configured endpoint — \"The endpoint is not answering.\" rendered beside \"No model endpoint set yet.\" (final-review m4)")
	}
	if !strings.Contains(sec, "The endpoint is not answering.") {
		t.Errorf("modelCard lost the probe verdict sentence — the set case still needs it")
	}
}

// TestFinalReviewM5CardRowAlignment pins the Web-browse icon fix
// (final-review m5): a card whose body carries the service rows top-aligns
// its 40px icon with the title row instead of centering it against the whole
// (taller) card.
func TestFinalReviewM5CardRowAlignment(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")
	if !strings.Contains(srv, `card.classList.add("mgmt-card-rows")`) || !strings.Contains(srv, `extra.querySelector(".detail-row")`) {
		t.Errorf("server.js mgmtCard does not mark service-row cards for top alignment — the icon floats beside the service rows (final-review m5)")
	}
	css := mustReadCSS(t)
	rows := cssBlock(t, css, ".mgmt-card-rows {")
	if !strings.Contains(rows, "align-items: flex-start") {
		t.Errorf(".mgmt-card-rows does not top-align — the icon tile stays centered against the tall body")
	}
	if strings.Contains(rows, "#") {
		t.Errorf(".mgmt-card-rows uses a raw hex color — the alignment fix stays on the token ramp")
	}
}

// TestFinalReviewM6QuietCaption pins the logs caption fix (final-review m6,
// shots 29/69/93): the raw server name stays a fact but renders as quiet
// caption text in the tab's household label ("Source: System startup") — the
// bordered mono pill read as a second, clickable tab under the active one.
// (The CSS half is pinned in
// TestTask11CSSPolish in lockstep; the copy half lives here.)
func TestFinalReviewM6QuietCaption(t *testing.T) {
	logs := readWebFile(t, "js/views/logs.js")
	if !strings.Contains(logs, `el("div", "log-caption", "Source: " + logLabel(shown.name))`) {
		t.Errorf("logs.js caption lost the \"Source: \" quiet-caption form — the raw name must stay a labeled fact, not a tab-shaped pill (final-review m6)")
	}
}

// TestFinalReviewM7PlainGlosses pins the secondary-surface glosses
// (final-review m7): the plain sentences ride ALONGSIDE the exact facts —
// the pinned health verdict ("All good — …") and the pinned advice sentence
// stay verbatim; the glosses are adjacent copy, never rewrites.
func TestFinalReviewM7PlainGlosses(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")
	for _, want := range []string{
		"KVM is hardware virtualization",      // health card: beside the verdict line
		"the same power as the server itself", // Docker manage: beside root-equivalent
		"everything inside the sandbox",       // Rebuild: beside "VM working state"
		"/dev/kvm is hardware virtualization", // health Details: beside the identifier cloud
	} {
		if !strings.Contains(srv, want) {
			t.Errorf("server.js lost the plain gloss %q — the secondary surfaces keep their jargon unglossed (final-review m7)", want)
		}
	}
	// The pinned sentences survive verbatim (the browser suite asserts them).
	for _, want := range []string{
		`All good \u2014 `,
		"Only the Docker add-on needs Docker",
		"root-equivalent",
		"in-VM homes",
	} {
		if !strings.Contains(srv, want) {
			t.Errorf("server.js lost the pinned fact %q — glosses are ADJACENT copy, never a rewrite of the pinned sentence (final-review m7)", want)
		}
	}
	// The health gloss is adjacent, not inside the verdict: it rides the
	// card's extra AFTER the verdict line is built.
	health := jsSlice(t, srv, "function healthCard() {", "function aboutCard() {")
	iVerdict := strings.Index(health, `"All good \u2014 "`)
	iGloss := strings.Index(health, "KVM is hardware virtualization")
	if iVerdict < 0 || iGloss < 0 || iGloss < iVerdict {
		t.Errorf("healthCard's KVM gloss must ride as ADJACENT copy after the verdict line — the pinned sentence stays verbatim (final-review m7)")
	}
}

// TestFinalReviewM8DisabledTreatment pins the disabled-button fix
// (final-review m8, shots 31-d22b/71-k14): the blanket opacity-.5 over the
// accent fill measured ~2.18:1. Disabled buttons now wear muted ink on the
// neutral chip wash (contrast-pinned in color_contract_test), never a
// half-stamped fill.
func TestFinalReviewM8DisabledTreatment(t *testing.T) {
	css := mustReadCSS(t)
	dis := cssBlock(t, css, ".btn:disabled {")
	if strings.Contains(dis, "opacity") {
		t.Errorf(".btn:disabled still carries an opacity stamp — the disabled label must stay readable (final-review m8)")
	}
	prim := cssBlock(t, css, ".btn-primary:disabled {")
	if !strings.Contains(prim, "var(--chip-bg)") || !strings.Contains(prim, "var(--muted)") {
		t.Errorf(".btn-primary:disabled is not muted ink on the neutral chip wash (final-review m8)")
	}
	out := cssBlock(t, css, ".btn-outline:disabled {")
	if !strings.Contains(out, "var(--muted)") {
		t.Errorf(".btn-outline:disabled does not use the muted ink (final-review m8)")
	}
	for name, block := range map[string]string{
		".btn:disabled":         dis,
		".btn-primary:disabled": prim,
		".btn-outline:disabled": out,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the disabled treatment stays on the token ramp", name)
		}
	}
}

// TestFinalReviewM9PhoneTouchTargets pins the 44px phone touch floor
// (final-review m9, shots 86/93): the palette trigger, the log tabs, the
// small buttons and the icon buttons all reach 44px at <=640px; the desktop
// visuals stay untouched (every rule lives inside the 640px block).
func TestFinalReviewM9PhoneTouchTargets(t *testing.T) {
	css := mustReadCSS(t)
	m640 := braceBlock(t, css, "@media (max-width: 640px)")
	for _, pin := range []struct{ sel, prop, want string }{
		{".command-trigger {", "min-height", "44px"},
		{".command-trigger {", "min-width", "44px"},
		{".log-tab {", "min-height", "44px"},
		{".btn-sm {", "min-height", "44px"},
		{".icon-btn {", "min-width", "44px"},
		{".icon-btn {", "min-height", "44px"},
	} {
		blk := cssBlock(t, m640, pin.sel)
		if got := cssToken(t, blk, pin.prop); got != pin.want {
			t.Errorf("the 640px %s %s = %q, want %s — the phone touch floor is 44px (final-review m9)", pin.sel, pin.prop, got, pin.want)
		}
	}
	// Desktop untouched: .btn-sm carries no min-height outside the media
	// block (the base rules keep their geometry).
	base := cssBlock(t, css, ".btn-sm {")
	if strings.Contains(base, "min-height") {
		t.Errorf(".btn-sm carries a min-height outside the 640px block — desktop visuals changed (final-review m9)")
	}
}

// TestFinalReviewM10DrawerClose pins the phone drawer's visible close
// (final-review m10, shot 87-m02): the X button exists exactly once in the
// drawer head, is wired to the same close transition, shows where the drawer
// overlays content (phones), and hides on desktop, in the assistant route
// (its fixed left sidebar expands on hover, never an overlay drawer), and
// for guests (a dead close on the guest strip is a fake affordance).
func TestFinalReviewM10DrawerClose(t *testing.T) {
	html := readWebFile(t, "index.html")
	if n := strings.Count(html, `id="sidebar-close"`); n != 1 {
		t.Fatalf("index.html: sidebar-close occurs %d times, want exactly 1 (the drawer has ONE close)", n)
	}
	for _, want := range []string{
		`class="icon-btn sidebar-close"`,
		`aria-label="Close navigation"`,
		`<use href="#icon-x"></use>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lost the drawer close affordance %q (final-review m10)", want)
		}
	}

	shell := readWebFile(t, "js/shell.js")
	if !strings.Contains(shell, `byId("sidebar-close")`) || !strings.Contains(shell, `closeBtn.addEventListener("click", () => setDrawerOpen(false));`) {
		t.Errorf("shell.js does not wire the drawer close button to setDrawerOpen(false) — the X would be decorative (final-review m10)")
	}

	css := mustReadCSS(t)
	// The hide/show rules are SCOPED to .sidebar: an unscoped
	// `.sidebar-close { display: none }` loses to the later bare
	// `.icon-btn { display: inline-flex }` at equal specificity and painted
	// the X on the desktop chrome (the regression this round caught in the
	// re-shot gallery). The pin demands the scoped form on both sides.
	base := cssBlock(t, css, ".sidebar .sidebar-close {")
	if !strings.Contains(base, "display: none") {
		t.Errorf(".sidebar .sidebar-close is not hidden at base — the desktop sidebar is static chrome and needs no close")
	}
	m899 := braceBlock(t, css, "@media (max-width: 899px)")
	if !strings.Contains(m899, ".sidebar .sidebar-close { display: inline-flex; }") {
		t.Errorf("the 899px block does not show the drawer close — phones lose their only visible way out (final-review m10)")
	}
	if strings.Contains(m899, "\n  .sidebar-close {") {
		t.Errorf("the 899px block shows the close with an unscoped selector — it must outrank the base hide via the .sidebar scope")
	}
	if !strings.Contains(css, `.app-shell[data-shell="assistant"] .sidebar .sidebar-close { display: none; }`) {
		t.Errorf("the assistant route still paints the overlay-drawer X — its fixed left sidebar expands on hover, never an overlay drawer (final-review m10)")
	}
	if !strings.Contains(css, `#app[data-authed="false"] .sidebar-close`) {
		t.Errorf("the guest chrome does not hide the drawer close — a dead X on the guest strip is a fake affordance (final-review m10)")
	}
	head := cssBlock(t, css, ".sidebar-head {")
	if !strings.Contains(head, "display: flex") {
		t.Errorf(".sidebar-head is not a flex row — the wordmark and the close must share the drawer head")
	}
	if strings.Contains(head, "#") {
		t.Errorf(".sidebar-head uses a raw hex color — the drawer head stays on the token ramp")
	}
}

// TestFinalReviewM11FolderAffordance pins the files folder-row fix
// (final-review m11, shots 28/68/92): a folder row carries the folder glyph
// (inside the name button — one tap target, the button's text stays the
// folder name), and the meaningless "—" size is gone (the empty cell keeps
// the columns aligned). The row selectors stay for the browser harness.
func TestFinalReviewM11FolderAffordance(t *testing.T) {
	files := readWebFile(t, "js/views/files.js")
	if !strings.Contains(files, `svgIcon("folder")`) || !strings.Contains(files, `"file-folder-icon"`) {
		t.Errorf("files.js folder rows carry no folder glyph — the row reads as a dead file, not a place to go into (final-review m11)")
	}
	if strings.Contains(files, `entry.dir ? "\u2014"`) {
		t.Errorf("files.js folder rows still print the meaningless \"—\" size (final-review m11)")
	}
	// The name button keeps its contract (text = the folder name, the
	// aria-label, the click-into-view-state wiring).
	if !strings.Contains(files, `nameBtn.setAttribute("aria-label", "Open folder " + entry.name)`) {
		t.Errorf("files.js folder button lost its aria-label contract")
	}
	for _, sel := range []string{`"file-row"`, `"name-btn"`, `"file-name"`, `"file-size"`} {
		if !strings.Contains(files, sel) {
			t.Errorf("files.js lost the %s selector — the browser harness queries it", sel)
		}
	}
	css := mustReadCSS(t)
	glyph := cssBlock(t, css, ".file-folder-icon {")
	if !strings.Contains(glyph, "var(--muted)") {
		t.Errorf(".file-folder-icon does not use the muted token — the glyph must stay quieter than the name")
	}
	nameBtn := cssBlock(t, css, ".name-btn {")
	if !strings.Contains(nameBtn, "display: inline-flex") {
		t.Errorf(".name-btn is not inline-flex — the glyph and the name must sit on one line as one tap target")
	}
	for name, block := range map[string]string{
		".file-folder-icon": glyph,
		".name-btn":         nameBtn,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the folder affordance stays on the token ramp", name)
		}
	}
}

// TestFinalReviewM12ImageCountCue pins the Docker images dialog fix
// (final-review m12, shots 32/72): the bounded, scrolling image list carries
// a count label — and tells the operator to scroll when rows hide below the
// fold — instead of silently hiding most of the pool.
func TestFinalReviewM12ImageCountCue(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")
	sec := jsSlice(t, srv, "function dockerDialog() {", "  function detailsDialog() {")
	if !strings.Contains(sec, "scroll for more") {
		t.Errorf("the Docker images dialog does not cue its hidden rows — a count label with the scroll hint is the m12 fix")
	}
	if !strings.Contains(sec, `(n === 1 ? " image" : " images")`) {
		t.Errorf("the Docker images dialog lost the count label wiring")
	}
}
