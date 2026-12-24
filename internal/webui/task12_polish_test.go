package webui

// Task 12 static pins: assistant route polish (audit m5 + the dock/veil
// polish round). Static contract over the embedded sources — they fail at
// commit time when the state cards lose the sandbox name / status glyph,
// the gear loses its tooltip, or the loading veil loses its calm animation
// or its reduced-motion collapse. Runtime behaviour stays in tests/browser
// (the stopped/missing name lines + the veil snapshot ride
// TestHomebaseAssistant; the gallery walks the shots).
//
// Rules honoured here: no brittle full-hex colours (semantic tokens and
// relationships only), no new color tokens, no raw hex in any new/changed
// block (the sweep map below is the Task 12 inventory), existing tests are
// not weakened.

import (
	"strings"
	"testing"
)

// TestAssistantStateCardPolish pins the m5 half: the stopped/missing/no-port
// card names the sandbox when it resolves, carries a subtle status glyph
// from the EXISTING inline sprite, and keeps every pinned sentence/label/
// href/heading verbatim — the polish reorganizes the card AROUND the pins,
// never over them.
func TestAssistantStateCardPolish(t *testing.T) {
	js := readWebFile(t, "js/views/assistant.js")

	// The card builder: glyph tile + heading + name line + reason + back.
	if !strings.Contains(js, "function stateCard(state) {") {
		t.Fatalf("js/views/assistant.js lost stateCard() (the pin anchor for the m5 structure)")
	}
	card := jsSlice(t, js, "function stateCard(state) {", "\n  }")

	// The status glyph: existing sprite symbols ONLY (no new assets), and
	// the tile is decorative (aria-hidden — heading + reason carry the
	// meaning). missing -> warning, stopped/no-port -> cpu.
	for _, want := range []string{
		`el("div", "icon-tile assistant-state-icon")`,
		`tile.setAttribute("aria-hidden", "true")`,
		`svgIcon(state === "missing" ? "warning" : "cpu")`,
		`card.appendChild(tile);`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("stateCard lost %q — the card needs its subtle status glyph from the existing sprite (m5)", want)
		}
	}

	// The name line: quiet subtitle naming WHICH sandbox the card means,
	// gated on the sandbox resolving (a missing sandbox has no name — the
	// honest sentence stands alone there).
	if !strings.Contains(card, `el("p", "assistant-state-name", sb.name)`) {
		t.Errorf("stateCard has no .assistant-state-name line — the card must name the sandbox it means (m5)")
	}
	iResolve := strings.Index(card, "resolveSandbox()")
	iName := strings.Index(card, `el("p", "assistant-state-name"`)
	if iResolve < 0 || iName < 0 || iResolve > iName {
		t.Errorf("stateCard does not resolve the sandbox before the name line (offsets %d/%d) — an unresolved sandbox must not name anything", iResolve, iName)
	}
	// The name line sits INSIDE the resolution guard: the guard itself is
	// pinned (a dropped guard would pass a Contains-only pin), and nothing
	// between the guard's opening brace and the name line may close it.
	iGuard := strings.Index(card, "if (sb && sb.name) {")
	if iGuard < 0 {
		t.Errorf("stateCard lost the `if (sb && sb.name)` guard — the name line must render ONLY when the sandbox resolves (m5)")
	} else if iName < 0 || iGuard > iName {
		t.Errorf("stateCard's name line does not sit inside the resolution guard (offsets %d/%d)", iGuard, iName)
	} else if strings.Contains(card[iGuard:iName], "}") {
		t.Errorf("stateCard's name line escaped the resolution guard — the guard closes before the name line renders")
	}

	// The pins the polish reorganizes but never moves: heading, the three
	// reason sentences, the back labels/hrefs (the contract suite pins them
	// too; this keeps the m5 round honest at the builder itself).
	for _, want := range []string{
		`el("h1", null, "Assistant")`,
		"That sandbox was not found.",
		"This sandbox is not running. Start it to open the assistant.",
		"This sandbox has no assistant web address yet. Try again after restarting it.",
		"Back to sandboxes",
		"Back to sandbox",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js lost copy %q — the m5 polish keeps every pinned string verbatim", want)
		}
	}

	// The glyph symbols exist exactly once in the sprite (a missing or
	// duplicated symbol renders an empty tile).
	html := readWebFile(t, "index.html")
	for _, sym := range []string{`id="icon-cpu"`, `id="icon-warning"`} {
		if n := strings.Count(html, sym); n != 1 {
			t.Errorf("index.html: sprite symbol %s occurs %d times, want exactly 1 — the state cards render empty without it", sym, n)
		}
	}

	// CSS: the comfortable centered card (the compound selector outranks the
	// generic .card padding rule that sits later in the file), the muted
	// glyph tile, the quiet name line that wraps long sandbox names.
	css := mustReadCSS(t)
	cardBlock := cssBlock(t, css, ".card.assistant-state-card {")
	for _, want := range []string{
		"max-width: 440px",
		"padding: 32px 28px",
		"text-align: center",
	} {
		if !strings.Contains(cardBlock, want) {
			t.Errorf(".card.assistant-state-card lost %q — the state card is a comfortable centered status card (m5)", want)
		}
	}
	iconBlock := cssBlock(t, css, ".assistant-state-icon {")
	for _, want := range []string{"margin: 0 auto", "color: var(--muted)"} {
		if !strings.Contains(iconBlock, want) {
			t.Errorf(".assistant-state-icon lost %q — the glyph tile is centered + muted (m5)", want)
		}
	}
	nameBlock := cssBlock(t, css, ".assistant-state-name {")
	for _, want := range []string{
		"color: var(--muted)",
		"overflow-wrap: anywhere",
	} {
		if !strings.Contains(nameBlock, want) {
			t.Errorf(".assistant-state-name lost %q — the name line is quiet and wraps instead of overflowing (m5)", want)
		}
	}

	// The token ramp is the only palette in every new/changed block.
	h1Block := cssBlock(t, css, ".assistant-state-card h1 {")
	for name, block := range map[string]string{
		".card.assistant-state-card": cardBlock,
		".assistant-state-icon":      iconBlock,
		".assistant-state-name":      nameBlock,
		".assistant-state-card h1":   h1Block,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 12 surfaces stay on the token ramp", name)
		}
	}
}

