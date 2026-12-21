package webui

import (
	"strings"
	"testing"
)

// TestFinalGateAddonsModalAndWizardToggles pins the final-gate fix round
// (review A MIN-1, review B B5): the Add-ons modal carries the wizard's
// plain-language descriptions beside each add-on, and both the modal and
// the wizard's Web browse row are pressed-state toggles (aria-pressed, no
// disclosure chevron — they expand nothing; Docker keeps its expansion
// pill).
func TestFinalGateAddonsModalAndWizardToggles(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")
	wiz := readWebFile(t, "js/views/wizard.js")

	if !strings.Contains(mod, "function addonRow(title, descText, on, onToggle) {") {
		t.Errorf("sandboxmodals.js addonRow lost its description parameter — the Add-ons modal is back to bare Off/On rows (MIN-1/B5)")
	}
	row := jsSlice(t, mod, "function addonRow(title, descText, on, onToggle) {", "function redraw() {")
	for _, want := range []string{
		`el("div", "tile-desc", descText)`,
		`el("button", "pill", on ? "On" : "Off")`,
		`pill.setAttribute("aria-pressed", String(on))`,
	} {
		if !strings.Contains(row, want) {
			t.Errorf("sandboxmodals.js addonRow lost %q — the add-on rows keep their plain description and pressed toggle (MIN-1/B5)", want)
		}
	}
	if strings.Contains(row, "\\u25be") {
		t.Errorf("sandboxmodals.js addonRow still renders a dropdown chevron — these rows expand nothing (B5)")
	}
	for _, want := range []string{
		`"Lets the assistant use Docker inside the sandbox. Images you pick from the server are made available without internet."`,
		`"Search the web and read pages \u2014 searches go through your own private web search (SearXNG), and pages are only fetched after showing up in a search."`,
	} {
		if !strings.Contains(mod, want) {
			t.Errorf("sandboxmodals.js lost the add-on description %q (MIN-1)", want)
		}
	}
	// Final-gate M3: ONE pill anatomy for both step-5 add-on toggles — plain
	// On/Off pressed-state pills, no dropdown caret on either row.
	webWiz := jsSlice(t, wiz, "const webRow = el(\"div\", \"addon-row\");", "panel.appendChild(webRow);")
	if !strings.Contains(webWiz, `el("button", "pill", draft.web ? "On" : "Off")`) ||
		!strings.Contains(webWiz, `webPill.setAttribute("aria-pressed", String(draft.web))`) {
		t.Errorf("wizard.js step-5 Web browse row is not a pressed-state toggle (B5)")
	}
	if strings.Contains(webWiz, "\\u25be") || strings.Contains(webWiz, "aria-expanded") {
		t.Errorf("wizard.js step-5 Web browse row still poses as a disclosure (B5)")
	}
	dockerWiz := jsSlice(t, wiz, "const pill = el(\"button\", \"pill\", draft.docker", "row.appendChild(pill);")
	if !strings.Contains(dockerWiz, `const pill = el("button", "pill", draft.docker ? "On" : "Off");`) ||
		!strings.Contains(dockerWiz, `pill.setAttribute("aria-pressed", String(draft.docker))`) {
		t.Errorf("wizard.js step-5 Docker row is not a plain pressed-state toggle — the two adjacent add-on rows must share one pill anatomy (M3)")
	}
	if strings.Contains(dockerWiz, "\\u25be") || strings.Contains(dockerWiz, "aria-expanded") {
		t.Errorf("wizard.js step-5 Docker row still renders a dropdown caret (M3)")
	}
}

