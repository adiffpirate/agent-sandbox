package webui

// Task 10 static pins: the sandbox page + System Settings page + sandbox
// modal polish (audit M1, M2, M3, m3, m6, m7, m8, m11, m12, m14). Static
// contract over the embedded sources — they fail at commit time when a
// surface drifts away from the redesign (verb hierarchy, the instructions
// modal's inverted-hierarchy fix, the stopped page's Start door, the
// teardown modal cleanup). Runtime behaviour stays in tests/browser.
//
// Rules honoured here: no brittle full-hex colours (semantic tokens and
// relationships only), no new color tokens, existing tests are not weakened.

import (
	"strings"
	"testing"
)

// braceBlock returns the body of a block whose header ends in an open brace
// — the balanced scan handles NESTED blocks (a @media rule, a JS function)
// that cssBlock's single-"}" cut cannot reach. The header itself must
// contain the opening brace.
func braceBlock(t *testing.T, src, header string) string {
	t.Helper()
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("source lost the block header %q — the surface moved; update this test in lockstep", header)
	}
	open := strings.Index(src[i:], "{")
	if open < 0 {
		t.Fatalf("no '{' after %q", header)
	}
	start := i + open + 1
	depth := 1
	j := start
	for ; j < len(src) && depth > 0; j++ {
		switch src[j] {
		case '{':
			depth++
		case '}':
			depth--
		}
	}
	if depth != 0 {
		t.Fatalf("unterminated block %q", header)
	}
	return src[start : j-1]
}

// TestSandboxPageStartAndTeardownCleanup pins the two sandbox-page
// outcomes Task 10 owns: the stopped header band answers "how do I get it
// back?" with a filled Start that POSTs /start (M2 — mirroring the Restart
// handler: disabled while busy/!ready, the request disables it, refusals
// toast the server's own sentence), and the view cleanup closes every
// body-level modal (security-phase-a: a modal opened over the page/panel
// must never survive route teardown or a 401).
func TestSandboxPageStartAndTeardownCleanup(t *testing.T) {
	page := readWebFile(t, "js/views/sandboxpage.js")

	// Security-phase-a: cleanup closes the modal registry without restoring
	// focus (the openers are being replaced).
	if !strings.Contains(page, `closeAllModals({ restoreFocus: false })`) {
		t.Errorf("sandboxpage.js cleanup does not call closeAllModals({ restoreFocus: false }) — a modal opened over the sandbox page/panel would survive route teardown/401")
	}
	if !strings.Contains(page, `closeAllModals } from "/js/ui.js"`) {
		t.Errorf("sandboxpage.js does not import closeAllModals from /js/ui.js")
	}

	// M2: the stopped header band's Start door — the page's one filled
	// accent while stopped (Restart owns the running header).
	for _, want := range []string{
		`el("button", "btn btn-primary sb-start", "Start")`,
		`startJob(base + "/start")`,
		`start.disabled = busy || !ready;`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("sandboxpage.js lost %q — the stopped sandbox page needs its Start door (M2), disabled while busy/not ready", want)
		}
	}
	// The Start handler mirrors Restart: disable while the request is in
	// flight, toast the server sentence on refusal, then re-read.
	i := strings.Index(page, `el("button", "btn btn-primary sb-start", "Start")`)
	if i < 0 {
		t.Fatalf("no Start button in sandboxpage.js")
	}
	sec := page[i : i+900]
	for _, want := range []string{"start.disabled = true;", "startJob(base + \"/start\")", "toast(", "refresh();"} {
		if !strings.Contains(sec, want) {
			t.Errorf("the Start handler lost %q — it must mirror the Restart handler (disable in flight, toast refusals, refresh)", want)
		}
	}
	// Start rides the header band ONLY while stopped (the running header
	// keeps Restart); both live in .sb-head so the hero band owns them.
	if !strings.Contains(page, "if (!running) {") || !strings.Contains(page, "head.appendChild(start);") {
		t.Errorf("sandboxpage.js does not gate the Start button on the stopped state inside the header band")
	}
	// Review M-5: Start is ABSENT while running — the running header keeps
	// Restart + Open assistant and exactly one filled accent. The sb-start
	// class exists ONCE in the view, inside the `if (!running) {` gate (no
	// brace closes the gate before the button is created), so a regression
	// adding Start to the running header fails here. (The running state's
	// browser proof rides the VM-bound live-(c) scenario; this static pin is
	// the VM-free gate.)
	if n := strings.Count(page, "sb-start"); n != 1 {
		t.Errorf("sandboxpage.js mentions sb-start %d times — the Start button must exist exactly once, gated on the stopped state (M-5)", n)
	}
	gateIdx := strings.Index(page, "if (!running) {")
	startIdx := strings.Index(page, `"btn btn-primary sb-start"`)
	if gateIdx < 0 || startIdx < 0 || startIdx < gateIdx {
		t.Errorf("sandboxpage.js has no `if (!running) {` gate before the Start button — Start must be absent while running (M-5)")
	} else if between := page[gateIdx:startIdx]; strings.Contains(between, "}") {
		t.Errorf("the sb-start button sits outside the `if (!running) {` gate — Start would show on the running header too, a second filled accent (M-5)")
	}
}

