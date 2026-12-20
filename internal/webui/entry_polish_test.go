package webui

// Task 9 entry-screen + dashboard polish pins (audit M4, m1, M13).
//
// Static pins over the embedded sources: the first-run screen is a wider,
// clearly sectioned setup surface whose commit verbs live INSIDE their own
// section (never between sections), the empty dashboard carries an inviting
// full-width ghost invite, and the guest shell keeps the footer honesty
// sentence inside the 1280x800 viewport (the shell is a flex column so the
// guest strip can no longer push the footer past the fold). Every pinned
// label/copy string stays verbatim; the field(label,…) helper keeps the
// label.field + .field-label anatomy the browser harness's fieldNode
// matches on. Runtime proof (footer rect, phone fit) lives in tests/browser.

import (
	"regexp"
	"strings"
	"testing"
)

// TestFirstRunSectionedStructure pins the M4 restructure in js/views/
// first-run.js: one .panel panel-setup holding EXACTLY TWO .setup-section
// blocks; the model section owns the Host/Port row, the API key field, the
// Save/Test connection action row AND the result line; the passphrase
// section owns its two fields, the Set passphrase button and the error
// line. Nothing commits between the sections.
func TestFirstRunSectionedStructure(t *testing.T) {
	fr := readWebFile(t, "js/views/first-run.js")

	// The panel keeps .panel (the shared card/scaffold selector) and adds the
	// wider setup surface; both sections are built the same way.
	for _, want := range []string{
		`el("section", "panel panel-setup")`,
		`el("h1", "panel-title", "Set up this server")`,
		`el("div", "field-row")`,
		`el("label", "field")`,
		`el("span", "field-label", labelText)`,
	} {
		if !strings.Contains(fr, want) {
			t.Errorf("first-run.js lost %q — the setup surface and the harness's field anatomy must survive the restructure", want)
		}
	}
	if n := strings.Count(fr, `el("section", "setup-section")`); n != 2 {
		t.Errorf("first-run.js builds %d setup-section blocks, want exactly 2 (Model endpoint + Household passphrase)", n)
	}
	if n := strings.Count(fr, `el("div", "field-row")`); n != 2 {
		t.Errorf("first-run.js builds %d field-row wrappers, want exactly 2 (Host+Port side by side, passphrase pair side by side)", n)
	}

	// Every pinned label/copy stays verbatim (audit copy-pin inventory).
	for _, want := range []string{
		"Nothing is configured on this server yet.",
		"Model endpoint",
		"The OpenAI-compatible server every sandbox's assistant talks to.",
		`field("Host"`,
		`field("Port"`,
		`field("API key (optional)"`,
		`"Save"`,
		`"Test connection"`,
		"Reached the model endpoint.",
		`field("Household passphrase"`,
		`field("Repeat passphrase"`,
		`"Set passphrase"`,
		"The one password for this page.",
	} {
		if !strings.Contains(fr, want) {
			t.Errorf("first-run.js lost the pinned copy %q — the copy-pin inventory constrains it verbatim", want)
		}
	}

	// Ownership + order: the model section's heading comes first, then the
	// action row and the result line are appended to the MODEL section, then
	// the passphrase section opens and owns its own button + error line.
	iModel := strings.Index(fr, `"Model endpoint"`)
	iActions := strings.Index(fr, "modelSection.appendChild(endpointActions)")
	iResult := strings.Index(fr, "modelSection.appendChild(endpointLine)")
	iPass := strings.Index(fr, `"Household passphrase"`)
	iPassBtn := strings.Index(fr, "passSection.appendChild(passActions)")
	iPassErr := strings.Index(fr, "passSection.appendChild(passLine)")
	iPanelPass := strings.Index(fr, "panel.appendChild(passSection)")
	for name, at := range map[string]int{
		`"Model endpoint"`:                          iModel,
		"modelSection.appendChild(endpointActions)": iActions,
		"modelSection.appendChild(endpointLine)":    iResult,
		`"Household passphrase"`:                    iPass,
		"passSection.appendChild(passActions)":      iPassBtn,
		"passSection.appendChild(passLine)":         iPassErr,
		"panel.appendChild(passSection)":            iPanelPass,
	} {
		if at < 0 {
			t.Errorf("first-run.js lost the structural anchor %q — the sections must own their own controls", name)
		}
	}
	if iModel < 0 || iPass < 0 || iModel > iPass {
		t.Fatalf("first-run.js section order broken (model@%d passphrase@%d)", iModel, iPass)
	}
	if !(iModel < iActions && iActions < iResult && iResult < iPass && iPass < iPassBtn && iPassBtn < iPassErr && iPassErr < iPanelPass) {
		t.Errorf("first-run.js commit order broken: model heading(%d) < Save/Test(%d) < result line(%d) < passphrase heading(%d) < Set passphrase(%d) < error line(%d) < panel appends the finished passphrase section(%d) — the verbs must sit inside their own sections, never between them",
			iModel, iActions, iResult, iPass, iPassBtn, iPassErr, iPanelPass)
	}

	// The XSS house rule, re-pinned for this view.
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`innerHTML\s*[+]?:?=`),
		regexp.MustCompile(`insertAdjacentHTML\s*\(`),
		regexp.MustCompile(`outerHTML\s*[+]?:?=`),
		regexp.MustCompile(`document\.write\s*\(`),
	} {
		if re.MatchString(fr) {
			t.Errorf("first-run.js contains banned DOM-injection pattern %q — build DOM with el()/textContent only", re.String())
		}
	}
}