// TestFinalGateCopyPolish pins the plain-language and verb-ramp fixes from
// the final gate (A MIN-2/MIN-4/MIN-5/MIN-6, B B3/B4/B7/B8).
func TestFinalGateCopyPolish(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")
	mod := readWebFile(t, "js/views/sandboxmodals.js")
	logs := readWebFile(t, "js/views/logs.js")
	wiz := readWebFile(t, "js/views/wizard.js")

	for _, want := range []string{
		`desc = "Containers on this server that the web browse add-on uses.";`,                                            // A MIN-4 / B3
		`button("Pull", "btn-primary")`,                                                                                   // A MIN-2
		`"Only the Docker add-on needs Docker; everything else is required to build the system image and run a sandbox."`, // B4
		`const firstBuild = !goldenState.present && ((state.sandboxes || []).length === 0);`,                              // B7
		`const go = button(verb, firstBuild ? "btn-primary" : "btn-danger-outline");`,                                     // B7
		`variant: firstBuild ? "" : "card-red"`,                                                                           // B7
		`"Builds the system image every sandbox starts from."`,                                                            // B7
		`(diag.version === "dev" ? " (development build)" : "")`,                                                          // B8
	} {
		if !strings.Contains(srv, want) {
			t.Errorf("server.js lost final-gate polish %q", want)
		}
	}
	// The rebuild replacement warning survives for the rebuild path.
	if !strings.Contains(srv, "Every sandbox starts fresh from the new image on its next start.") {
		t.Errorf("server.js lost the rebuild warning copy — the first-build framing must not erase the rebuild path (B7)")
	}
	if !strings.Contains(mod, `"The server itself can always reach the forwarded ports. The checkbox below decides whether every other device on your network can reach them too."`) {
		t.Errorf("sandboxmodals.js ports note still calls the checkbox a toggle (B4)")
	}
	if !strings.Contains(mod, "This box already has a number, so it must stay positive.") {
		t.Errorf("sandboxmodals.js lost the plain context-window mirror sentence (B8)")
	}
	if !strings.Contains(logs, `el("div", "log-caption", "Source: " + logLabel(shown.name))`) {
		t.Errorf("logs.js caption lost the household label — raw server jargon ('boot') reads as a second tab (A MIN-5)")
	}
	searx := "Search the web and read pages \\u2014 searches go through your own private web search (SearXNG), and pages are only fetched after showing up in a search."
	if !strings.Contains(wiz, searx) {
		t.Errorf("wizard.js lost the SearXNG gloss (A MIN-5 / B8)")
	}
	// Step 1's rule hint sits beneath the field, not above the label.
	step := jsSlice(t, wiz, "function stepName(nextButton) {", "/* ------------------------ step 2")
	if !strings.Contains(step, `field.appendChild(input);`) || !strings.Contains(step, `panel.appendChild(field);`) {
		t.Fatalf("wizard.js stepName lost its field anatomy")
	}
	iField := strings.Index(step, "panel.appendChild(field);")
	iHint := strings.Index(step, "Letters, digits, spaces or hyphens.")
	if iHint < 0 || iField < 0 || iHint < iField {
		t.Errorf("wizard.js step-1 rule hint is no longer beneath the name field (A MIN-6)")
	}
}

// TestFinalGateCSSPolish pins the final-gate CSS fixes (A MIN-3, B B1/B2/B6).
func TestFinalGateCSSPolish(t *testing.T) {
	css := mustReadCSS(t)
	sep := cssBlock(t, css, ".crumb-sep {")
	if strings.Contains(sep, "var(--line)") || !strings.Contains(sep, "var(--muted)") {
		t.Errorf(".crumb-sep is not on the readable muted ink — the separator measured ~1.2:1 (B1)")
	}
	if !strings.Contains(css, ".file-size:empty { display: none; }") {
		t.Errorf("app.css lost .file-size:empty — folder rows indent their date under an empty size column on phones (B2)")
	}
	if !strings.Contains(css, `input[type="checkbox"], input[type="radio"] { accent-color: var(--accent); }`) {
		t.Errorf("app.css lost the accented native check/radio rule (B6)")
	}
	m640 := braceBlock(t, css, "@media (max-width: 640px)")
	for _, pin := range []struct{ sel, prop, want string }{
		{".btn {", "min-height", "44px"},
		{".palette-option {", "min-height", "44px"},
		{".chip-x {", "min-width", "44px"},
		{".chip-x {", "min-height", "44px"},
		{".img-row, .field-check {", "min-height", "44px"},
		{".sidebar-sandbox-link {", "min-height", "44px"},
		{".dash-name {", "min-height", "44px"},
		{".pill {", "min-height", "44px"},
	} {
		if got := cssToken(t, cssBlock(t, m640, pin.sel), pin.prop); got != pin.want {
			t.Errorf("the 640px %s %s = %q, want %s — the phone touch floor is 44px (A MIN-3/B6)", pin.sel, pin.prop, got, pin.want)
		}
	}
	for name, blk := range map[string]string{
		".crumb-sep":     sep,
		"640px .btn":     cssBlock(t, m640, ".btn {"),
		"640px .palette": cssBlock(t, m640, ".palette-option {"),
		"640px .chip-x":  cssBlock(t, m640, ".chip-x {"),
	} {
		if strings.Contains(blk, "#") {
			t.Errorf("%s uses a raw hex color — the final-gate rules stay on the token ramp", name)
		}
	}
}

