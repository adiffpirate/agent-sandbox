package webui

// Color contract (AGENTS.md): green/amber/red carry meaning and keep
// their HUE across themes — a theme may change lightness, never the color
// family (green=healthy, amber=recoverable caution, red=broken). A past
// dark palette made --status-live AMBER, silently re-signaling every
// healthy line yellow in dark mode; the partner caught it by eye. This
// file makes it a machine rule. Runtime hue checks live in the browser
// suite (scenario d); this one pins the tokens themselves.
//
// Homebase update (Task 3.1): the shell design system (§1.8) adds a
// named token ramp — page/sidebar/surface backgrounds, sidebar-specific
// inks, radii, shadows, focus ring — that every theme ramp must define.
// The semantic hue rules below are NOT loosened by that addition: the
// accent stays blue-dominant in every ramp, green stays green-dominant,
// red stays red-dominant, and the amber/red card variants stay fixed
// across themes.

import (
	"math"
	"os"
	"strings"
	"testing"
)

func cssBlock(t *testing.T, css, opener string) string {
	t.Helper()
	i := strings.Index(css, opener)
	if i < 0 {
		t.Fatalf("app.css lost the block opening %q — theme anatomy moved; update this test in lockstep", opener)
	}
	open := strings.Index(css[i:], "{")
	if open < 0 {
		t.Fatalf("no '{' after %q", opener)
	}
	start := i + open + 1
	end := strings.Index(css[start:], "}") // token blocks contain no nested braces
	if end < 0 {
		t.Fatalf("unterminated block for %q", opener)
	}
	return css[start : start+end]
}

func cssToken(t *testing.T, block, token string) string {
	t.Helper()
	i := strings.Index(block, token+":")
	if i < 0 {
		t.Fatalf("token %s missing from the theme block: %s", token, strings.TrimSpace(block))
	}
	rest := block[i+len(token)+1:]
	j := strings.IndexAny(rest, ";\n")
	if j < 0 {
		j = len(rest)
	}
	return strings.TrimSpace(rest[:j])
}

// cssProp returns the value of one declaration in a flat rule block, matching
// the WHOLE property name: "color" must not answer to "border-color:" (the
// card-red rules carry both). The value runs to the next ";", newline, or
// closing brace.
func cssProp(t *testing.T, block, prop string) string {
	t.Helper()
	for i := 0; ; {
		j := strings.Index(block[i:], prop+":")
		if j < 0 {
			t.Fatalf("rule block has no %s declaration: %s", prop, strings.TrimSpace(block))
		}
		j += i
		if j == 0 || strings.IndexByte(" \t\n;{}", block[j-1]) >= 0 {
			rest := block[j+len(prop)+1:]
			k := strings.IndexAny(rest, ";\n}")
			if k < 0 {
				k = len(rest)
			}
			return strings.TrimSpace(rest[:k])
		}
		i = j + 1
	}
}

// rgbOf parses #RGB / #RRGGBB into channels.
func rgbOf(t *testing.T, hex string) (int, int, int) {
	t.Helper()
	h := strings.TrimPrefix(hex, "#")
	switch len(h) {
	case 3:
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	case 6:
	default:
		t.Fatalf("not a 3/6-digit hex color: %q", hex)
	}
	var ch [3]int
	for i := 0; i < 3; i++ {
		var v int
		for _, c := range h[i*2 : i*2+2] {
			switch {
			case c >= '0' && c <= '9':
				v = v*16 + int(c-'0')
			case c >= 'a' && c <= 'f':
				v = v*16 + int(c-'a') + 10
			case c >= 'A' && c <= 'F':
				v = v*16 + int(c-'A') + 10
			default:
				t.Fatalf("bad hex digit %q in %q", c, hex)
			}
		}
		ch[i] = v
	}
	return ch[0], ch[1], ch[2]
}