// TestAssistantVeilCalmLoading pins the veil half: the loading veil keeps
// its pinned class/role/status sentence and gains a quiet CSS spinner that
// collapses under prefers-reduced-motion. The sentence stays verbatim; the
// spinner is a pseudo-element (zero DOM, zero a11y surface — the
// role=status sentence is the announcement).
func TestAssistantVeilCalmLoading(t *testing.T) {
	js := readWebFile(t, "js/views/assistant.js")

	// The view mounts the veil with the exact status sentence + role.
	for _, want := range []string{
		`el("div", "assistant-veil", "Loading assistant\u2026")`,
		`loadingVeil.setAttribute("role", "status")`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("js/views/assistant.js lost the veil contract %q — the loading sentence stays verbatim", want)
		}
	}

	css := mustReadCSS(t)
	veil := cssBlock(t, css, ".assistant-veil {")
	for _, want := range []string{
		"display: grid",
		"align-content: center",
		"gap: 14px",
		"background: var(--bg)",
		"color: var(--muted)",
	} {
		if !strings.Contains(veil, want) {
			t.Errorf(".assistant-veil lost %q — the veil stacks spinner + sentence, centered and readable", want)
		}
	}

	spin := cssBlock(t, css, ".assistant-veil::before {")
	for _, want := range []string{
		`content: ""`,
		"border-radius: 50%",
		"border: 2px solid var(--line)",
		"border-top-color: var(--accent)",
		"animation: veil-spin",
	} {
		if !strings.Contains(spin, want) {
			t.Errorf(".assistant-veil::before lost %q — the calm spinner ring is the Task 12 loading state", want)
		}
	}
	kf := braceBlock(t, css, "@keyframes veil-spin {")
	if !strings.Contains(kf, "transform: rotate") {
		t.Errorf("@keyframes veil-spin does not rotate — the spinner needs its turn: %q", strings.TrimSpace(kf))
	}

	// The reduced-motion collapse: the spinner's animation stops like every
	// other motion (the universal rule covers it; the explicit rule next to
	// the design keeps the intent visible and pinned).
	rmAt := strings.Index(css, "@media (prefers-reduced-motion: reduce)")
	if rmAt < 0 {
		t.Fatalf("app.css has no @media (prefers-reduced-motion: reduce) block")
	}
	if !strings.Contains(css[rmAt:], ".assistant-veil::before { animation: none; }") {
		t.Errorf("the prefers-reduced-motion block does not collapse the veil spinner — the loading motion must stop for reduced-motion users")
	}

	// Tokens only in the new/changed blocks.
	for name, block := range map[string]string{
		".assistant-veil":         veil,
		".assistant-veil::before": spin,
		"@keyframes veil-spin":    kf,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 12 veil stays on the token ramp", name)
		}
	}
}

