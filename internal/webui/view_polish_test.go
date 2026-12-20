package webui

// Task 3.3 view-polish pins (plan §1.8 / task-3.3 brief): the dashboard and
// sandbox pages keep their copy/class contracts while the Homebase design
// system lands on their surfaces. These are STATIC pins over the embedded
// sources — they fail at commit time when a surface drifts away from the
// "warm precision, dark-first" direction (or loses its state hook, stagger,
// or reduced-motion discipline). Runtime behaviour stays in tests/browser.
//
// Rules honoured here: no brittle full-hex colours (semantic tokens and
// relationships only), no new color tokens required, existing tests are not
// weakened (color_contract_test / assistant_contract_test keep pinning what
// they pinned before).

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// cssPx parses a "NNpx" declaration value into a float.
func cssPx(t *testing.T, v string) float64 {
	t.Helper()
	v = strings.TrimSpace(v)
	if !strings.HasSuffix(v, "px") {
		t.Fatalf("expected a px value, got %q", v)
	}
	n, err := strconv.ParseFloat(strings.TrimSuffix(v, "px"), 64)
	if err != nil {
		t.Fatalf("parse px value %q: %v", v, err)
	}
	return n
}

// TestDashboardCardStateClass pins the two class hooks Task 3.3 adds to
// dashboard.js: the running card carries is-running (the CSS state cue keys
// off it) and the empty-state sentence carries empty-note. The copy stays
// verbatim ("No sandboxes yet.") and the XSS house rule (el()/textContent
// only) is re-checked for this view — the Task 3.2 open.href same-tab pin
// lives in assistant_contract_test and is deliberately not duplicated here.
func TestDashboardCardStateClass(t *testing.T) {
	dash := readWebFile(t, "js/views/dashboard.js")
	for _, want := range []string{
		`el("section", "card card-dash" + (running ? " is-running" : ""))`,
		`el("p", "panel-note empty-note", "No sandboxes yet.")`,
	} {
		if !strings.Contains(dash, want) {
			t.Errorf("dashboard.js lost %q — the card state class / empty-note hook drives the Task 3.3 CSS", want)
		}
	}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`innerHTML\s*[+]?:?=`),
		regexp.MustCompile(`insertAdjacentHTML\s*\(`),
		regexp.MustCompile(`outerHTML\s*[+]?:?=`),
		regexp.MustCompile(`document\.write\s*\(`),
	} {
		if re.MatchString(dash) {
			t.Errorf("dashboard.js contains banned DOM-injection pattern %q — build DOM with el()/textContent only", re.String())
		}
	}
}

