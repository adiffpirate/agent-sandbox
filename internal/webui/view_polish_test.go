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
