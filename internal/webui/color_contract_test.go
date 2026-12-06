package webui

// Color contract (AGENTS.md): green/amber/red carry meaning and keep
// their HUE across themes — a theme may change lightness, never the color
// family (green=healthy, amber=recoverable caution, red=broken). A past
// dark palette made --status-live AMBER, silently re-signaling every
// healthy line yellow in dark mode; the partner caught it by eye. This
// file makes it a machine rule. Runtime hue checks live in the browser
// suite (scenario d); this one pins the tokens themselves.

import (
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

func TestSemanticColorsKeepHueAcrossAllThemes(t *testing.T) {
	data, err := os.ReadFile("web/css/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)
	themes := map[string]string{
		"light (default :root)": cssBlock(t, css, ":root {"),
		"prefers-dark":          cssBlock(t, css, ":root:not([data-theme]) {"),
		"explicit dark":         cssBlock(t, css, `[data-theme="dark"] {`),
	}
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
	// is how a bug hides in half the dark implementations.
	pd := cssBlock(t, css, ":root:not([data-theme]) {")
	ed := cssBlock(t, css, `[data-theme="dark"] {`)
	for _, tok := range []string{"--status-live", "--danger"} {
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

// The calm-console redesign retires the burnt-orange accent for a single deep,
// refined blue — the one deliberate action colour. Pin it: --accent must be
// BLUE-dominant in EVERY theme ramp, so it can never read as status (green),
// caution (amber), or danger (red). A future palette drifting the accent back
// toward orange (the "dated" tell this redesign exists to remove) fails here.
func TestAccentIsDeepBlueAcrossAllThemes(t *testing.T) {
	data, err := os.ReadFile("web/css/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)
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
	data, err := os.ReadFile("web/css/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)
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
