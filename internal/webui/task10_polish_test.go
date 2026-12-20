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
	// The helper/status line says which surface the agent uses right now.
	if !strings.Contains(sec, "standard notice") || !strings.Contains(sec, "custom") {
		t.Errorf("instructions() has no standard-vs-custom status line — the operator must see what the agent uses")
	}
	// The action row leads with the quiet verb (CSS pushes it left).
	actionsIdx := strings.Index(sec, "actions: [")
	if actionsIdx < 0 {
		t.Fatalf("instructions() has no action row")
	}
	row := sec[actionsIdx:]
	if len(row) > 160 {
		row = row[:160]
	}
	if !strings.Contains(row, "reset") || !strings.Contains(row, "cancel") || !strings.Contains(row, "save") {
		t.Errorf("instructions() action row = %q — want the quiet reset first, then cancel, then save", row)
	}
}

// TestModalVerbWeights pins M3/m3: affirmative commits are the filled
// primary, Cancel stays outline, destructive confirms keep the danger
// outline, the draft-clearing verb stays quiet, and the ports LAN checkbox
// row goes inline (.field-check) WITHOUT losing the label.field +
// .field-label anatomy the browser harness queries. Also pins the Delete
// folder question verbatim — the README known-gap: the most dangerous copy
// in the app now has a pin before any redesign moves it.
func TestModalVerbWeights(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")

	// Five Save commits (Internet, Assistant, Add-ons, Ports,
	// Instructions) + Set + Restore + Stop, all filled.
	for label, count := range map[string]int{
		`button("Save", "btn-primary")`:           5,
		`button("Set", "btn-primary")`:            1,
		`button("Restore", "btn-primary")`:        1,
		`button("Stop", "btn-primary")`:           1,
		`button("Reset", "btn-danger-outline")`:   1,
		`button("Delete", "btn-danger-outline")`:  1,
		`button("Reset to default", "btn-quiet")`: 1,
	} {
		if n := strings.Count(mod, label); n < count {
			t.Errorf("sandboxmodals.js has %d x %s, want >= %d — affirmative commits are filled, destructive confirms stay danger-outline, the draft-clearing verb stays quiet (M3)", n, label, count)
		}
	}
	// Cancel is outline everywhere (never primary, never quiet).
	if n := strings.Count(mod, `button("Cancel", "btn-outline")`); n < 9 {
		t.Errorf("sandboxmodals.js has %d x Cancel(btn-outline), want >= 9 — Cancel stays the outline escape verb", n)
	}
	// No commit verb may regress to outline: every remaining btn-outline
	// button is Cancel/Generate/auxiliary, never Save/Set/Restore/Stop.
	for _, banned := range []string{
		`button("Save", "btn-outline")`,
		`button("Set", "btn-outline")`,
		`button("Restore", "btn-outline")`,
		`button("Stop", "btn-outline")`,
	} {
		if strings.Contains(mod, banned) {
			t.Errorf("sandboxmodals.js still has %s — the commit verb must be filled (M3)", banned)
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
	for _, want := range []string{"disk ", "free", "Optional rows are advice"} {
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
	// The destructive verbs keep their hierarchy.
	for _, want := range []string{
		`button("Rebuild", "btn-danger-outline")`,
		`button("Stop them and rebuild", "btn-danger-outline")`,
	} {
		if !strings.Contains(srv, want) {
			t.Errorf("server.js lost %s — destructive confirms stay danger-outline", want)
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
	// Phone: the stopped CTA goes full-width like .sb-open does.
	if !strings.Contains(css, ".sb-start { width: 100%; margin-left: 0; }") {
		t.Errorf("the 640px block does not make .sb-start full-width — the stopped CTA must be thumb-friendly on phones")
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
		".img-list .img-row + .img-row": sep,
		".img-list .img-name":           trunc,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 10 surfaces stay on the token ramp", name)
		}
	}
}