// TestDashboardCSSPolish pins the dashboard half of the §1.8 direction: the
// editorial page-title scale + cobalt signature rule, the running-card state
// cue on the healthy-green token, the quiet status pill, the oversized CTA
// and dashed ghost tile geometry, and the stagger + reduced-motion contract
// (existing disables intact, new press transforms neutralized).
func TestDashboardCSSPolish(t *testing.T) {
	css := mustReadCSS(t)

	// Page title: display scale (>=28px) with tight NEGATIVE tracking, plus
	// the one deliberate typographic device — a short cobalt signature bar.
	title := cssBlock(t, css, ".page-title {")
	if px := cssPx(t, cssToken(t, title, "font-size")); px < 28 {
		t.Errorf(".page-title font-size = %vpx, want >= 28 — the hero heading carries the page", px)
	}
	if ls := cssToken(t, title, "letter-spacing"); !strings.HasPrefix(ls, "-") {
		t.Errorf(".page-title letter-spacing %q is not negative — the display heading needs tight tracking", ls)
	}
	after := cssBlock(t, css, ".page-title::after {")
	if !strings.Contains(after, "background: var(--accent)") {
		t.Errorf(".page-title::after does not paint the cobalt signature rule (background: var(--accent))")
	}

	// Running state cue: the healthy-green token, not an ad-hoc colour.
	running := cssBlock(t, css, ".card-dash.is-running {")
	if !strings.Contains(running, "var(--status-live)") {
		t.Errorf(".card-dash.is-running does not use var(--status-live) — the running cue must stay the green health token")
	}

	// Status pill: hairline border + pill radius on a raised surface.
	meta := cssBlock(t, css, ".dash-meta {")
	if !strings.Contains(meta, "border: 1px solid var(--line)") {
		t.Errorf(".dash-meta lost its hairline border (border: 1px solid var(--line)) — the status reads as a pill, not floating type")
	}
	if !strings.Contains(meta, "border-radius: var(--radius-pill)") {
		t.Errorf(".dash-meta lost its pill radius (border-radius: var(--radius-pill))")
	}
	metaRun := cssBlock(t, css, ".dash-meta.is-running {")
	if !strings.Contains(metaRun, "var(--status-live)") {
		t.Errorf(".dash-meta.is-running does not use var(--status-live)")
	}

	// Oversized CTA + ghost tile geometry.
	open := cssBlock(t, css, ".btn-open {")
	if !strings.Contains(open, "width: 100%") {
		t.Errorf(".btn-open is not full-width — the Open assistant CTA is the card's one filled action")
	}
	if !strings.Contains(open, "padding") {
		t.Errorf(".btn-open lost its padding")
	}
	ghost := cssBlock(t, css, ".dash-ghost {")
	if !strings.Contains(ghost, "dashed") {
		t.Errorf(".dash-ghost lost its dashed border — the new-sandbox tile must read as an empty slot")
	}
	if px := cssPx(t, cssToken(t, ghost, "min-height")); px < 160 {
		t.Errorf(".dash-ghost min-height = %vpx, want >= 160 — the tile matches the card scale", px)
	}

	// Stagger: 20ms steps (under the 30ms budget), delays still present.
	step2 := cssBlock(t, css, ".grid > .card:nth-child(2) {")
	d2 := cssToken(t, step2, "animation-delay")
	step3 := cssBlock(t, css, ".grid > .card:nth-child(3) {")
	d3 := cssToken(t, step3, "animation-delay")
	if d2 != "20ms" {
		t.Errorf(".grid > .card:nth-child(2) animation-delay = %q, want 20ms", d2)
	}
	if d3 != "40ms" {
		t.Errorf(".grid > .card:nth-child(3) animation-delay = %q, want 40ms", d3)
	}
	p2 := strings.TrimSuffix(d2, "ms")
	p3 := strings.TrimSuffix(d3, "ms")
	f2, _ := strconv.ParseFloat(p2, 64)
	f3, _ := strconv.ParseFloat(p3, 64)
	if step := f3 - f2; step >= 30 || step <= 0 {
		t.Errorf("stagger step = %vms — must be positive and under the 30ms per-card budget", step)
	}

	// Reduced motion: the old disables stay, and the new press transforms
	// (buttons / Open CTA / ghost tile) are neutralized too.
	i := strings.Index(css, "@media (prefers-reduced-motion: reduce)")
	if i < 0 {
		t.Fatalf("app.css has no @media (prefers-reduced-motion: reduce) block")
	}
	section := css[i:]
	for _, want := range []string{
		"transition: none", "animation: none", "scroll-behavior: auto",
		"transform: none", ".btn-open:active:not(:disabled)", ".dash-ghost:active",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("prefers-reduced-motion block lost %q — every new motion affordance must collapse for reduced-motion users", want)
		}
	}
}