// TestAssistantRailPolish pins the assistant sidebar rail half: the gear's
// title tooltip alongside (never replacing) its aria contract, graphite
// press feedback on the in-row gear, the home-icon wordmark, and the phone
// touch-target match. No contract string moves.
func TestAssistantRailPolish(t *testing.T) {
	js := readWebFile(t, "js/views/assistant.js")

	if !strings.Contains(js, "function renderGear() {") {
		t.Fatalf("js/views/assistant.js lost renderGear() (the pin anchor for the gear contract)")
	}
	gear := jsSlice(t, js, "function renderGear() {", "host.appendChild(gear)")

	// The title tooltip rides ALONGSIDE the aria-label: the accessible name
	// stays the pinned sentence; the tooltip makes the affordance
	// unmistakable for pointer users too.
	if !strings.Contains(gear, `gear.title = "Sandbox settings";`) {
		t.Errorf("renderGear has no title tooltip — the gear affordance must be unmistakable for pointer users too (Task 12)")
	}
	if !strings.Contains(gear, `gear.setAttribute("aria-label", "Open sandbox settings")`) {
		t.Errorf("renderGear lost the aria-label contract — the tooltip must ride ALONGSIDE it, never replace it")
	}

	// The gear answers a press with the graphite lift color.
	css := mustReadCSS(t)
	gearActive := cssBlock(t, css, ".homebase-gear:active {")
	if !strings.Contains(gearActive, "background: var(--sidebar-line)") {
		t.Errorf(".homebase-gear:active lost the graphite press feedback — the gear must answer a click (Task 12)")
	}

	// The wordmark's home glyph replaces the old diamond mark (same brand
	// accent) on both homepage and assistant sidebar.
	home := cssBlock(t, css, ".wordmark-home {")
	if !strings.Contains(home, "color: var(--accent-bright)") {
		t.Errorf(".wordmark-home lost the brand accent color")
	}
	html := readWebFile(t, "index.html")
	if strings.Contains(html, "◆") || !strings.Contains(html, `<use href="#icon-home"></use>`) {
		t.Errorf("index.html wordmark is not using the home icon in place of the old ◆ mark")
	}

	// The 640px block grows the gear to the 44px phone touch target. The
	// assistant route's phone touch target is no longer a folded rail's home
	// icon: on phones the assistant chrome is the 48px full-width TOP strip
	// and the WHOLE strip is the tap target (48 >= the 44px floor).
	m640 := braceBlock(t, css, "@media (max-width: 640px)")
	gearPhone := cssBlock(t, m640, ".homebase-gear {")
	if !strings.Contains(gearPhone, "width: 44px") || !strings.Contains(gearPhone, "height: 44px") {
		t.Errorf("the 640px .homebase-gear is not 44px — the gear must reach the phone touch target (Task 12)")
	}
	m899 := braceBlock(t, css, "@media (max-width: 899px)")
	strip := cssBlock(t, m899, `.app-shell[data-shell="assistant"] .sidebar {`)
	if !strings.Contains(strip, "height: var(--assistant-top-h)") {
		t.Errorf("the phone assistant strip carries no height token — the strip IS the phone tap target and must clear the 44px floor")
	}
	if !strings.Contains(css, "--assistant-top-h: 48px") {
		t.Errorf("the assistant strip token is not 48px — below the comfortable phone bar height / at the touch floor")
	}

	// Tokens only in every new/changed block.
	for name, block := range map[string]string{
		".homebase-gear:active":  gearActive,
		".wordmark-home":         home,
		".homebase-gear (640px)": gearPhone,
		".phone strip (899px)":   strip,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the Task 12 rail polish stays on the token ramp", name)
		}
	}
}