// themeRamps returns the three full theme ramps the shell design system
// must keep in step: the light default, OS prefers-dark with no explicit
// choice, and the explicit dark override.
func themeRamps(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("web/css/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)
	return map[string]string{
		"light (default :root)": cssBlock(t, css, ":root {"),
		"prefers-dark":          cssBlock(t, css, ":root:not([data-theme]) {"),
		"explicit dark":         cssBlock(t, css, `[data-theme="dark"] {`),
	}
}

func TestSemanticColorsKeepHueAcrossAllThemes(t *testing.T) {
	themes := themeRamps(t)
	for name, block := range themes {
		live := cssToken(t, block, "--status-live")
		r, g, b := rgbOf(t, live)
		if !(g > r && g > b) {
			t.Errorf("%s: --status-live %s is NOT green-dominant (r=%d g=%d b=%d) — green is the health signal in EVERY theme; lightness may change, the hue may not", name, live, r, g, b)
		}
		bad := cssToken(t, block, "--danger")
		r, g, b = rgbOf(t, bad)
		if !(r > g && r > b) {
			t.Errorf("%s: --danger %s is NOT red-dominant (r=%d g=%d b=%d) — red is the broken/destructive signal in EVERY theme", name, bad, r, g, b)
		}
	}
	// The two dark blocks are one promise stated twice; drift between them
	// is how a bug hides in half the dark implementations. EVERY shared
	// token must agree — not just the semantic pair (Task 3.1 shell ramp).
	pd := cssBlock(t, mustReadCSS(t), ":root:not([data-theme]) {")
	ed := cssBlock(t, mustReadCSS(t), `[data-theme="dark"] {`)
	shared := []string{
		"--bg", "--sidebar-bg", "--surface", "--surface-raised", "--line",
		"--ink", "--muted", "--accent", "--accent-ink",
		"--status-live", "--status-stopped", "--danger",
		"--sidebar-ink", "--sidebar-muted", "--sidebar-line",
		"--progress-track",
		"--icon-tile-bg", "--icon-tile-border",
		"--chip-bg", "--chip-ink", "--chip-border",
		"--outline-border", "--outline-ink",
		"--focus-ring",
		"--shadow-sm", "--shadow-md", "--shadow-lg",
	}
	for _, tok := range shared {
		if cssToken(t, pd, tok) != cssToken(t, ed, tok) {
			t.Errorf("dark blocks disagree on %s: %s vs %s — keep them in lockstep", tok, cssToken(t, pd, tok), cssToken(t, ed, tok))
		}
	}
	// The amber/red CARD variants are the paper-note metaphor and are
	// identical in every theme by construction: dark blocks must not
	// redefine them (they would no longer match their light siblings).
	for name, block := range map[string]string{"prefers-dark": pd, "explicit dark": ed} {
		for _, tok := range []string{"--amber-", "--red-"} {
			if strings.Contains(block, tok) {
				t.Errorf("%s redefines %s tokens — the amber/red card hues are fixed across themes (amber=caution, red=destructive)", name, tok)
			}
		}
	}
}

func mustReadCSS(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("web/css/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	return string(data)
}

// TestHomebaseTokensDefinedInEveryThemeRamp pins the Task 3.1 shell
// design system: every theme ramp defines the full named palette — page /
// sidebar / surface backgrounds, hairline, inks, the accent pair, the
// semantic status pair + danger, the sidebar-specific ink set (the light
// theme keeps the signature dark-graphite sidebar, so the sidebar inks
// differ from the page inks on purpose), the focus ring, and the shadow
// trio. A ramp that drops a token renders half the shell unstyled.
func TestHomebaseTokensDefinedInEveryThemeRamp(t *testing.T) {
	required := []string{
		"--bg", "--sidebar-bg", "--surface", "--surface-raised", "--line",
		"--ink", "--muted",
		"--accent", "--accent-ink",
		"--status-live", "--status-stopped", "--danger",
		"--sidebar-ink", "--sidebar-muted", "--sidebar-line",
		"--focus-ring",
		"--outline-border", "--outline-ink",
		"--chip-bg", "--chip-ink", "--chip-border",
		"--icon-tile-bg", "--icon-tile-border",
		"--progress-track",
		"--shadow-sm", "--shadow-md", "--shadow-lg",
	}
	for name, block := range themeRamps(t) {
		for _, tok := range required {
			if !strings.Contains(block, tok+":") {
				t.Errorf("%s: token %s missing from the theme ramp — the Homebase shell ramp is incomplete", name, tok)
			}
		}
	}
	// The radius scale and the fixed paper-note card variants live once in
	// :root (theme-invariant by design): cards ~16px, buttons ~10px, pills 999px.
	// The red paper family carries --red-paper-ink too (Task 10 fix round
	// I-3): the paper stays light in every theme, so anything that must read
	// on it — the neutral Cancel's ink, unclassed dialog labels — is fixed
	// the same way; deleting it would leave light-on-light ink in dark.
	root := cssBlock(t, mustReadCSS(t), ":root {")
	for _, tok := range []string{"--radius-card", "--radius-btn", "--radius-pill"} {
		if !strings.Contains(root, tok+":") {
			t.Errorf(":root is missing radius token %s — the shell radius scale is incomplete", tok)
		}
	}
	for _, tok := range []string{
		"--amber-border", "--amber-bg", "--amber-tile", "--amber-title", "--amber-desc", "--amber-outline",
		"--red-border", "--red-bg", "--red-tile", "--red-title", "--red-desc", "--red-outline",
		"--red-paper-ink",
	} {
		if !strings.Contains(root, tok+":") {
			t.Errorf(":root is missing fixed card-variant token %s — amber/red paper notes must be defined once and never re-themed", tok)
		}
	}
}

// The calm-console redesign retires the burnt-orange accent for a single deep,
// refined blue — the one deliberate action colour. Pin it: --accent must be
// BLUE-dominant in EVERY theme ramp, so it can never read as status (green),
// caution (amber), or danger (red). A future palette drifting the accent back
// toward orange (the "dated" tell this redesign exists to remove) fails here.
// Homebase keeps the same rule: the electric cobalt is still blue-dominant in
// dark AND light — the hue family is the contract, the exact hex is art direction.
func TestAccentIsDeepBlueAcrossAllThemes(t *testing.T) {
	css := mustReadCSS(t)
	for _, opener := range []string{":root {", ":root:not([data-theme]) {", `[data-theme="dark"] {`} {
		block := cssBlock(t, css, opener)
		accent := cssToken(t, block, "--accent")
		r, g, b := rgbOf(t, accent)
		if !(b > r && b > g) {
			t.Errorf("%s: --accent %s is NOT blue-dominant (r=%d g=%d b=%d) — the accent is the one deep-blue action colour and must never read as status (green), caution (amber), or danger (red)", opener, accent, r, g, b)
		}
	}
}

func TestOutlineButtonsStayVisibleOnDark(t *testing.T) {
	css := mustReadCSS(t)
	// A dark block once set --outline-border to the HAIRLINE color, which
	// rendered every outline button like a disabled stub. Buttons must be
	// clearly brighter than the hairlines they sit next to, in dark.
	for _, opener := range []string{":root:not([data-theme]) {", `[data-theme="dark"] {`} {
		block := cssBlock(t, css, opener)
		line := cssToken(t, block, "--line")
		border := cssToken(t, block, "--outline-border")
		ink := cssToken(t, block, "--outline-ink")
		lr, lg, lb := rgbOf(t, line)
		br, bg, bb := rgbOf(t, border)
		ir, ig, ib := rgbOf(t, ink)
		if border == line {
			t.Errorf("dark --outline-border == --line (%s): buttons read as dead borders", line)
		}
		if br+bg+bb <= lr+lg+lb {
			t.Errorf("dark --outline-border %s is not brighter than --line %s — controls must look interactive", border, line)
		}
		if ink == line || ir+ig+ib <= lr+lg+lb {
			t.Errorf("dark --outline-ink %s is not clearly brighter than --line %s — button text was rendering like disabled gray", ink, line)
		}
	}
}

// wcagChannel linearizes one 8-bit channel per WCAG 2.1 relative
// luminance.
func wcagChannel(v int) float64 {
	c := float64(v) / 255
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func wcagLuminance(t *testing.T, hex string) float64 {
	t.Helper()
	r, g, b := rgbOf(t, hex)
	return 0.2126*wcagChannel(r) + 0.7152*wcagChannel(g) + 0.0722*wcagChannel(b)
}

// contrastRatio is the WCAG 2.1 contrast ratio between two token colors
// (1..21, lighter normalized on top).
func contrastRatio(t *testing.T, fg, bg string) float64 {
	t.Helper()
	l1 := wcagLuminance(t, fg)
	l2 := wcagLuminance(t, bg)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

// TestKeyTokenPairsMeetWcagAA pins §1.8's contrast INTENT at the token
// level: body ink and muted ink on the page background, the accent
// button's ink-on-accent, the sidebar ink on the graphite sidebar, and the
// focus ring against the page — in both ramps. Exact hexes may move with
// art direction; the WCAG AA floors may not (4.5:1 normal text, 3:1 for
// UI/large incl. focus rings). A future palette that "tunes for dark" into
// unreadability fails here instead of in a screenshot review.
func TestKeyTokenPairsMeetWcagAA(t *testing.T) {
	css := mustReadCSS(t)
	type pair struct {
		fg  string
		bg  string
		min float64
	}
	pairs := []pair{
		{"--ink", "--bg", 4.5},
		{"--muted", "--bg", 4.5},
		{"--accent-ink", "--accent", 4.5},
		{"--sidebar-ink", "--sidebar-bg", 4.5},
		{"--focus-ring", "--bg", 3.0},
		// Task 3.3 status pills (.dash-meta / .sb-status): status ink on the
		// raised surface, in every ramp — the pill text must stay readable.
		{"--status-stopped", "--surface-raised", 4.5},
		{"--status-live", "--surface-raised", 4.5},
		// Task 11 fix round (M-2): the toast is --ink on the raised surface
		// (a transient line over an elevated card) — the pair must clear AA
		// in EVERY ramp, so a future dark palette cannot sink the toast
		// silently (the gallery has no dark-toast shot to catch it by eye).
		{"--ink", "--surface-raised", 4.5},
		// Final-review m8: the disabled-button treatment is muted ink on the
		// neutral chip wash (the old opacity-.5 accent fill measured ~2.18:1)
		// — the pair must clear AA in EVERY ramp, or the disabled CTA is
		// unreadable exactly when the server is busy.
		{"--muted", "--chip-bg", 4.5},
	}
	ramps := map[string]string{
		"light": cssBlock(t, css, ":root {"),
		"dark":  cssBlock(t, css, `[data-theme="dark"] {`),
	}
	for name, block := range ramps {
		for _, p := range pairs {
			ratio := contrastRatio(t, cssToken(t, block, p.fg), cssToken(t, block, p.bg))
			if ratio < p.min {
				t.Errorf("%s ramp: %s on %s = %.2f:1, below the %.1f:1 WCAG AA floor — text/ring must stay readable", name, p.fg, p.bg, ratio, p.min)
			}
		}
	}
	// Task 10 fix round (I-3): the fixed paper family is defined once in :root
	// and never re-themed, so its pairs are pinned once against the paper they
	// read on — the neutral Cancel's fixed ink on the paper at rest and on the
	// hover wash it presses into (I-2), the red outline ink on both (the plain
	// red-card outline rests on the paper and hovers onto the wash; the danger
	// commit's own hover rides --red-bg). Deleting --red-paper-ink, or breaking
	// any of these ratios, fails here — not silently in a dark screenshot.
	root := cssBlock(t, css, ":root {")
	for _, p := range []pair{
		{"--red-paper-ink", "--red-bg", 4.5},
		{"--red-paper-ink", "--red-tile", 4.5},
		{"--red-outline", "--red-bg", 4.5},
		{"--red-outline", "--red-tile", 4.5},
	} {
		ratio := contrastRatio(t, cssToken(t, root, p.fg), cssToken(t, root, p.bg))
		if ratio < p.min {
			t.Errorf(":root fixed paper: %s on %s = %.2f:1, below the %.1f:1 WCAG AA floor — the red paper is fixed-light in every theme, so its inks must stay AA on every fixed wash", p.fg, p.bg, ratio, p.min)
		}
	}
}

// resolveRampVar resolves var(--token) for an element rendered in the given
// theme ramp the way CSS custom properties cascade: the ramp's own definition
// wins; a token the ramp does not define falls through to :root (the
// amber/red paper family is defined once and must never be redefined —
// TestSemanticColorsKeepHueAcrossAllThemes pins that). Literal values pass
// through untouched.
func resolveRampVar(t *testing.T, ramps map[string]string, rootName, rampName, ref string) string {
	t.Helper()
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, "var(") || !strings.HasSuffix(ref, ")") {
		return ref
	}
	name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(ref, "var("), ")"))
	block, ok := ramps[rampName]
	if !ok {
		t.Fatalf("unknown theme ramp %q", rampName)
	}
	if strings.Contains(block, name+":") {
		return cssToken(t, block, name)
	}
	rootBlock, ok := ramps[rootName]
	if !ok {
		t.Fatalf("unknown root ramp %q", rootName)
	}
	return cssToken(t, rootBlock, name)
}

// TestRedCardOutlineHoverStaysLegible pins re-review I-2: the red card's
// paper is FIXED-light in every theme, so an outline button inside one must
// hover into a fixed light wash too. The old hover inherited the theme's
// --surface-raised — in dark that was #1a1f27 under the neutral Cancel's
// fixed paper ink #211d16, ~1.01:1: the button vanished the moment the
// pointer arrived. The pin parses the ACTUAL rules — the hover rule's
// background and both ink rules (the neutral Cancel's fixed paper ink, the
// red-card outline ink) — resolves both sides through EVERY theme ramp the
// way CSS cascades them, and demands WCAG AA. Mutation-confirmed: swapping
// the hover background back to var(--surface-raised) fails both dark ramps;
// swapping an ink to a theme-flipped token fails; deleting the hover rule
// fails outright.
func TestRedCardOutlineHoverStaysLegible(t *testing.T) {
	css := mustReadCSS(t)
	ramps := themeRamps(t)
	const rootName = "light (default :root)"

	hover := cssBlock(t, css, ".card-red .btn-outline:hover:not(:disabled) {")
	hoverBg := cssProp(t, hover, "background")

	inKS := map[string]string{
		"neutral Cancel":   cssBlock(t, css, ".card-red .btn-outline.btn-cancel-neutral {"),
		"red-card outline": cssBlock(t, css, ".card-red .btn-outline {"),
	}
	for name, block := range inKS {
		ink := cssProp(t, block, "color")
		for rampName := range ramps {
			fg := resolveRampVar(t, ramps, rootName, rampName, ink)
			bg := resolveRampVar(t, ramps, rootName, rampName, hoverBg)
			ratio := contrastRatio(t, fg, bg)
			if ratio < 4.5 {
				t.Errorf("%s in the %s ramp: hover wash %s resolves to %s under ink %s = %.2f:1, below the 4.5:1 WCAG AA floor — the red paper is fixed-light in every theme, so its hover wash must stay a fixed light wash (I-2)", name, rampName, hoverBg, bg, fg, ratio)
			}
		}
	}
}

// TestDangerPaperControlsStayLightScheme pins final-review M2: the amber/red
// paper notes are FIXED-light in every theme, so the NATIVE radio/checkbox
// controls inside the danger dialogs must render in the LIGHT scheme too.
// The dark theme's color-scheme used to leak onto that paper: the unselected
// "Delete the folder too" radio rendered as a solid near-black filled disc
// (reading as selected next to the checked one) and the checked backup
// checkbox washed pale (shots 62/65/60). Mutation-confirmed: dropping
// color-scheme from either paper block fails this pin.
func TestDangerPaperControlsStayLightScheme(t *testing.T) {
	css := mustReadCSS(t)
	for _, opener := range []string{".card-amber {", ".card-red {"} {
		block := cssBlock(t, css, opener)
		if !strings.Contains(block, "color-scheme: light") {
			t.Errorf("%s lost color-scheme: light — native controls inside the fixed-light paper inherit the dark scheme and render wrong (final-review M2)", opener)
		}
	}
}

// TestPaperFocusRingClearsContrast pins final-review M3: the focus ring on
// the fixed-light paper cards must clear the 3:1 non-text contrast floor in
// EVERY theme ramp. The dark ramp's --focus-ring (#7c9bff) measured
// 2.46–2.48:1 on the cream/pink papers — the theme's ring leaking onto
// fixed-light. The paper blocks re-assert --focus-ring: var(--accent), and
// the accent is blue-dominant in every ramp (pinned above), so this test
// resolves the ring through EACH ramp the way CSS cascades custom properties
// and demands the floor against the FIXED papers (defined once in :root).
// Mutation-confirmed: deleting the --focus-ring line, or pointing it at the
// theme-flipped dark ring, fails here instead of in a dark screenshot.
func TestPaperFocusRingClearsContrast(t *testing.T) {
	css := mustReadCSS(t)
	root := cssBlock(t, css, ":root {")
	ramps := themeRamps(t)
	const rootName = "light (default :root)"
	papers := map[string]string{
		".card-amber {": "--amber-bg",
		".card-red {":   "--red-bg",
	}
	for opener, paperTok := range papers {
		block := cssBlock(t, css, opener)
		ring := cssProp(t, block, "--focus-ring") // fatals when the line is gone
		if ring == "" {
			t.Fatalf("%s has an empty --focus-ring", opener)
		}
		paper := cssToken(t, root, paperTok) // the paper never re-themes
		for rampName := range ramps {
			ringColor := resolveRampVar(t, ramps, rootName, rampName, ring)
			ratio := contrastRatio(t, ringColor, paper)
			if ratio < 3.0 {
				t.Errorf("%s focus ring in the %s ramp: %s on the %s paper = %.2f:1, below the 3:1 WCAG non-text floor — the fixed-light paper must not wear a theme-flipped ring (final-review M3)", opener, rampName, ringColor, paperTok, ratio)
			}
		}
	}
}

// TestAmberOutlineClearsBothFixedPapers pins interim D-3's measurement: the
// amber outline family (the Stop door on the amber card AND the Stop modal's
// commit, which wears the door's own treatment) must clear the 4.5:1 WCAG AA
// floor on BOTH fixed-light papers — the amber paper it reads on and the red
// paper beside it — in EVERY theme ramp. The paper family is defined once in
// :root and never re-themed (pinned above), so this resolves the outline ink
// and both papers through each ramp the way CSS cascades them and demands the
// floor everywhere; the ratio is the decision the interim round ruled on
// (4.62:1 on the amber paper, 4.59:1 on the red paper at the hexes this round
// measured). Breaking either pair — or re-themeing the paper family — fails
// here instead of in a dark screenshot.
func TestAmberOutlineClearsBothFixedPapers(t *testing.T) {
	css := mustReadCSS(t)
	root := cssBlock(t, css, ":root {")
	ramps := themeRamps(t)
	const rootName = "light (default :root)"
	for rampName := range ramps {
		ink := resolveRampVar(t, ramps, rootName, rampName, cssProp(t, cssBlock(t, css, ".card-amber .btn-outline {"), "color"))
		for _, paperTok := range []string{"--amber-bg", "--red-bg"} {
			paper := resolveRampVar(t, ramps, rootName, rampName, cssToken(t, root, paperTok))
			ratio := contrastRatio(t, ink, paper)
			if ratio < 4.5 {
				t.Errorf("%s ramp: amber outline %s on the %s paper (%s) = %.2f:1, below the 4.5:1 WCAG AA floor — the amber outline door and the Stop commit that wears it must stay AA on every fixed-light paper (interim D-3)", rampName, ink, paperTok, paper, ratio)
			}
		}
	}
}

// TestPaperBodyInkReassertsLightRamp pins RES-1 (final re-review B3): the
// amber/red papers are FIXED-light in every theme, so the body ink must ride
// the LIGHT ramp's fixed inks regardless of theme. The theme-flipped --muted
// (dark #9b968c) measured ~2.76:1 on both papers in dark — below the 4.5:1
// floor (shots 51/52/58/67: the danger dialogs' body paragraphs washed
// versus their light renders). Each paper block re-asserts --ink and --muted
// to fixed tokens (the paper family's own desc ink + the fixed paper ink);
// this resolves both through EVERY ramp the way CSS cascades custom
// properties and demands the 4.5:1 floor against the fixed papers.
// Mutation-confirmed: deleting either re-assertion, or pointing --muted back
// at the theme-flipped --muted, fails here.
func TestPaperBodyInkReassertsLightRamp(t *testing.T) {
	css := mustReadCSS(t)
	root := cssBlock(t, css, ":root {")
	ramps := themeRamps(t)
	const rootName = "light (default :root)"
	papers := map[string]struct{ opener, paperTok, muted, ink string }{
		"amber": {".card-amber {", "--amber-bg", "var(--amber-desc)", "var(--red-paper-ink)"},
		"red":   {".card-red {", "--red-bg", "var(--red-desc)", "var(--red-paper-ink)"},
	}
	for name, p := range papers {
		block := cssBlock(t, css, p.opener)
		muted := cssProp(t, block, "--muted") // fatals when the line is gone
		ink := cssProp(t, block, "--ink")
		if muted != p.muted || ink != p.ink {
			t.Errorf("%s paper re-asserts --muted: %s / --ink: %s, want %s / %s — the fixed-light paper must not wear theme-flipped body ink (RES-1)", name, muted, ink, p.muted, p.ink)
		}
		paper := cssToken(t, root, p.paperTok) // the paper never re-themes
		for rampName := range ramps {
			mutedColor := resolveRampVar(t, ramps, rootName, rampName, muted)
			inkColor := resolveRampVar(t, ramps, rootName, rampName, ink)
			if r := contrastRatio(t, mutedColor, paper); r < 4.5 {
				t.Errorf("%s paper body ink in the %s ramp: %s on the %s paper = %.2f:1, below the 4.5:1 WCAG AA floor (RES-1)", name, rampName, mutedColor, p.paperTok, r)
			}
			if r := contrastRatio(t, inkColor, paper); r < 4.5 {
				t.Errorf("%s paper ink in the %s ramp: %s on the %s paper = %.2f:1, below the 4.5:1 WCAG AA floor (RES-1)", name, rampName, inkColor, p.paperTok, r)
			}
		}
	}
}

// TestAmberPaperHoverNeverLeaksDarkSurface pins RES-3 (final re-review B3):
// the amber paper is FIXED-light in every theme, so its outline buttons'
// hover must never ride the theme-flipped --surface-raised — in dark that was
// a dark slab under the amber ink (~3.38:1: the M2 class, a dark-scheme
// surface leaking onto fixed-light paper). The red paper fixed the class with
// --red-tile (pinned AA above); the amber tile wash measures 3.95:1 under the
// amber ink (round-3 measurement), under the 4.5:1 text floor, so the LIGHT
// ramp keeps its 4.9:1 white hover and BOTH dark blocks ride the paper's own
// fixed tile wash instead — a warm press on the same paper, ink legible, no
// dark surface. The dark hover ink/wash pair is pinned at the 3:1 non-text
// floor (the ruling's documented ceiling without a new color token) while the
// REST state keeps the 4.5:1 pin above. Mutation-confirmed: deleting either
// dark rule, or pointing the wash back at var(--surface-raised), fails here.
func TestAmberPaperHoverNeverLeaksDarkSurface(t *testing.T) {
	css := mustReadCSS(t)
	ramps := themeRamps(t)
	const rootName = "light (default :root)"
	ink := cssProp(t, cssBlock(t, css, ".card-amber .btn-outline {"), "color")

	// The two dark hover rules, parsed by their SELECTORS (unique in the
	// file): the prefers-dark token ramp block shares the "@media
	// (prefers-color-scheme: dark)" header, so the rule is located by its
	// own selector, not by walking the media block. Final confirmation m2:
	// on the tile wash the amber ink measured 3.95:1, so the dark hover ink
	// is the fixed paper ink (--red-paper-ink) and the pair must clear AA.
	darkHover := map[string]string{}
	darkHover["prefers-dark"] = cssBlock(t, css, ":root:not([data-theme]) .card-amber .btn-outline:hover:not(:disabled) {")
	darkHover["explicit dark"] = cssBlock(t, css, `[data-theme="dark"] .card-amber .btn-outline:hover:not(:disabled) {`)
	for name, block := range darkHover {
		wash := cssProp(t, block, "background")
		darkInk := cssProp(t, block, "color")
		if wash != "var(--amber-tile)" {
			t.Errorf("%s: the amber paper's outline hover wash is %s, want var(--amber-tile) — a theme-flipped wash leaks a dark-scheme surface onto fixed-light paper (RES-3)", name, wash)
		}
		if darkInk != "var(--red-paper-ink)" {
			t.Errorf("%s: the amber paper's outline hover ink is %q, want var(--red-paper-ink) — the amber ink on the tile measured 3.95:1 in dark (final confirmation m2)", name, darkInk)
		}
		for rampName := range ramps {
			bg := resolveRampVar(t, ramps, rootName, rampName, wash)
			fg := resolveRampVar(t, ramps, rootName, rampName, darkInk)
			if r := contrastRatio(t, fg, bg); r < 4.5 {
				t.Errorf("%s amber hover in the %s ramp: %s on %s = %.2f:1, below the 4.5:1 WCAG AA floor — the hover must stay legible on the paper's own wash (final confirmation m2)", name, rampName, fg, bg, r)
			}
		}
	}
	// The light ramp keeps its white hover wash: the amber ink on the light
	// ramp's raised surface must still clear AA (the tile would REGRESS it).
	lightWash := cssProp(t, cssBlock(t, css, ".btn-outline:hover:not(:disabled) {"), "background")
	r := contrastRatio(t,
		resolveRampVar(t, ramps, rootName, "light (default :root)", ink),
		resolveRampVar(t, ramps, rootName, "light (default :root)", lightWash))
	if r < 4.5 {
		t.Errorf("light ramp: amber outline hover %s on %s = %.2f:1, below the 4.5:1 AA floor — the light hover must not regress onto the tile (RES-3)", lightWash, resolveRampVar(t, ramps, rootName, "light (default :root)", lightWash), r)
	}
}

// TestReducedMotionBlockDisablesMotion pins §1.8's motion contract: the
// stylesheet must carry a prefers-reduced-motion block that turns OFF
// transitions, animations, and smooth scrolling. The shell adds drawer
// slides, card hover lifts, and a staggered dashboard entrance — every one
// of them must collapse to an instant, static presentation for a user who
// asked the OS for less motion.
func TestReducedMotionBlockDisablesMotion(t *testing.T) {
	css := mustReadCSS(t)
	i := strings.Index(css, "@media (prefers-reduced-motion: reduce)")
	if i < 0 {
		t.Fatalf("app.css has no @media (prefers-reduced-motion: reduce) block — motion must be disableable (plan §1.8)")
	}
	section := css[i:]
	for _, want := range []string{"transition: none", "animation: none", "scroll-behavior: auto"} {
		if !strings.Contains(section, want) {
			t.Errorf("prefers-reduced-motion block does not contain %q — the block must actually disable motion, not just exist", want)
		}
	}
}

// TestDangerOutlineThemeAwareContrast pins final-confirmation M1: the base
// danger-outline button (e.g. the Files row's Delete verb) must clear WCAG AA
// on the normal surfaces of EVERY theme ramp; the fixed-light paper keeps its
// own pinned pair (.card-red override). Mutation-confirmed: pointing the base
// rule back at --red-outline fails the dark ramps (2.95:1 on --bg).
func TestDangerOutlineThemeAwareContrast(t *testing.T) {
	css := mustReadCSS(t)
	ramps := themeRamps(t)
	const rootName = "light (default :root)"
	base := cssBlock(t, css, "\n.btn-danger-outline {")
	ink := cssProp(t, base, "color")
	if ink != "var(--danger)" {
		t.Fatalf(".btn-danger-outline ink = %q, want var(--danger) (theme-aware)", ink)
	}
	for _, surface := range []string{"--bg", "--surface", "--surface-raised"} {
		for rampName := range ramps {
			fg := resolveRampVar(t, ramps, rootName, rampName, ink)
			bg := resolveRampVar(t, ramps, rootName, rampName, "var("+surface+")")
			if r := contrastRatio(t, fg, bg); r < 4.5 {
				t.Errorf("danger-outline ink in the %s ramp on %s = %.2f:1, below 4.5:1 — the base rule must stay theme-aware (M1)", rampName, surface, r)
			}
		}
	}
}
