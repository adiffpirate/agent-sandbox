package webui

// finalfix_polish_test.go — pins for the Final Review B fix rounds
// (.superpowers/sdd/2026-12-20-homebase-sandbox-nav-dock/final-review-b.md).
// The majors commit (M1 chip wrap) lands here; the minors commit extends
// this file with m1–m12. Rules honoured like every polish round: token ramp
// only (no new color tokens, no raw hex in any new/changed block — the sweep
// maps below are the round's inventory), pins in lockstep with the browser
// contract, existing tests never weakened.

import (
	"strings"
	"testing"
)

// TestFinalReviewM1ChipWrap pins the phone state-chip fix (final-review M1,
// shot 91-m06): the System Settings "Not built" chip rendered as a broken
// two-line oval on a 390px card because .state-chip could shrink and split
// its word while .card-title-row refused to wrap. The chip now keeps its
// measured width and whole word (flex:none + white-space:nowrap) and the
// title row wraps, so a narrow card drops the WHOLE chip below the title.
// Mutation-confirmed: removing either declaration fails this pin.
func TestFinalReviewM1ChipWrap(t *testing.T) {
	css := mustReadCSS(t)

	chip := cssBlock(t, css, ".state-chip {")
	if !strings.Contains(chip, "flex: none") {
		t.Errorf(".state-chip lost flex: none — the chip shrinks on a narrow card and the text inside it splits (final-review M1)")
	}
	if !strings.Contains(chip, "white-space: nowrap") {
		t.Errorf(".state-chip lost white-space: nowrap — the chip's word wraps to two lines instead of dropping whole (final-review M1)")
	}

	row := cssBlock(t, css, ".card-title-row {")
	if !strings.Contains(row, "flex-wrap: wrap") {
		t.Errorf(".card-title-row lost flex-wrap: wrap — a squeezed title row splits the chip instead of wrapping it whole below the title (final-review M1)")
	}

	// The round's inventory: no raw hex in the blocks M1 changed (the token
	// ramp is the only palette).
	for name, block := range map[string]string{
		".state-chip":     chip,
		".card-title-row": row,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the M1 fix stays on the token ramp", name)
		}
	}
}