// TestInstructionsModalRedesign pins the M1 hierarchy fix: the editable
// textarea is the FIRST surface of the modal, the server-rendered fixed
// notice collapses into a closed <details class="notice-details"> below it,
// the dialog is wide, and the action row separates the three verbs
// (quiet Reset-to-default left, outline Cancel, filled primary Save). Every
// pinned string stays verbatim.
func TestInstructionsModalRedesign(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")
	i := strings.Index(mod, "function instructions() {")
	if i < 0 {
		t.Fatalf("sandboxmodals.js has no instructions() builder")
	}
	end := strings.Index(mod[i:], "/* ---- Card 7")
	if end < 0 {
		t.Fatalf("cannot bound the instructions() section")
	}
	sec := mod[i : i+end]

	for _, want := range []string{
		"wide: true",
		`el("details", "notice-details")`,
		"What the agent always receives (fixed)",
		"Blank = the standard notice alone.",
		"The agent receives the fixed part below at every boot, followed by your text.",
		"Your instructions",
		`button("Reset to default", "btn-quiet")`,
		`button("Save", "btn-primary")`,
		`button("Cancel", "btn-outline")`,
		"input.rows = 7",
		// The editor initializes from the draft — which IS the live saved
		// text at open (I-1). A fix-round dangling `saved` reference here
		// threw a ReferenceError and the modal never opened (the browser
		// gate caught it; this pin keeps the init source pinned).
		"input.value = draft;",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("instructions() lost %q — the M1 redesign keeps every pinned string verbatim", want)
		}
	}
	// The editable textarea is created BEFORE the collapsible fixed notice:
	// source order is DOM order here (the body array appends them in that
	// order), so the editor owns the first slot.
	taIdx := strings.Index(sec, `document.createElement("textarea")`)
	deIdx := strings.Index(sec, `el("details", "notice-details")`)
	if taIdx < 0 || deIdx < 0 || deIdx <= taIdx {
		t.Errorf("instructions() does not create the textarea before the collapsible fixed notice — the editable part must be the modal's first surface (M1)")
	}
	// The fixed notice collapses CLOSED by default: nothing may set open.
	if strings.Contains(sec, ".open = true") || strings.Contains(sec, `details.open`) {
		t.Errorf("instructions() opens the fixed-notice details — it must stay collapsed by default (M1)")
	}
	// I-1 (Task 10 review): the status line's "Right now…" claim derives
	// from the SAVED settings re-read LIVE — never the unsaved draft (a
	// draft-derived line contradicted the restart note on a live box and
	// lied after Reset/Cancel). Non-vacuous: the draft mutation fails the
	// body check, a captured-copy mutation fails the live-getter pin.
	if !strings.Contains(sec, `const savedNow = () => page.settings().instructions || "";`) {
		t.Errorf("instructions() does not re-read the saved instructions live from the page settings — the status line needs the live SAVED source (I-1)")
	}
	statusBody := braceBlock(t, sec, "function syncStatus() {")
	// Strip the comment lines: they NAME the rule ("never the draft"), so
	// only the code may be checked for the draft leak.
	var codeLines []string
	for _, ln := range strings.Split(statusBody, "\n") {
		if trimmed := strings.TrimSpace(ln); strings.HasPrefix(trimmed, "//") {
			continue
		}
		codeLines = append(codeLines, ln)
	}
	statusCode := strings.Join(codeLines, "\n")
	if strings.Contains(statusCode, "draft") {
		t.Errorf("syncStatus derives from the unsaved draft — the 'Right now…' status line must read the saved settings (I-1): %q", strings.TrimSpace(statusCode))
	}
	if !strings.Contains(statusCode, "savedNow()") {
		t.Errorf("syncStatus does not read savedNow() — the status line must reflect what the agent receives RIGHT NOW (I-1): %q", strings.TrimSpace(statusCode))
	}
	// The restart note keeps the changed-only rule: live box AND the draft
	// differs from the LIVE saved text.
	rIdx := strings.Index(sec, "restartNote.hidden =")
	if rIdx < 0 {
		t.Fatalf("instructions() has no restart-note gating")
	}
	rLine := sec[rIdx:]
	if nl := strings.Index(rLine, "\n"); nl >= 0 {
		rLine = rLine[:nl]
	}
	if !strings.Contains(rLine, "page.isRunning()") || !strings.Contains(rLine, "draft !== savedNow()") {
		t.Errorf("instructions() restart note line = %q — want live + differs-from-saved gating (I-1)", rLine)
	}
	// The helper/status line says which surface the agent uses RIGHT NOW —
	// both sentences pinned verbatim (review M-4: the old "standard
	// notice"/"custom" substring check was already satisfied by the note
	// and the placeholder, so it pinned nothing).
	for _, want := range []string{
		"Right now the agent receives the standard notice.",
		"Right now the agent receives your custom instructions.",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("instructions() lost the status line %q — the operator must see what the agent uses RIGHT NOW (I-1/M-4)", want)
		}
	}
	// Review M-5: the editor OWNS focus on open — openModal's first-control
	// selector (button, input, select, a[href]) skips the textarea and would
	// land on the quiet Reset button.
	if !strings.Contains(sec, "input.focus();") {
		t.Errorf("instructions() does not focus its textarea on open — the editor is the modal's first surface (M-5)")
	}
	// The action row leads with the quiet verb (CSS pushes it left): index-
	// compare the REAL order inside the row so a shuffle like
	// [cancel, save, reset] FAILS (review M-2 — the old Contains-only check
	// passed it).
	actionsIdx := strings.Index(sec, "actions: [")
	if actionsIdx < 0 {
		t.Fatalf("instructions() has no action row")
	}
	row := sec[actionsIdx:]
	if close := strings.Index(row, "]"); close >= 0 {
		row = row[:close+1]
	}
	iReset := strings.Index(row, "reset")
	iCancel := strings.Index(row, "cancel")
	iSave := strings.Index(row, "save")
	if iReset < 0 || iCancel < 0 || iSave < 0 || !(iReset < iCancel && iCancel < iSave) {
		t.Errorf("instructions() action row = %q — want the quiet reset first, then cancel, then save (index-checked, M-2)", row)
	}
}