// TestSandboxCSSPolish pins the sandbox page half: the hero band header, the
// square back control, the status pill, the danger-group separation, the
// cobalt activity edge on the job strip, and the files/logs row polish —
// all with existing tokens only.
func TestSandboxCSSPolish(t *testing.T) {
	css := mustReadCSS(t)

	head := cssBlock(t, css, ".sb-head {")
	for _, want := range []string{
		"background: var(--surface)",
		"border: 1px solid var(--line)",
		"border-radius: var(--radius-card)",
		"padding",
		"box-shadow",
	} {
		if !strings.Contains(head, want) {
			t.Errorf(".sb-head lost %q — the sandbox header is a surface hero band now", want)
		}
	}

	name := cssBlock(t, css, ".sb-name {")
	if px := cssPx(t, cssToken(t, name, "font-size")); px < 20 {
		t.Errorf(".sb-name font-size = %vpx, want >= 20 — the sandbox name is the page's hero type", px)
	}

	status := cssBlock(t, css, ".sb-status {")
	if !strings.Contains(status, "border: 1px solid var(--line)") {
		t.Errorf(".sb-status lost its hairline border (pill treatment)")
	}
	if !strings.Contains(status, "border-radius: var(--radius-pill)") {
		t.Errorf(".sb-status lost its pill radius")
	}
	statusRun := cssBlock(t, css, ".sb-status.is-running {")
	if !strings.Contains(statusRun, "var(--status-live)") {
		t.Errorf(".sb-status.is-running does not use var(--status-live) — the browser suite queries this exact selector")
	}

	// Back control: a quiet square icon button (hairline border, equal
	// width/height), not a floating arrow glyph.
	back := cssBlock(t, css, ".back-link {")
	if !strings.Contains(back, "border: 1px solid var(--line)") {
		t.Errorf(".back-link lost its hairline border — it is a square icon control now")
	}
	w := cssPx(t, cssToken(t, back, "width"))
	h := cssPx(t, cssToken(t, back, "height"))
	if w != h {
		t.Errorf(".back-link is not square: %vpx x %vpx", w, h)
	}

	// Management cards keep their padding; the danger group keeps its real
	// hairline separation (margin + padding + border-top).
	mgmt := cssBlock(t, css, ".mgmt-card {")
	if !strings.Contains(mgmt, "padding") {
		t.Errorf(".mgmt-card lost its padding")
	}
	danger := cssBlock(t, css, ".mgmt-danger {")
	if !strings.Contains(danger, "border-top: 1px solid var(--line)") {
		t.Errorf(".mgmt-danger lost its border-top hairline — the destructive group separation is semantic")
	}

	// Job strip: quiet cobalt activity edge (progress = active), on top of
	// the existing surface/border/shadow treatment.
	strip := cssBlock(t, css, ".job-strip {")
	if !strings.Contains(strip, "border-left: 3px solid var(--accent)") {
		t.Errorf(".job-strip lost the cobalt activity edge (border-left: 3px solid var(--accent))")
	}

	// Files rows: subtle hover affordance on a raised surface.
	frow := cssBlock(t, css, ".file-row:hover {")
	if !strings.Contains(frow, "background: var(--surface-raised)") {
		t.Errorf(".file-row:hover does not use var(--surface-raised)")
	}

	// Log tabs / tail keep their contracts with the refined rhythm.
	tabs := cssBlock(t, css, ".log-tab {")
	if !strings.Contains(tabs, "padding") {
		t.Errorf(".log-tab lost its padding")
	}
	tail := cssBlock(t, css, ".logs-tail {")
	if !strings.Contains(tail, "max-height") {
		t.Errorf(".logs-tail lost its max-height — the tail block scrolls internally")
	}
}

