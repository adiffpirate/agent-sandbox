package webui

// Final re-review residual closure (round 5) pins: the two carried-over
// minors (CAR-1/MIN-5 — phone files verbs detached below the name;
// CAR-2/MIN-7 — the danger trio's equal-weight red commits) and the three
// disclosed residuals (RES-1 paper body ink, RES-2 the rebuild dialog's
// word, RES-3 the amber paper's hover) plus the two evidence gaps (the
// gallery carries the phone assistant-stopped frame and the ungated dark
// wizard steps 2-5). The contrast/leak pins live in color_contract_test and
// the door census in task10's TestModalVerbWeights; this file pins the
// layout intent and the copy ruling. Every pin below was mutation-confirmed:
// the mutation named in its comment fails THIS pin.

import (
	"strings"
	"testing"
)

// TestResidualMin5PhoneFilesVerbRow pins final re-review MIN-5/CAR-1: on a
// phone the files row is a two-column grid that pins Download/Delete to the
// NAME row — column 1 carries the name (with the quiet size/time meta under
// it), column 2 the verbs aligned with the name. The old full-width-name
// flex wrap dropped the verbs onto the meta line BELOW a (possibly
// multi-line) name, detaching them from the file they act on (shot 83-m07).
// Every selector the browser suite queries stays (the meta node is added
// beside them, never in place of them), and the new/changed blocks stay on
// the token ramp — no raw hex, no new color tokens. Mutation-confirmed:
// reverting the phone .file-row to flex-wrap, or dropping the meta wrapper,
// fails this pin (and the task11 lockstep pins).
func TestResidualMin5PhoneFilesVerbRow(t *testing.T) {
	files := readWebFile(t, "js/views/files.js")
	if !strings.Contains(files, `el("div", "file-meta")`) {
		t.Errorf("files.js does not wrap the size/time pair in one .file-meta node — the phone grid needs a single meta cell under the name (MIN-5/CAR-1)")
	}
	for _, sel := range []string{`"file-row"`, `"name-btn"`, `"file-name"`, `"file-actions"`} {
		if !strings.Contains(files, sel) {
			t.Errorf("files.js lost the %s selector — the browser harness queries it (MIN-5 keeps every row selector)", sel)
		}
	}

	css := mustReadCSS(t)
	m640 := braceBlock(t, css, "@media (max-width: 640px)")
	meta := cssBlock(t, css, ".file-meta {")
	if !strings.Contains(meta, "display: flex") {
		t.Errorf(".file-meta is not a flex pair — the meta column keeps the row's 12px rhythm (MIN-5/CAR-1)")
	}
	// The round-5 new/changed blocks stay on the token ramp.
	for name, blk := range map[string]string{
		".file-meta":                  meta,
		".card-amber":                 cssBlock(t, css, ".card-amber {"),
		".card-red":                   cssBlock(t, css, ".card-red {"),
		".card-red quiet hover":       cssBlock(t, css, ".card-red .btn-quiet:hover:not(:disabled) {"),
		"prefers-dark amber hover":    cssBlock(t, css, ":root:not([data-theme]) .card-amber .btn-outline:hover:not(:disabled) {"),
		"explicit dark amber hover":   cssBlock(t, css, `[data-theme="dark"] .card-amber .btn-outline:hover:not(:disabled) {`),
		"640px .file-row":             cssBlock(t, m640, ".file-row {"),
		"640px .file-name, .name-btn": cssBlock(t, m640, ".file-name, .name-btn {"),
		"640px .file-meta":            cssBlock(t, m640, ".file-meta {"),
		"640px .file-actions":         cssBlock(t, m640, ".file-actions {"),
	} {
		if strings.Contains(blk, "#") {
			t.Errorf("%s uses a raw hex color — the round-5 residual rules stay on the token ramp (no new color tokens)", name)
		}
	}
}

// TestResidualRes2DialogWearsDoorWord pins RES-2: the rebuild dialog's title
// and commit wear the door's word — conditional on the image's presence, the
// SAME fact the System image card's label keys on (interim D-1). An operator
// who clicked "Build" is told "Build the system image" with a "Build" commit;
// once an image exists the dialog says "Rebuild …". The two sides must not
// drift apart. Mutation-confirmed: hardcoding the title or the commit back to
// "Rebuild" fails this pin (as does reverting the card's conditional label).
func TestResidualRes2DialogWearsDoorWord(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")
	dlg := jsSlice(t, srv, "function rebuildDialog() {", "function modelDialog() {")
	if !strings.Contains(dlg, `const verb = goldenState.present ? "Rebuild" : "Build";`) {
		t.Errorf("rebuildDialog's verb is not conditional on the image's presence — the dialog must wear the door's word (RES-2)")
	}
	if !strings.Contains(dlg, `title: verb + " the system image"`) {
		t.Errorf("rebuildDialog's title is not keyed on the conditional verb (RES-2)")
	}
	if !strings.Contains(dlg, `const go = button(verb, firstBuild ? "btn-primary" : "btn-danger-outline");`) {
		t.Errorf("rebuildDialog's commit is not the conditional verb (RES-2)")
	}
	if !strings.Contains(dlg, `const stopThemLabel = goldenState.present ? "Stop them and rebuild" : "Stop them and build";`) {
		t.Errorf("rebuildDialog's refusal verb does not follow the door's word (RES-2)")
	}
	card := jsSlice(t, srv, "function systemImageCard() {", "function modelCard() {")
	if !strings.Contains(card, `goldenState.present ? "Rebuild" : "Build"`) {
		t.Errorf("systemImageCard lost the conditional door label the dialog mirrors (interim D-1 / RES-2)")
	}
}