// TestModalVerbWeights pins M3/m3 AS AMENDED by the interim round (D-2/D-3):
// affirmative SAVE commits are the filled primary; the STOP commit rides its
// amber paper's outline (matching its door — the measurement + contrast pin
// live in color_contract_test); destructive confirms (Reset/Delete/Restore)
// keep the danger outline; Cancel stays outline (neutral inside a red card);
// the draft-clearing verb stays quiet, and the ports LAN checkbox
// row goes inline (.field-check) WITHOUT losing the label.field +
// .field-label anatomy the browser harness queries. Also pins the Delete
// folder question verbatim — the README known-gap: the most dangerous copy
// in the app now has a pin before any redesign moves it.
func TestModalVerbWeights(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")

	// Five Save commits (Internet, Assistant, Add-ons, Ports,
	// Instructions) + Set, all filled; the amended interim ramp (D-2/D-3):
	// the STOP commit rides its amber paper's outline (the door's own
	// treatment — the amber outline clears AA on both fixed papers, pinned in
	// color_contract_test), and the RESTORE commit — it replaces the
	// assistant's home — joins the destructive family's danger outline.
	for label, count := range map[string]int{
		`button("Save", "btn-primary")`:           5,
		`button("Set", "btn-primary")`:            1,
		`button("Stop", "btn-outline")`:           1,
		`button("Restore", "btn-danger-outline")`: 1,
		`button("Reset", "btn-danger-outline")`:   1,
		`button("Delete", "btn-danger-outline")`:  1,
		`button("Reset to default", "btn-quiet")`: 1,
	} {
		if n := strings.Count(mod, label); n != count {
			t.Errorf("sandboxmodals.js has %d x %s, want exactly %d — affirmative commits are filled, destructive confirms stay danger-outline, the draft-clearing verb stays quiet (M3)", n, label, count)
		}
	}
	// Cancel is outline everywhere (never primary, never quiet) — EXACT
	// census (review M-3: the old n<9 tolerated one Cancel regressing to
	// btn-primary/btn-quiet and the mutation passed every test). Ten
	// Cancels: 6 plain outline + the 4 fixed-paper ones (Reset, Delete,
	// Restore, Stop) carrying the neutral override (M-5; interim D-2 moved
	// Restore's Cancel onto it, final-gate D1 moved Stop's — inside a
	// fixed-paper card only the commit verb wears its colour).
	if n := strings.Count(mod, `button("Cancel"`); n != 10 {
		t.Errorf("sandboxmodals.js has %d x button(\"Cancel\", …), want exactly 10 — the Cancel census is a contract (M-3)", n)
	}
	if n := strings.Count(mod, `button("Cancel", "btn-outline")`); n != 6 {
		t.Errorf("sandboxmodals.js has %d x plain Cancel(btn-outline), want exactly 6 — the other four are the fixed-paper Cancels (M-3/M-5/D-1)", n)
	}
	if n := strings.Count(mod, `button("Cancel", "btn-outline btn-cancel-neutral")`); n != 4 {
		t.Errorf("sandboxmodals.js has %d x fixed-paper Cancel(btn-outline btn-cancel-neutral), want exactly 4 (Reset + Delete + Restore + Stop) — inside a fixed-paper card only the commit verb wears its colour (M-5/D-1)", n)
	}
	// No Cancel may regress to a commit weight (review M-3).
	for _, banned := range []string{
		`button("Cancel", "btn-primary")`,
		`button("Cancel", "btn-quiet")`,
	} {
		if strings.Contains(mod, banned) {
			t.Errorf("sandboxmodals.js still has %s — Cancel stays the outline escape verb (M-3)", banned)
		}
	}
	// No commit verb may regress to a PLAIN outline: every remaining
	// btn-outline button is Cancel/Generate/auxiliary, never Save/Set/
	// Restore/Stop (Stop's own outline is the AMBER paper's, via
	// .card-amber .btn-outline — the census above demands it).
	for _, banned := range []string{
		`button("Save", "btn-outline")`,
		`button("Set", "btn-outline")`,
		`button("Restore", "btn-outline")`,
		`button("Stop", "btn-primary")`,
		`button("Restore", "btn-primary")`,
	} {
		if strings.Contains(mod, banned) {
			t.Errorf("sandboxmodals.js still has %s — the commit verbs follow the amended ramp (M3 + interim D-2/D-3)", banned)
		}
	}

	// m3: the LAN row keeps the harness anatomy AND sits inline.
	if !strings.Contains(mod, `el("label", "field field-check")`) {
		t.Errorf("ports modal LAN row lost .field-check — the checkbox and its label must sit on one line (m3)")
	}
	if !strings.Contains(mod, `el("span", "field-label", "Expose forwarded ports on the LAN")`) {
		t.Errorf("ports modal lost the pinned LAN field label")
	}

	// The delete folder question — the app's most dangerous copy, pinned
	// verbatim (README known gap closed before the redesign).
	for _, want := range []string{
		"Keep the folder \\u2014 its files stay on the server.",
		"Delete the folder too \\u2014 the files inside it are removed as well. This cannot be undone.",
	} {
		if !strings.Contains(mod, want) {
			t.Errorf("sandboxmodals.js lost the delete folder question %q — the dangerous copy is pinned before any redesign", want)
		}
	}
	// m11: the restore list shows BARE names only (no invented dates).
	if !strings.Contains(mod, `row.appendChild(el("span", null, name));`) {
		t.Errorf("restore modal does not render the bare backup name — names only, never invented dates (m11)")
	}

	// Final re-review MIN-7/CAR-2 ruling — the danger trio's door census.
	// The group carries ONE commit-weight door per card: Stop rides the
	// amber paper's outline (recoverable caution), Reset and Delete the red
	// paper's outline (destructive). The Reset card's alternative route
	// (Restore a backup) rides the QUIET floor weight — borderless, paper
	// ink — not an equal-weight red pill: two identical red commits read as
	// one action group with two destructive doors (shots 38/71). The modals
	// above are unchanged by the ruling; this is the card-side half of the
	// same ramp. Mutation-confirmed: reverting the door to actionButton (or
	// adding a second commit pill to the Reset card) fails this pin.
	page := readWebFile(t, "js/views/sandboxpage.js")
	stopCard := jsSlice(t, page, "// 7 · AMBER Stop", "// 8 · RED Reset")
	if !strings.Contains(stopCard, `variant: "card-amber"`) || strings.Count(stopCard, "actionButton(") != 1 {
		t.Errorf("the Stop card is not a single-door amber paper — the recoverable end of the danger trio (interim D-3 + MIN-7 ruling)")
	}
	resetCard := jsSlice(t, page, "// 8 · RED Reset", "// 9 · RED Delete")
	if n := strings.Count(resetCard, "actionButton("); n != 1 {
		t.Errorf("the Reset card has %d commit-weight doors, want exactly 1 — one destructive commit per card (MIN-7/CAR-2)", n)
	}
	if !strings.Contains(resetCard, `el("button", "btn btn-quiet", "Restore a backup")`) {
		t.Errorf("the Reset card lost the quiet Restore-a-backup door — the alternative route rides the floor weight (MIN-7/CAR-2)")
	}
	if strings.Contains(resetCard, `actionButton("Restore a backup"`) {
		t.Errorf("the Reset card's Restore door is back at commit weight — two equal-weight red pills read as one action group (MIN-7/CAR-2)")
	}
	deleteCard := jsSlice(t, page, "// 9 · RED Delete", "mount.appendChild(cards)")
	if !strings.Contains(deleteCard, `variant: "card-red"`) || strings.Count(deleteCard, "actionButton(") != 1 {
		t.Errorf("the Delete card is not a single-door red paper — the destructive end of the danger trio (MIN-7 ruling)")
	}
}

