package webui

// Task 11 static pins: the wizard / command palette / files / logs polish
// round (audit m2, m9, m10 + the misc feedback pass). Static contract over
// the embedded sources — they fail at commit time when a surface drifts back
// (a refused name that does not touch its field, a destructive Delete that
// equals Download, an active log tab that is the page's heaviest dark slab,
// a phone wizard sheet with a 500px void). Runtime behaviour stays in
// tests/browser (the m2 field-coupling pin rides TestServerChromeAndDialogs;
// the palette/files/logs walks stay pinned there too).
//
// Rules honoured here: no brittle full-hex colours (semantic tokens and
// relationships only), no new color tokens, no raw hex in any new/changed
// block (the sweep map below is the Task 11 inventory), existing tests are
// not weakened.

import (
	"strconv"
	"strings"
	"testing"
)

// TestWizardProgressAndErrorCoupling pins the wizard half of Task 11:
// the progress row is five state dots (active/completed styling, decorative
// repetition of the step title), a refused step marks the offending FIELD
// (.has-error + aria-invalid) in addition to the pinned red error line, the
// footer keeps exactly one filled primary per step, and the step-title
// sentence stays verbatim.
func TestWizardProgressAndErrorCoupling(t *testing.T) {
	wiz := readWebFile(t, "js/views/wizard.js")

	// The step title sentence is browser-pinned verbatim; keep it verbatim.
	if !strings.Contains(wiz, `"Step " + (step + 1) + " of 5 \u2014 " + TITLES[step]`) {
		t.Errorf("wizard.js lost the pinned step-title sentence — browser pins assert it verbatim")
	}

	// Progress dots: five spans with is-active / is-done states, and the
	// row is decorative (the h1 already announces the step).
	if !strings.Contains(wiz, `el("span", "wiz-dot"`) {
		t.Errorf("wizard.js dotsLine does not build per-dot spans — the dots need is-active/is-done styling, not five glyphs")
	}
	for _, want := range []string{`" is-active"`, `" is-done"`} {
		if !strings.Contains(wiz, want) {
			t.Errorf("wizard.js dots carry no %s state — active/completed styling is the m2 readability fix", want)
		}
	}
	if !strings.Contains(wiz, `setAttribute("aria-hidden", "true")`) {
		t.Errorf("wizard.js dots row is not aria-hidden — five decorative glyphs must not reach assistive tech twice")
	}

	// The error-field coupling: mark + clear, both the class and the ARIA
	// state (audit m2: the refusal touched the line but never the field).
	for _, want := range []string{
		`classList.add("has-error")`,
		`classList.remove("has-error")`,
		`setAttribute("aria-invalid", "true")`,
		`removeAttribute("aria-invalid")`,
	} {
		if !strings.Contains(wiz, want) {
			t.Errorf("wizard.js lost %q — a refused step must highlight the offending field, not only the red line (m2)", want)
		}
	}

	// M-4 (fix round): clearing the mark clears the red LINE too — typing is
	// the operator's fix, and a clean border beside a live red sentence is a
	// mixed signal. The browser pin reads both halves live; this pins the
	// wiring so the line retirement cannot be deleted silently.
	clearFn := jsSlice(t, wiz, "function clearFieldError() {", "/* The progress row")
	if !strings.Contains(clearFn, "errorNode.hidden = true") {
		t.Errorf("clearFieldError() does not retire the error line — the field mark and the red sentence must clear together (M-4)")
	}

	// Footer hierarchy: exactly one filled primary per step (Next, and
	// Create sandbox on step 5); Cancel/Back stay the outline escape.
	if !strings.Contains(wiz, `el("button", "btn btn-primary", step === 4 ? "Create sandbox" : "Next")`) {
		t.Errorf("wizard.js lost the single filled primary (Next / Create sandbox) — one filled action per step")
	}
	if !strings.Contains(wiz, `el("button", "btn btn-outline", step === 0 ? "Cancel" : "Back")`) {
		t.Errorf("wizard.js lost the outline Cancel/Back escape verb")
	}
	nav := jsSlice(t, wiz, "function renderStep() {", "/* ------------------------------ create")
	if n := strings.Count(nav, "btn-primary"); n != 1 {
		t.Errorf("renderStep builds %d btn-primary buttons, want exactly 1 — one filled primary per step", n)
	}
}