// TestFinalGateConfirmCancelNeutral pins final-gate D1: every fixed-paper
// confirmation (Stop amber; Build/Rebuild red; Files delete red; Install
// update amber) gives Cancel the neutral outline so only the commit verb
// wears the paper's warning/danger colour; the amber paper carries the
// same override as the red one.
func TestFinalGateConfirmCancelNeutral(t *testing.T) {
	css := mustReadCSS(t)
	srv := readWebFile(t, "js/views/server.js")
	files := readWebFile(t, "js/views/files.js")
	mod := readWebFile(t, "js/views/sandboxmodals.js")

	amberNeutral := cssBlock(t, css, ".card-amber .btn-outline.btn-cancel-neutral {")
	if !strings.Contains(amberNeutral, "var(--red-paper-ink)") {
		t.Errorf("the amber-card Cancel override is missing the fixed neutral ink — Stop's Cancel still wears the commit's amber outline (D1)")
	}
	if strings.Contains(amberNeutral, "#") {
		t.Errorf(".card-amber neutral Cancel uses raw hex — stay on the token ramp")
	}
	// Stop (sandboxmodals) + Build/Rebuild + Install (server) + Delete file (files).
	if !strings.Contains(jsSlice(t, mod, "function stop() {", "function reset() {"), `button("Cancel", "btn-outline btn-cancel-neutral")`) {
		t.Errorf("sandboxmodals.js Stop dialog Cancel lost btn-cancel-neutral (D1)")
	}
	rebuild := jsSlice(t, srv, "function rebuildDialog() {", "function modelDialog() {")
	if !strings.Contains(rebuild, `button("Cancel", "btn-outline btn-cancel-neutral")`) {
		t.Errorf("server.js Build/Rebuild dialog Cancel lost btn-cancel-neutral (D1)")
	}
	install := jsSlice(t, srv, "function installDialog(upd) {", "function passphraseDialog() {")
	if !strings.Contains(install, `button("Cancel", "btn-outline btn-cancel-neutral")`) {
		t.Errorf("server.js Install-update dialog Cancel lost btn-cancel-neutral (D1)")
	}
	del := jsSlice(t, files, "function confirmDelete(entry) {", "function render() {")
	if !strings.Contains(del, `"btn btn-outline btn-cancel-neutral", "Cancel"`) {
		t.Errorf("files.js Delete-file dialog Cancel lost btn-cancel-neutral (D1)")
	}
}

// TestFinalGateContextMirrorAndWebStates pins final-gate M1 + M2: the
// Assistant modal's context helper branches on whether the field actually
// holds a number, and the Web browse card renders Docker's raw "exited" as
// the plain word "stopped".
func TestFinalGateContextMirrorAndWebStates(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")
	srv := readWebFile(t, "js/views/server.js")
	if !strings.Contains(mod, `: " Type a positive number of tokens here."`) {
		t.Errorf("Assistant modal context helper has no blank-field branch — it claims the box already has a number while the field is blank (M1)")
	}
	if !strings.Contains(mod, "syncCtxMirror()") || !strings.Contains(mod, "draft.context > 0") {
		t.Errorf("Assistant modal context helper is not synced to the draft's context value (M1)")
	}
	if !strings.Contains(srv, `const plainState = svc.state === "exited" ? "stopped" : (svc.state || "?");`) {
		t.Errorf("Web browse card renders raw Docker state names — 'exited' must read as 'stopped' (M2)")
	}
}