// TestServerPagePolish pins the System Settings half: checklist state chips
// (m7 — the dot plus an unmistakable state word), the Health details dialog
// wide with failures first (m6), and the affirmative commit verbs filled
// (M3: model Save, passphrase Change, install commit; Check for updates is
// the update flow's affirmative verb).
func TestServerPagePolish(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")

	// m7: every dotted card carries a state chip (dot + word) in its title
	// row — the dot alone read as decoration.
	if !strings.Contains(srv, `"state-chip"`) {
		t.Errorf("server.js has no state-chip — checklist state must read as a chip with a word, not a lone 9px dot (m7)")
	}
	for _, want := range []string{
		`"Ready"`, `"Not built"`, `"Not set"`, `"Running"`, `"Idle"`, `"Set"`, `"Healthy"`,
	} {
		if !strings.Contains(srv, want) {
			t.Errorf("server.js lost the state word %q — the chip needs its clear word (m7)", want)
		}
	}

	// m6: the details dialog is wide and puts failures first.
	i := strings.Index(srv, "function detailsDialog() {")
	if i < 0 {
		t.Fatalf("server.js has no detailsDialog()")
	}
	end := strings.Index(srv[i:], "/* ------------------------------- render")
	if end < 0 {
		t.Fatalf("cannot bound detailsDialog()")
	}
	sec := srv[i : i+end]
	if !strings.Contains(sec, "wide: true") {
		t.Errorf("detailsDialog is not wide — the health report needs the wide measure (m6)")
	}
	failIdx := strings.Index(sec, "rows.failing")
	okIdx := strings.Index(sec, "rows.all")
	if failIdx < 0 || okIdx < 0 || failIdx > okIdx {
		t.Errorf("detailsDialog does not render failing prerequisites BEFORE the passing ones — failures first (m6)")
	}
	// Red stays reserved for failures: the passing rows leave the hairline
	// list as a compact chip cloud instead of an 18-row wall.
	if !strings.Contains(sec, `"chip-list"`) && !strings.Contains(sec, "chipBox(") {
		t.Errorf("detailsDialog does not compact the passing prerequisites — a chip cloud, not a wall (m6)")
	}
	// The pinned report text survives: disk/RAM/app line + advisory note.
	for _, want := range []string{"disk ", "free", "Only the Docker add-on needs Docker"} {
		if !strings.Contains(sec, want) {
			t.Errorf("detailsDialog lost pinned report text %q", want)
		}
	}

	// M3: affirmative commits on this page are filled.
	for _, want := range []string{
		`button("Save", "btn-primary")`,
		`button("Change", "btn-primary")`,
		`button("Install update", "btn-primary")`,
		`button("Check for updates", "btn-primary")`,
	} {
		if !strings.Contains(srv, want) {
			t.Errorf("server.js lost %s — affirmative commits are filled (M3)", want)
		}
	}
	// The destructive verbs keep their hierarchy. RES-2 lockstep: the
	// rebuild dialog's commit (and the refusal's secondary verb) wear the
	// door's word — conditional on the image's presence, the same fact the
	// card's label keys on (interim D-1) — while both stay danger-outline.
	for _, want := range []string{
		`const verb = goldenState.present ? "Rebuild" : "Build";`,
		`const stopThemLabel = goldenState.present ? "Stop them and rebuild" : "Stop them and build";`,
		`const firstBuild = !goldenState.present && ((state.sandboxes || []).length === 0);`,
		`const go = button(verb, firstBuild ? "btn-primary" : "btn-danger-outline");`,
		`button(stopThemLabel, "btn-danger-outline")`,
		`title: verb + " the system image"`,
	} {
		if !strings.Contains(srv, want) {
			t.Errorf("server.js lost %s — the rebuild dialog wears the door's word (RES-2) and destructive confirms stay danger-outline", want)
		}
	}
}