// TestFilesDeleteDangerAndSelectors pins the files half: per-row Delete is
// the DANGER outline (never the same outline pill as Download), the row
// selectors the browser suite and harness query stay, and the honest
// empty/loading/error copy stays verbatim (m9).
func TestFilesDeleteDangerAndSelectors(t *testing.T) {
	files := readWebFile(t, "js/views/files.js")

	if !strings.Contains(files, `el("button", "btn btn-danger-outline btn-sm", "Delete")`) {
		t.Errorf("files.js row Delete is not the danger outline — destructive and download must never read identical (m9)")
	}
	if !strings.Contains(files, `el("a", "btn btn-outline btn-sm", "Download")`) {
		t.Errorf("files.js Download lost its plain outline treatment — the distinction lives on Delete's side")
	}
	for _, sel := range []string{
		`"file-row"`, `"name-btn"`, `"file-name"`, `"file-size"`, `"file-time"`, `"file-actions"`,
		`"files-toolbar"`, `"crumb"`,
	} {
		if !strings.Contains(files, sel) {
			t.Errorf("files.js lost the %s selector — the browser harness queries it", sel)
		}
	}
	for _, want := range []string{
		"Nothing here yet. Upload a file to share it with the assistant.",
		"Reading the folder\\u2026",
		"Removes ",
		"This cannot be undone.",
	} {
		if !strings.Contains(files, want) {
			t.Errorf("files.js lost the honest copy %q — empty/loading/error copy stays verbatim", want)
		}
	}
}

// TestLogsHeaderChrome pins the logs half: the sibling Files link rides the
// header band instead of floating on its own row, the tabs keep their
// log-tab/is-active contract, the tail block and caption keep their hooks,
// and the household label map stays verbatim (m10).
func TestLogsHeaderChrome(t *testing.T) {
	logs := readWebFile(t, "js/views/logs.js")

	if !strings.Contains(logs, `el("div", "sb-side sb-side-group")`) {
		t.Errorf("logs.js has no header-side group — the sibling Files link must ride the header band, not float above the tabs (m10)")
	}
	if !strings.Contains(logs, `head.appendChild(side)`) {
		t.Errorf("logs.js does not append the side group into the header band")
	}
	if strings.Contains(logs, "view.appendChild(filesLink)") {
		t.Errorf("logs.js still floats the Files link outside the header — move it into the band")
	}
	for _, want := range []string{
		`el("a", "btn btn-outline", "Files")`,
		`"#/s/" + encId + "/files"`,
		`el("button", "btn btn-outline", "Refresh")`,
		`"log-tab" + (entry.name === selected ? " is-active" : "")`,
		`"log-block logs-tail"`,
		`"log-caption"`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs.js lost %q — the m10 polish keeps every selector and label", want)
		}
	}
	for _, want := range []string{
		`boot: "System startup"`,
		`proxy: "Web proxy"`,
		`registry: "Docker registry"`,
		`fs: "Shared folder"`,
		`net: "Model proxy"`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs.js lost the household label %q — describe-only labels stay verbatim", want)
		}
	}
}

// TestEmptyNoteSharesNoteMeasure pins the misc-feedback measure rule: the
// dashboard's empty-state sentence ships WITH .panel-note, so its measure
// stays the Task 8 rhythm (68ch) instead of growing its own one-off.
func TestEmptyNoteSharesNoteMeasure(t *testing.T) {
	for _, name := range []string{
		"js/views/dashboard.js", "js/views/files.js", "js/views/logs.js",
		"js/views/wizard.js", "js/views/server.js",
	} {
		src := readWebFile(t, name)
		for i, line := range strings.Split(src, "\n") {
			if !strings.Contains(line, "empty-note") {
				continue
			}
			if strings.Contains(line, "//") && !strings.Contains(line, "el(") {
				continue // comments naming the class are fine
			}
			if !strings.Contains(line, "panel-note") {
				t.Errorf("%s:%d builds an empty-note without panel-note — the empty-state measure must stay the shared Task 8 rhythm", name, i+1)
			}
		}
	}
}