// TestDesignSystemFoundationCSS pins the Task 8 design-system foundations:
// the textarea primitive (the Global-instructions editor must stop rendering
// as a bare UA box), the button-hierarchy floor (.btn-quiet), the modal
// sizing rhythm (480px confirm / 720px wide, 24px pad, 18px heading,
// wrapping action row with the quiet verb pushed left, one consistent
// breath between body children), the inline checkbox/radio row (.field-check
// keeps the label.field + .field-label anatomy the browser harness queries),
// the readable notice prose (.notice-fixed in the UI font, collapsible
// .notice-details), the service-row contrast set (audit m12: a muted neutral
// state, green for running, --danger ONLY for .is-bad — no muddy maroon on
// dark), and the card/field/note rhythm. Every rule stays on the existing
// token ramp: no new color tokens, no raw hex in any new/changed block.
func TestDesignSystemFoundationCSS(t *testing.T) {
	css := mustReadCSS(t)

	// Textarea primitive: the same form rule as the text inputs.
	ta := cssBlock(t, css, "textarea {")
	for _, want := range []string{
		"font: inherit",
		"width: 100%",
		"background: var(--surface)",
		"color: var(--ink)",
		"border: 1px solid var(--line)",
		"border-radius: var(--radius-btn)",
		"resize: vertical",
	} {
		if !strings.Contains(ta, want) {
			t.Errorf("textarea lost %q — the instructions editor must match the input form rule", want)
		}
	}
	if px := cssPx(t, cssToken(t, ta, "min-height")); px < 96 {
		t.Errorf("textarea min-height = %vpx, want >= 96 — the editor needs real room", px)
	}
	taFocus := cssBlock(t, css, "textarea:focus {")
	if !strings.Contains(taFocus, "border-color: var(--accent)") {
		t.Errorf("textarea:focus does not paint the accent border — keyboard focus on the editor must stay visible")
	}
	taPh := cssBlock(t, css, "textarea::placeholder {")
	if !strings.Contains(taPh, "var(--muted)") {
		t.Errorf("textarea::placeholder does not use the muted token")
	}

	// Button hierarchy floor: a borderless quiet text action under outline
	// and primary (Reset-to-default and friends).
	quiet := cssBlock(t, css, ".btn-quiet {")
	if !strings.Contains(quiet, "color: var(--muted)") {
		t.Errorf(".btn-quiet does not use the muted ink — a quiet action must sit below outline weight")
	}
	if !strings.Contains(quiet, "background: transparent") {
		t.Errorf(".btn-quiet is not transparent — it must not read as a filled or outlined control")
	}
	quietHover := cssBlock(t, css, ".btn-quiet:hover")
	if !strings.Contains(quietHover, "color: var(--ink)") {
		t.Errorf(".btn-quiet:hover does not acknowledge the pointer with ink")
	}

	// Modal sizing rhythm.
	modal := cssBlock(t, css, ".modal {")
	if px := cssPx(t, cssToken(t, modal, "max-width")); px != 480 {
		t.Errorf(".modal max-width = %vpx, want 480 — the confirm dialog measure", px)
	}
	if px := cssPx(t, cssToken(t, modal, "padding")); px != 24 {
		t.Errorf(".modal padding = %vpx, want 24 — the dialog frame breathes", px)
	}
	head := cssBlock(t, css, ".modal .card-title {")
	if px := cssPx(t, cssToken(t, head, "font-size")); px < 17 {
		t.Errorf(".modal .card-title font-size = %vpx, want >= 17 — a dialog heading outranks card titles", px)
	}
	wide := cssBlock(t, css, ".modal.modal-wide {")
	if px := cssPx(t, cssToken(t, wide, "max-width")); px != 720 {
		t.Errorf(".modal.modal-wide max-width = %vpx, want 720 — the wide confirm measure", px)
	}
	actions := cssBlock(t, css, ".modal-actions {")
	if !strings.Contains(actions, "flex-wrap: wrap") {
		t.Errorf(".modal-actions does not wrap — a three-verb row must survive narrow dialogs")
	}
	if gap := cssToken(t, actions, "gap"); gap != "10px" {
		t.Errorf(".modal-actions gap = %q, want 10px", gap)
	}
	quietPush := cssBlock(t, css, ".modal-actions .btn-quiet {")
	if !strings.Contains(quietPush, "margin-right: auto") {
		t.Errorf(".modal-actions .btn-quiet is not pushed left (margin-right: auto) — the quiet verb separates from the commit pair")
	}
	bodyRule := cssBlock(t, css, ".modal .modal-body > * + * {")
	if !strings.Contains(bodyRule, "margin-top: 12px") {
		t.Errorf(".modal .modal-body > * + * lost its 12px rhythm — stacked notes/fields need one consistent breath")
	}
	// Regression pins for the gallery-found dialog defects (Task 8 review,
	// Important): a dialog taller than the viewport must scroll INSIDE its
	// frame — without the guard the flex centring clips its own heading and
	// action row off both edges (the health dialog regressed to exactly
	// that). Both the vh fallback and the dvh bound are part of the fix.
	if !strings.Contains(modal, "max-height: calc(100vh - 32px)") ||
		!strings.Contains(modal, "max-height: calc(100dvh - 32px)") {
		t.Errorf(".modal lost its viewport-bounded max-height (calc(100vh/100dvh - 32px)) — a tall dialog clips its own heading and action row")
	}
	if !strings.Contains(modal, "overflow-y: auto") {
		t.Errorf(".modal lost overflow-y: auto — a dialog taller than the viewport must scroll inside its frame")
	}
	// The body floor keeps a long wrapping child (a note, a row) from
	// forcing the dialog wider than its backdrop.
	bodyBox := cssBlock(t, css, ".modal-body {")
	if !strings.Contains(bodyBox, "min-width: 0") {
		t.Errorf(".modal-body lost min-width: 0 — a long wrapping child would force the dialog past the backdrop")
	}
	// Contiguous hairline list guard: consecutive detail rows must NOT take
	// the block rhythm, or the hairline separators float and the health
	// dialog grows past the viewport.
	rowGap := cssBlock(t, css, ".modal .modal-body > .detail-row + .detail-row {")
	if !strings.Contains(rowGap, "margin-top: 0") {
		t.Errorf(".modal .modal-body > .detail-row + .detail-row lost margin-top: 0 — the contiguous hairline list must stay contiguous")
	}
	// One coherent breath: a field sheds its own 14px margins inside the
	// dialog body, so every gap between direct children collapses to the
	// same 12px (a field keeping 14px would double-space against the
	// rhythm: 12px after a note, 14px between two fields).
	fieldGap := cssBlock(t, css, ".modal .modal-body > .field {")
	if !strings.Contains(fieldGap, "margin: 0") {
		t.Errorf(".modal .modal-body > .field lost margin: 0 — stacked fields double-space against the 12px body rhythm")
	}
	// The rhythm must SURVIVE that zeroing: a field that follows anything
	// takes the same 12px top gap. Equal specificity to the zeroing above,
	// so source order is the cascade — the sequencing rule must stay AFTER
	// the blanket zeroing, or stacked modal fields collapse to 0px (the
	// re-review's regression). A bare `margin: 0` returning fails here.
	seqRule := cssBlock(t, css, ".modal .modal-body > * + .field {")
	if !strings.Contains(seqRule, "margin-top: 12px") {
		t.Errorf(".modal .modal-body > * + .field lost margin-top: 12px — stacked modal fields collapse against the field zeroing rule")
	}
	if strings.Index(css, ".modal .modal-body > * + .field {") < strings.Index(css, ".modal .modal-body > .field {") {
		t.Errorf(".modal .modal-body > * + .field must come AFTER .modal .modal-body > .field — equal specificity means source order is the cascade")
	}

	// Inline checkbox/radio row: control and label on one line, the
	// label.field + .field-label anatomy intact for the browser harness.
	fc := cssBlock(t, css, ".field-check {")
	for _, want := range []string{"display: flex", "align-items: center", "gap: 10px"} {
		if !strings.Contains(fc, want) {
			t.Errorf(".field-check lost %q — the checkbox and its label must sit on one line", want)
		}
	}
	fcInput := cssBlock(t, css, ".field-check input {")
	if !strings.Contains(fcInput, "flex: none") {
		t.Errorf(".field-check input is not flex:none — the control must keep its size in the row")
	}
	fcLabel := cssBlock(t, css, ".field-check .field-label {")
	if !strings.Contains(fcLabel, "margin: 0") {
		t.Errorf(".field-check .field-label keeps its block margin — the inline row needs margin: 0")
	}

	// Readable notice prose: UI font (never a mono wall), bounded scroll.
	notice := cssBlock(t, css, ".notice-fixed {")
	if !strings.Contains(notice, "font-family: var(--font-ui)") {
		t.Errorf(".notice-fixed does not set font-family: var(--font-ui) — the fixed notice is prose, not code")
	}
	if strings.Contains(notice, "--font-mono") {
		t.Errorf(".notice-fixed rides the mono stack — the read-only notice must read as prose")
	}
	if px := cssPx(t, cssToken(t, notice, "font-size")); px < 13 {
		t.Errorf(".notice-fixed font-size = %vpx, want >= 13", px)
	}
	// The rgba idioms are LOCKED, not exempted: the notice's border tint is
	// the pre-existing idiom, the img-row hover wash matches the file's
	// existing rgba pattern (the brief allows rgba chrome, never raw hex).
	if !strings.Contains(notice, "border: 1px solid rgba(127, 127, 127, 0.25)") {
		t.Errorf(".notice-fixed border tint drifted from the pre-existing rgba(127, 127, 127, 0.25) idiom")
	}
	imgRowHover := cssBlock(t, css, ".img-row:hover {")
	if !strings.Contains(imgRowHover, "background: rgba(127, 127, 127, 0.08)") {
		t.Errorf(".img-row:hover wash drifted from the pinned rgba(127, 127, 127, 0.08) idiom")
	}
	lh, err := strconv.ParseFloat(cssToken(t, notice, "line-height"), 64)
	if err != nil || lh < 1.5 {
		t.Errorf(".notice-fixed line-height = %q, want a number >= 1.5 — prose needs real leading", cssToken(t, notice, "line-height"))
	}
	details := cssBlock(t, css, ".notice-details {")
	if !strings.Contains(details, "border: 1px solid var(--line)") {
		t.Errorf(".notice-details lost its hairline frame (border: 1px solid var(--line)) — the collapsible notice needs a frame, not border: 0")
	}
	summary := cssBlock(t, css, ".notice-details summary {")
	if !strings.Contains(summary, "cursor: pointer") {
		t.Errorf(".notice-details summary lost its pointer affordance")
	}

	// Service-row contrast (audit m12): neutral states read muted, running
	// reads the green token, --danger ONLY for .is-bad; the name stays ink.
	state := cssBlock(t, css, ".detail-state {")
	if !strings.Contains(state, "color: var(--muted)") {
		t.Errorf(".detail-state does not use the muted token for neutral states — exited/created must not read as danger")
	}
	if !strings.Contains(cssBlock(t, css, ".detail-state.is-ok {"), "var(--status-live)") {
		t.Errorf(".detail-state.is-ok does not use var(--status-live)")
	}
	if !strings.Contains(cssBlock(t, css, ".detail-state.is-bad {"), "var(--danger)") {
		t.Errorf(".detail-state.is-bad does not use var(--danger)")
	}
	if !strings.Contains(cssBlock(t, css, ".detail-name {"), "color: var(--ink)") {
		t.Errorf(".detail-name does not pin the ink token — the row's subject must stay the strongest type")
	}
	if !strings.Contains(cssBlock(t, css, ".detail-help {"), "var(--muted)") {
		t.Errorf(".detail-help does not use the muted token")
	}

	// Card/field/note rhythm.
	if px := cssPx(t, cssToken(t, cssBlock(t, css, ".card {"), "padding")); px != 20 {
		t.Errorf(".card padding = %vpx, want 20 — the card frame breathes", px)
	}
	if gap := cssToken(t, cssBlock(t, css, ".mgmt {"), "gap"); gap != "14px" {
		t.Errorf(".mgmt gap = %q, want 14px", gap)
	}
	mgmtCard := cssBlock(t, css, ".mgmt-card {")
	if !strings.Contains(mgmtCard, "gap: 16px") {
		t.Errorf(".mgmt-card gap = missing 16px — icon/text/actions need room")
	}
	if !strings.Contains(mgmtCard, "padding: 18px 20px") {
		t.Errorf(".mgmt-card lost its 18px 20px padding")
	}
	if !strings.Contains(cssBlock(t, css, ".field-label {"), "font-weight: 600") {
		t.Errorf(".field-label is not 600 — field labels carry the form's hierarchy")
	}
	note := cssBlock(t, css, ".panel-note {")
	if lh := cssToken(t, note, "line-height"); lh != "1.5" {
		t.Errorf(".panel-note line-height = %q, want 1.5", lh)
	}
	if measure := cssToken(t, note, "max-width"); measure != "68ch" {
		t.Errorf(".panel-note max-width = %q, want 68ch — the note measure keeps prose readable", measure)
	}
	imgRow := cssBlock(t, css, ".img-row {")
	pad := cssToken(t, imgRow, "padding")
	if px := cssPx(t, strings.Fields(pad)[0]); px < 6 {
		t.Errorf(".img-row padding = %q, want a comfortable target (first value >= 6px)", pad)
	}

	// No raw hex anywhere in the new/changed blocks: the token ramp is the
	// only palette (rgba tints are the allowed chrome). The map is the full
	// Task 8 inventory — every block this task added or changed, including
	// the hover/focus/state companions and the guard rules (review fix
	// round 1: an earlier sweep omitted them).
	for name, block := range map[string]string{
		"textarea":                    ta,
		"textarea:focus":              taFocus,
		"textarea::placeholder":       taPh,
		".btn-quiet":                  quiet,
		".btn-quiet:hover":            quietHover,
		".modal":                      modal,
		".modal .card-title":          head,
		".modal.modal-wide":           wide,
		".modal-body":                 bodyBox,
		".modal .modal-body > * + *":  bodyRule,
		".modal .modal-body > .field": fieldGap,
		".modal .modal-body > .detail-row + .detail-row": rowGap,
		".modal .modal-body > * + .field":                seqRule,
		".modal-actions":                                 actions,
		".modal-actions .btn-quiet":                      quietPush,
		".field-check":                                   fc,
		".field-check input":                             fcInput,
		".field-check .field-label":                      fcLabel,
		".notice-fixed":                                  notice,
		".notice-details":                                details,
		".notice-details summary":                        summary,
		".notice-details[open] summary":                  cssBlock(t, css, ".notice-details[open] summary {"),
		".notice-details .notice-fixed":                  cssBlock(t, css, ".notice-details .notice-fixed {"),
		".detail-state":                                  state,
		".detail-state.is-ok":                            cssBlock(t, css, ".detail-state.is-ok {"),
		".detail-state.is-bad":                           cssBlock(t, css, ".detail-state.is-bad {"),
		".detail-name":                                   cssBlock(t, css, ".detail-name {"),
		".detail-help":                                   cssBlock(t, css, ".detail-help {"),
		".card":                                          cssBlock(t, css, ".card {"),
		".card-desc":                                     cssBlock(t, css, ".card-desc {"),
		".detail-row":                                    cssBlock(t, css, ".detail-row {"),
		".mgmt":                                          cssBlock(t, css, ".mgmt {"),
		".mgmt-danger":                                   cssBlock(t, css, ".mgmt-danger {"),
		".mgmt-card":                                     mgmtCard,
		".field-label":                                   cssBlock(t, css, ".field-label {"),
		".panel-note":                                    note,
		".img-row":                                       imgRow,
		".img-row:hover":                                 cssBlock(t, css, ".img-row:hover {"),
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 8 foundations stay on the token ramp", name)
		}
	}
}