// TestTask10CSSPolish pins the surface-scoped CSS the redesign adds: the
// state chip (hairline pill + ringed, larger dot), the address URL wrap
// treatment, the phone full-width Start, and the Docker image-row density
// (separators + single-line truncation). Tokens only: no raw hex in any new
// block (the map below is the Task 10 inventory).
func TestTask10CSSPolish(t *testing.T) {
	css := mustReadCSS(t)

	chip := cssBlock(t, css, ".state-chip {")
	for _, want := range []string{
		"border: 1px solid var(--line)",
		"border-radius: var(--radius-pill)",
		"font-weight: 600",
	} {
		if !strings.Contains(chip, want) {
			t.Errorf(".state-chip lost %q — the checklist state reads as a pill chip (m7)", want)
		}
	}
	chipDone := cssBlock(t, css, ".state-chip.is-done {")
	if !strings.Contains(chipDone, "var(--status-live)") {
		t.Errorf(".state-chip.is-done does not use var(--status-live) — the done state stays the green token")
	}
	chipDot := cssBlock(t, css, ".state-chip .status-dot {")
	if !strings.Contains(chipDot, "box-shadow") {
		t.Errorf(".state-chip .status-dot has no ring — the dot needs a larger target, not a 9px decoration (m7)")
	}
	if px := cssPx(t, cssToken(t, chipDot, "width")); px < 10 {
		t.Errorf(".state-chip .status-dot width = %vpx, want >= 10 — the ringed target must be unmistakable", px)
	}

	addr := cssBlock(t, css, ".addr-url {")
	if !strings.Contains(addr, "overflow-wrap: anywhere") && !strings.Contains(addr, "word-break: break-word") {
		t.Errorf(".addr-url does not wrap safely — the Address URL must stay legible without overflowing (m8)")
	}
	if !strings.Contains(addr, "var(--ink)") {
		t.Errorf(".addr-url does not use the ink token — the address is the card's content, not a footnote (m8)")
	}

	start := cssBlock(t, css, ".sb-start {")
	if !strings.Contains(start, "margin-left: auto") {
		t.Errorf(".sb-start does not ride the header's right edge — Start is the stopped page's primary action (M2)")
	}
	// Phone: the stopped CTA goes full-width like .sb-open does. Locate the
	// 640px media block FIRST, then parse the .sb-start rule's properties
	// inside it (review M-6: the old ".sb-start { width: 100%" locator
	// assumed exact property adjacency — a harmless property inserted before
	// width failed the pin; property order must not matter, and the rule must
	// actually live inside the phone block, so deleting it fails here too).
	media640 := braceBlock(t, css, "@media (max-width: 640px)")
	startPhone := cssBlock(t, media640, ".sb-start {")
	if w := cssToken(t, startPhone, "width"); w != "100%" {
		t.Errorf("the 640px .sb-start width = %q, want 100%% — the stopped CTA must be thumb-friendly on phones (M-4)", w)
	}
	if m := cssToken(t, startPhone, "margin-left"); m != "0" {
		t.Errorf("the 640px .sb-start margin-left = %q, want 0 — a full-width CTA must not keep the auto margin (M-4)", m)
	}
	// The WHOLE 640px block rides the hex sweep too (review M-4's confirmed
	// mutation: a raw-hex .sb-start:active added beside the rule passed the
	// per-rule map) — braceBlock above is brace-balanced because the block
	// nests rules.

	// Review M-1: the .addr-url CSS block alone is a vacuous pin if the
	// wiring dies — the Address card must actually CARRY the class
	// (mutation-confirmed: deleting the classList.add left every unit test
	// green and the m8 fix silently gone).
	page := readWebFile(t, "js/views/sandboxpage.js")
	if !strings.Contains(page, `addressCard.descNode.classList.add("addr-url")`) {
		t.Errorf("sandboxpage.js no longer adds .addr-url to the Address card's desc — the m8 legibility fix would silently disappear (M-1)")
	}

	// Review M-5: inside a red card the danger outline belongs to the commit
	// verb ONLY — Cancel keeps a neutral outline (the FIXED paper ink: the
	// theme-flipped --outline-* tokens are light-on-light on the red paper,
	// which stays light across themes) so Reset and Delete have exactly one
	// red action (a red Cancel read as destructive).
	neutralCancel := cssBlock(t, css, ".card-red .btn-outline.btn-cancel-neutral {")
	if !strings.Contains(neutralCancel, "var(--red-paper-ink)") {
		t.Errorf("the danger-card Cancel override does not use the fixed paper ink — a theme-flipped token is light-on-light on the fixed-light red paper (M-5)")
	}
	// The paper's base ink is fixed too: unclassed text inside a red card
	// (the reset dialog's backup checkbox label) inherited the theme's
	// surface ink and was unreadable in dark.
	redCard := cssBlock(t, css, ".card-red {")
	if !strings.Contains(redCard, "color: var(--red-paper-ink)") {
		t.Errorf(".card-red does not set the fixed paper ink — unclassed text inside the red dialogs was light-on-light in dark (M-5)")
	}

	// m14: image rows read as one bounded list — separators between rows,
	// single-line truncation of long registry names.
	sep := cssBlock(t, css, ".img-list .img-row + .img-row {")
	if !strings.Contains(sep, "border-top: 1px solid var(--line)") {
		t.Errorf(".img-list .img-row + .img-row lost its separator — the image list reads as one table (m14)")
	}
	trunc := cssBlock(t, css, ".img-list .img-name {")
	for _, want := range []string{"overflow: hidden", "text-overflow: ellipsis", "white-space: nowrap", "min-width: 0"} {
		if !strings.Contains(trunc, want) {
			t.Errorf(".img-list .img-name lost %q — long registry names truncate to one line (m14)", want)
		}
	}

	// No raw hex anywhere in the Task 10 blocks: the token ramp is the only
	// palette (rgba tints are the allowed chrome).
	for name, block := range map[string]string{
		".state-chip":                   chip,
		".state-chip.is-done":           chipDone,
		".state-chip .status-dot":       chipDot,
		".addr-url":                     addr,
		".sb-start":                     start,
		".sb-start (640px)":             startPhone,
		"@media (max-width: 640px)":     media640,
		".card-red …neutral Cancel":     neutralCancel,
		".img-list .img-row + .img-row": sep,
		".img-list .img-name":           trunc,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 10 surfaces stay on the token ramp", name)
		}
	}
}