// TestTask11CSSPolish pins the surface-scoped CSS the round adds: state dots,
// the accent-washed selected tile, the danger field border, the phone
// wizard sheet without its void, the files row columns + phone wrap, the
// lighter active log tab, the caption chip, the console leading, the
// palette's option rhythm, and the toast/feedback legibility set. Tokens
// only: no raw hex in any new block (the map below is the Task 11 inventory).
func TestTask11CSSPolish(t *testing.T) {
	css := mustReadCSS(t)

	// Wizard progress dots: a centered row of state dots, active on the
	// accent token with a quiet ring, completed muted.
	dots := cssBlock(t, css, ".wiz-dots {")
	for _, want := range []string{"display: flex", "justify-content: center", "gap"} {
		if !strings.Contains(dots, want) {
			t.Errorf(".wiz-dots lost %q — the progress row is a centered dot row now, not a string of glyphs", want)
		}
	}
	dot := cssBlock(t, css, ".wiz-dot {")
	if !strings.Contains(dot, "border-radius: 50%") {
		t.Errorf(".wiz-dot is not a circle")
	}
	dotActive := cssBlock(t, css, ".wiz-dot.is-active {")
	if !strings.Contains(dotActive, "var(--accent)") {
		t.Errorf(".wiz-dot.is-active does not use var(--accent) — the current step must read unmistakably")
	}
	dotDone := cssBlock(t, css, ".wiz-dot.is-done {")
	if !strings.Contains(dotDone, "var(--muted)") {
		t.Errorf(".wiz-dot.is-done does not use the muted token — completed steps stay quiet, never alarm-colored")
	}

	// Selected tile: accent border PLUS an accent-derived wash (the old
	// var(--surface) background was invisible against the sheet).
	sel := cssBlock(t, css, ".wiz-tile.is-selected {")
	if !strings.Contains(sel, "var(--accent)") {
		t.Errorf(".wiz-tile.is-selected lost the accent border — the selected tile must read selected")
	}
	if !strings.Contains(sel, "color-mix(in srgb, var(--accent)") {
		t.Errorf(".wiz-tile.is-selected has no token-derived accent wash — the selected background must be visible on both ramps")
	}
	// M-1 (fix round): engines without color-mix() drop the wash declaration
	// and keep the raised-surface fallback — so the fallback must EXIST and
	// ride BEFORE the color-mix line (later declaration wins where supported).
	// Without it an unsupported browser degrades to border-only.
	if !strings.Contains(sel, "background: var(--surface-raised);") {
		t.Errorf(".wiz-tile.is-selected has no background: var(--surface-raised) fallback — a pre-color-mix engine would render the selected tile border-only (M-1)")
	}
	if fb, wash := strings.Index(sel, "background: var(--surface-raised)"), strings.Index(sel, "color-mix(in srgb, var(--accent)"); fb < 0 || wash < 0 || fb > wash {
		t.Errorf(".wiz-tile.is-selected's fallback must sit BEFORE the color-mix wash — the wash is the later, preferred declaration; unsupported engines keep the raised surface (M-1)")
	}

	// Error coupling: the offending control's border goes to the danger
	// token, and it survives focus (the rule must outrank the accent focus
	// border, so the :focus companions are pinned too).
	errBorder := cssBlock(t, css, "input.has-error, select.has-error, textarea.has-error,")
	if !strings.Contains(errBorder, "var(--danger)") {
		t.Errorf("the has-error border rule does not use var(--danger) — m2 wants the FIELD highlighted, not only the line")
	}
	// The :focus companions must exist verbatim (equal specificity to the
	// accent focus border, later in the cascade): without them the error
	// highlight vanishes the moment the operator focuses the field to fix
	// it. cssBlock returns bodies only, so the selector half is pinned
	// against the raw stylesheet.
	if !strings.Contains(css, "input.has-error:focus, select.has-error:focus, textarea.has-error:focus { border-color: var(--danger); }") {
		t.Errorf("the has-error border rule has no :focus companions — the accent focus border would swallow the error highlight while typing")
	}
	// M-3 (fix round): the error rule rides AFTER the muted hover rule, so
	// an unfocused refused field keeps its red border under the pointer —
	// with the old order the equal-specificity input:hover rule greyed it
	// out. Moving the hover rule back above would regress this; the order
	// pin fails, not a screenshot.
	errAt := strings.Index(css, "input.has-error, select.has-error")
	hovAt := strings.Index(css, "input:hover, select:hover, textarea:hover")
	if errAt < 0 || hovAt < 0 || errAt < hovAt {
		t.Errorf("the has-error border rule no longer sits after input:hover — the pointer would grey out a refused field's red border (M-3)")
	}

	// Field labels legible: one step above the old 12px floor.
	label := cssBlock(t, css, ".field-label {")
	if px := cssPx(t, cssToken(t, label, "font-size")); px < 13 {
		t.Errorf(".field-label font-size = %vpx, want >= 13 — form labels carry the wizard's help hierarchy", px)
	}

	// The number input (Context window) joins the shared form rule: it used
	// to render as a bare UA box beside fully-styled selects.
	if !strings.Contains(css, `input[type="number"]`) {
		t.Errorf(`app.css has no input[type="number"] form rule — the wizard's Context window renders unstyled next to its selects`)
	}

	// Phone wizard sheet: content-hugging (no 500px void), nav still pins
	// via margin-top: auto whenever the sheet has free space. (braceBlock,
	// not mediaBlock: the balanced scan captures EXACTLY the @media block —
	// the I-1 fix round prefers it for the sweep map's exactness.)
	m640 := braceBlock(t, css, "@media (max-width: 640px)")
	sheetPhone := cssBlock(t, m640, ".overlay-sheet {")
	if strings.Contains(sheetPhone, "min-height") {
		t.Errorf("the 640px .overlay-sheet still demands min-height — step 1 strands a full screen of void (audit m4)")
	}
	if !strings.Contains(sheetPhone, "max-height") {
		t.Errorf("the 640px .overlay-sheet lost max-height — the sheet must stay viewport-bounded")
	}
	navPin := cssBlock(t, m640, ".overlay-sheet .wiz-nav {")
	if !strings.Contains(navPin, "margin-top: auto") {
		t.Errorf("the 640px .wiz-nav lost margin-top: auto — the pinned nav layout stays")
	}

	// Files rows: aligned columns (size right-aligned, tabular time) and a
	// wrapping phone row so a long guest-authored name never shreds.
	size := cssBlock(t, css, ".file-size {")
	if !strings.Contains(size, "min-width") || !strings.Contains(size, "text-align: right") {
		t.Errorf(".file-size is not an aligned column (min-width + text-align: right) — sizes must scan as a column (m9)")
	}
	when := cssBlock(t, css, ".file-time {")
	if !strings.Contains(when, "tabular-nums") {
		t.Errorf(".file-time lost tabular-nums — timestamps must align")
	}
	// Final re-review MIN-5/CAR-1 lockstep: the phone row is no longer a
	// wrapping flex row (the full-width name dropped the verbs onto the meta
	// line BELOW a wrapped name — shot 83-m07) but a TWO-COLUMN grid that
	// pins the verb group to the name row. The anti-shred contract stays:
	// the name column is minmax(0, 1fr) and the name keeps overflow-wrap:
	// anywhere, so a long guest-authored name wraps inside its column.
	rowPhone := cssBlock(t, m640, ".file-row {")
	if !strings.Contains(rowPhone, "display: grid") || !strings.Contains(rowPhone, "minmax(0, 1fr)") {
		t.Errorf("the 640px .file-row is not the two-column verb-attached grid — verbs detach from the name or the name shreds (MIN-5/CAR-1)")
	}
	namePhone := cssBlock(t, m640, ".file-name, .name-btn {")
	if !strings.Contains(namePhone, "grid-column: 1") {
		t.Errorf("the 640px name rule does not place the name in the wrapping column (grid-column 1)")
	}
	actionsPhone := cssBlock(t, m640, ".file-actions {")
	if !strings.Contains(actionsPhone, "grid-column: 2") || !strings.Contains(actionsPhone, "grid-row: 1") {
		t.Errorf("the 640px verb group is not pinned to the NAME row (grid column 2, row 1) — the verbs detach from the name (MIN-5/CAR-1)")
	}
	metaPhone := cssBlock(t, m640, ".file-meta {")
	if !strings.Contains(metaPhone, "grid-column: 1") || !strings.Contains(metaPhone, "grid-row: 2") {
		t.Errorf("the 640px meta pair is not placed under the name (grid column 1, row 2)")
	}

	// Logs: the active tab is a raised chip with an accent underline —
	// NOT the page's heaviest dark slab — and works on both ramps via
	// tokens. The INACTIVE tab is pinned by value (M-5 fix round): the old
	// conditional only fired on ink-without-muted, so a tab that dropped
	// --muted for another token — or painted ink plus something else —
	// slipped through.
	tab := cssBlock(t, css, ".log-tab {")
	if !strings.Contains(tab, "color: var(--muted)") {
		t.Errorf(".log-tab at rest is not color: var(--muted) — inactive tabs sit quiet under the active one (m10)")
	}
	tabActive := cssBlock(t, css, ".log-tab.is-active {")
	if strings.Contains(tabActive, "background: var(--ink)") {
		t.Errorf(".log-tab.is-active is still the ink slab (m10) — the active tab must not be the heaviest element on a light page")
	}
	for _, want := range []string{"var(--surface-raised)", "var(--accent)", "inset 0 -2px 0 var(--accent)"} {
		if !strings.Contains(tabActive, want) {
			t.Errorf(".log-tab.is-active lost %q — raised surface + accent underline, token-safe in both themes", want)
		}
	}
	// Final-review m6 lockstep: the caption STOPPED being a bordered mono
	// pill (it read as a second tab under the active one) and became quiet
	// caption text ("Source: boot"). The old pin demanded a border; the new
	// one demands the quiet treatment AND forbids the border coming back —
	// the fact stays (mono raw name + muted), the tab-shaped chrome may not.
	caption := cssBlock(t, css, ".log-caption {")
	for _, want := range []string{"var(--font-mono)", "var(--muted)"} {
		if !strings.Contains(caption, want) {
			t.Errorf(".log-caption lost %q — the raw source name must stay a quiet labeled fact (m10/m6)", want)
		}
	}
	if strings.Contains(caption, "border") {
		t.Errorf(".log-caption carries a border again — the bordered mono pill read as a second tab under the active one (final-review m6)")
	}
	if strings.Contains(caption, "border-radius") || strings.Contains(caption, "padding") {
		t.Errorf(".log-caption carries pill chrome again — the caption is quiet text, not a tab-shaped chip (final-review m6)")
	}
	block := cssBlock(t, css, ".log-block {")
	if px := cssPx(t, cssToken(t, block, "font-size")); px < 13 {
		t.Errorf(".log-block font-size = %vpx, want >= 13 — the console is the page's content", px)
	}
	if lh, err := parseLeading(cssToken(t, block, "line-height")); err != nil || lh < 1.5 {
		t.Errorf(".log-block line-height = %q, want >= 1.5 — the console needs real leading", cssToken(t, block, "line-height"))
	}
	sideGroup := cssBlock(t, css, ".sb-side-group {")
	if !strings.Contains(sideGroup, "display: flex") || !strings.Contains(sideGroup, "gap") {
		t.Errorf(".sb-side-group is not a flex row — the header's right cluster needs its gap")
	}

	// Palette: option rhythm (padding + breath), active emphasis on the
	// pinned accent pair, centered empty state, roomier list/group chrome.
	list := cssBlock(t, css, ".palette-list {")
	if !strings.Contains(list, "overflow-y: auto") {
		t.Errorf(".palette-list lost its internal scroll")
	}
	if pad := cssToken(t, list, "padding"); pad != "8px" {
		t.Errorf(".palette-list padding = %q, want 8px — the list breathes", pad)
	}
	option := cssBlock(t, css, ".palette-option {")
	if px := cssPx(t, strings.Fields(cssToken(t, option, "padding"))[0]); px < 10 {
		t.Errorf(".palette-option padding = %q, want >= 10px vertical — options need scannable room (m9)", cssToken(t, option, "padding"))
	}
	optGap := cssBlock(t, css, ".palette-option + .palette-option {")
	if !strings.Contains(optGap, "margin-top") {
		t.Errorf(".palette-option + .palette-option has no breath between rows")
	}
	optActive := cssBlock(t, css, ".palette-option.is-active {")
	for _, want := range []string{"background: var(--accent)", "color: var(--accent-ink)", "font-weight: 600"} {
		if !strings.Contains(optActive, want) {
			t.Errorf(".palette-option.is-active lost %q — the active option rides the pinned AA pair with emphasis", want)
		}
	}
	empty := cssBlock(t, css, ".palette-empty {")
	if !strings.Contains(empty, "text-align: center") {
		t.Errorf(".palette-empty is not centered — the honest empty state should own its box")
	}
	if !strings.Contains(empty, "var(--muted)") {
		t.Errorf(".palette-empty lost the muted token")
	}

	// Misc feedback: the toast carries ink, a measure and real leading; the
	// result/error lines get leading; the progress bar grows a hair.
	toast := cssBlock(t, css, ".toast {")
	for _, want := range []string{"color: var(--ink)", "line-height", "max-width"} {
		if !strings.Contains(toast, want) {
			t.Errorf(".toast lost %q — a transient line must be legible and bounded in both themes", want)
		}
	}
	for _, opener := range []string{".result-line {", ".error-line {"} {
		if lh := cssToken(t, cssBlock(t, css, opener), "line-height"); lh != "1.5" {
			t.Errorf("%s line-height = %q, want 1.5 — feedback lines need the note rhythm", opener, lh)
		}
	}
	prog := cssBlock(t, css, ".progress {")
	if h := cssToken(t, prog, "height"); h != "10px" {
		t.Errorf(".progress height = %q, want 10px — the bar reads as a bar, not a hairline", h)
	}

	// No raw hex anywhere in the Task 11 blocks: the token ramp is the only
	// palette (rgba tints are the allowed chrome). I-1 (fix round): the map
	// covers EVERY Task 11 block that carries color — including the new
	// .log-tab:hover state — plus the changed-but-colorless chrome
	// (.palette-search/.palette-group/.palette-group-label/.files-toolbar),
	// so a future raw hex anywhere in them fails here instead of in review.
	tabHover := cssBlock(t, css, ".log-tab:hover {")
	palSearch := cssBlock(t, css, ".palette-search {")
	palGroup := cssBlock(t, css, ".palette-group {")
	palGroupLabel := cssBlock(t, css, ".palette-group-label {")
	filesToolbar := cssBlock(t, css, ".files-toolbar {")
	for name, blk := range map[string]string{
		".wiz-dots":                         dots,
		".wiz-dot":                          dot,
		".wiz-dot.is-active":                dotActive,
		".wiz-dot.is-done":                  dotDone,
		".wiz-tile.is-selected":             sel,
		"has-error border":                  errBorder,
		".field-label":                      label,
		".overlay-sheet (640px)":            sheetPhone,
		".overlay-sheet .wiz-nav (640px)":   navPin,
		".file-size":                        size,
		".file-time":                        when,
		".file-row (640px)":                 rowPhone,
		".file-name, .name-btn (640px)":     namePhone,
		".file-actions (640px)":             actionsPhone,
		".file-meta (640px)":                metaPhone,
		".file-meta":                        cssBlock(t, css, ".file-meta {"),
		".log-tab":                          tab,
		".log-tab:hover":                    tabHover,
		".log-tab.is-active":                tabActive,
		".log-caption":                      caption,
		".log-block":                        block,
		".sb-side-group":                    sideGroup,
		".palette-list":                     list,
		".palette-search":                   palSearch,
		".palette-group":                    palGroup,
		".palette-group-label":              palGroupLabel,
		".palette-option":                   option,
		".palette-option + .palette-option": optGap,
		".palette-option.is-active":         optActive,
		".palette-empty":                    empty,
		".files-toolbar":                    filesToolbar,
		".toast":                            toast,
		".result-line":                      cssBlock(t, css, ".result-line {"),
		".error-line":                       cssBlock(t, css, ".error-line {"),
		".progress":                         prog,
		"@media (max-width: 640px)":         m640,
	} {
		if strings.Contains(blk, "#") {
			t.Errorf("%s uses a raw hex color — the Task 11 surfaces stay on the token ramp", name)
		}
	}
}

// parseLeading parses a unitless line-height into a float.
func parseLeading(v string) (float64, error) {
	return strconv.ParseFloat(strings.TrimSpace(v), 64)
}