// TestEntrySurfaceCSS pins the Task 9 CSS half: the wider setup surface,
// the hairline section separation, the Host+Port row that stacks on phones,
// the guest footer's flex-column shell (the m1 fix), and the dashboard
// invite geometry. All on the existing token ramp — no raw hex.
func TestEntrySurfaceCSS(t *testing.T) {
	css := mustReadCSS(t)

	// The setup surface is wider than the sign-in card and hugs the top:
	// the whole setup + the footer honesty line must fit 1280x800.
	setup := cssBlock(t, css, ".panel-setup {")
	if px := cssPx(t, cssToken(t, setup, "max-width")); px <= 420 {
		t.Errorf(".panel-setup max-width = %vpx, want > 420 — the setup surface is wider than the sign-in card", px)
	}
	if first := strings.Fields(cssToken(t, setup, "margin"))[0]; cssPx(t, first) > 32 {
		t.Errorf(".panel-setup margin-top = %q, want <= 32px — the 64px card margin pushed the footer past the fold", first)
	}

	// Sections are separated by a hairline with real breath, so a commit row
	// can never read as belonging to the next section.
	sep := cssBlock(t, css, ".setup-section + .setup-section {")
	if !strings.Contains(sep, "border-top: 1px solid var(--line)") {
		t.Errorf(".setup-section + .setup-section lost its hairline separation — the sections must read as distinct blocks")
	}
	if !strings.Contains(sep, "padding-top") {
		t.Errorf(".setup-section + .setup-section lost its padding-top breath")
	}

	// Host+Port share one row on desktop…
	row := cssBlock(t, css, ".field-row {")
	if !strings.Contains(row, "display: flex") {
		t.Errorf(".field-row is not a flex row — Host+Port must sit side by side on desktop")
	}
	// …and stack on phones (the 640px block).
	m640 := mediaBlock(t, css, "@media (max-width: 640px)")
	if !strings.Contains(m640, ".field-row") || !strings.Contains(m640, "flex-direction: column") {
		t.Errorf("the 640px block does not stack .field-row — the setup must stay phone-safe")
	}

	// The m1 fix: the shell is a flex column and the main column flexes
	// instead of demanding 100vh on top of the guest strip, so the footer
	// honesty line stays inside the viewport on the guest screens.
	shell := cssBlock(t, css, ".app-shell {")
	if !strings.Contains(shell, "display: flex") || !strings.Contains(shell, "flex-direction: column") {
		t.Errorf(".app-shell is not a flex column — the guest strip stacked above a 100vh main column pushed the footer below the fold (audit m1)")
	}
	main := cssBlock(t, css, ".app-main {")
	if !strings.Contains(main, "flex: 1") {
		t.Errorf(".app-main does not flex (flex: 1) — it must fill the shell, not demand 100vh of its own")
	}
	if strings.Contains(main, "min-height: 100vh") {
		t.Errorf(".app-main still demands min-height: 100vh — with the guest strip above it that pushes the footer past the fold (audit m1)")
	}

	// The dashboard invite: the empty state's ghost tile is the one clear
	// dashed panel (full grid width, taller than the card scale).
	ghost := cssBlock(t, css, ".grid > .dash-ghost:only-child {")
	if px := cssPx(t, cssToken(t, ghost, "min-height")); px < 200 {
		t.Errorf(".grid > .dash-ghost:only-child min-height = %vpx, want >= 200 — the empty-state invite must fill the void, not float in it", px)
	}
	if !strings.Contains(ghost, "grid-column") {
		t.Errorf(".grid > .dash-ghost:only-child does not span the grid — one clear dashed panel, not a lone small tile")
	}
	note := cssBlock(t, css, ".empty-note {")
	if px := cssPx(t, cssToken(t, note, "font-size")); px < 16 {
		t.Errorf(".empty-note font-size = %vpx, want >= 16 — the empty state's sentence leads the surface", px)
	}
	start := cssBlock(t, css, ".btn-start {")
	if !strings.Contains(start, "width: 100%") {
		t.Errorf(".btn-start is not full-width — a stopped card's Start is its one obvious action")
	}

	// No raw hex anywhere in the new/changed blocks: the token ramp only.
	for name, block := range map[string]string{
		".panel-setup":                    setup,
		".setup-section + .setup-section": sep,
		".field-row":                      row,
		".panel-note a":                   cssBlock(t, css, ".panel-note a {"),
		".empty-note":                     note,
		".empty-hint":                     cssBlock(t, css, ".empty-hint {"),
		".grid > .dash-ghost:only-child":  ghost,
		".btn-start":                      start,
		".dash-job":                       cssBlock(t, css, ".dash-job {"),
		".dash-meta":                      cssBlock(t, css, ".dash-meta {"),
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 9 polish stays on the token ramp", name)
		}
	}
}

// TestDashboardInviteStructure pins the dashboard.js half: the empty state
// keeps its pinned sentences, gains the empty-hint class on the guidance
// line, and a stopped card's Start carries the btn-start class (full-width
// outline action); the ghost tile keeps its card classes.
func TestDashboardInviteStructure(t *testing.T) {
	dash := readWebFile(t, "js/views/dashboard.js")
	for _, want := range []string{
		`el("p", "panel-note empty-note", "No sandboxes yet.")`,
		`el("p", "panel-note empty-hint")`,
		`el("a", null, "System Settings")`,
		`"btn btn-outline btn-start"`,
		`"card card-dash dash-ghost"`,
		`el("section", "card card-dash" + (running ? " is-running" : ""))`,
	} {
		if !strings.Contains(dash, want) {
			t.Errorf("dashboard.js lost %q — the empty-state / card contracts must survive the Task 9 polish", want)
		}
	}
}

// TestSignInUnchanged pins what Task 9 must NOT touch on the sign-in
// screen: the pinned copy, the #/setup door, and the focus on the
// passphrase field at first paint.
func TestSignInUnchanged(t *testing.T) {
	sign := readWebFile(t, "js/views/signin.js")
	for _, want := range []string{
		`el("h1", "panel-title", "Sign in")`,
		"This is the home-server panel. Enter the household passphrase.",
		`el("span", "field-label", "Passphrase")`,
		`el("button", "btn btn-primary", "Sign in")`,
		"Setting up this server for the first time? ",
		`setupLink.href = "#/setup";`,
		"input.focus();",
	} {
		if !strings.Contains(sign, want) {
			t.Errorf("signin.js lost %q — the sign-in screen's contract is unchanged by Task 9", want)
		}
	}
}
