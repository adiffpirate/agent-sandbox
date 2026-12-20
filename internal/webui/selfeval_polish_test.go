// selfeval_polish_test.go — pins for the self-evaluation round 1 cosmetic
// fixes (SDD self-eval-round-1.md, rounds 1 + 1c). Two residuals, both fixed
// here so the final reviewer round starts from a clean surface:
//
//	Minor-1: a management card's verbs rode as LOOSE siblings of the icon and
//	  body, so on a phone row the card wrapped them one-by-one and stranded a
//	  lone left-aligned verb under the icon column (Password card, shots
//	  90/96; same family on the server page's model card, shot 91). The verbs
//	  now ride in ONE .card-actions group: it wraps whole, and the 640px rule
//	  pins a wrapped group flush to the card's content right edge.
//	Minor-2: files rows wrapped guest-authored names with word-break:
//	  break-all, shredding every word at the line edge even when it fit whole
//	  on the next line (shot 92). overflow-wrap: anywhere wraps at spaces and
//	  hyphens first and splits a token only when it cannot fit a line — and
//	  shrinks min-content, so a flex row can always shrink instead of
//	  overflowing at 390px.
//
// Rules honoured: no new color tokens, no raw hex in any new/changed block
// (the map below is the round-1 inventory, hex-swept like every other polish
// inventory), pins in lockstep with the browser contract (the phone panel
// geometry pin lives in TestHomebaseAssistant step 9; the cardAction helper
// finds verbs with a descendant selector, so the group is invisible to it).
package webui

import (
	"strings"
	"testing"
)

func TestSelfEvalRound1CSSPolish(t *testing.T) {
	css := mustReadCSS(t)
	m640 := braceBlock(t, css, "@media (max-width: 640px)")

	// Minor-1: the action group. Base geometry matches the old loose-sibling
	// rhythm (16px gap, centered) so desktop is unchanged; the :empty guard
	// keeps an action-less card's geometry identical to a card with no group.
	group := cssBlock(t, css, ".card-actions {")
	for _, want := range []string{"display: flex", "align-items: center", "gap: 16px"} {
		if !strings.Contains(group, want) {
			t.Errorf(".card-actions lost %q — the verbs must ride in one flex group, not loose siblings (Minor-1)", want)
		}
	}
	emptyGroup := cssBlock(t, css, ".card-actions:empty {")
	if !strings.Contains(emptyGroup, "display: none") {
		t.Errorf(".card-actions:empty does not leave the flow — an action-less card would gain a phantom 16px gap")
	}
	groupPhone := cssBlock(t, m640, ".mgmt-card .card-actions {")
	if m := cssToken(t, groupPhone, "margin-left"); m != "auto" {
		t.Errorf("the 640px action group margin-left = %q, want auto — a wrapped group must pin to the card's right edge, never strand left (Minor-1)", m)
	}

	// Minor-2: graceful name wrapping on both the label and the folder button.
	fileName := cssBlock(t, css, ".file-name {")
	if !strings.Contains(fileName, "overflow-wrap: anywhere") {
		t.Errorf(".file-name does not wrap gracefully — long guest names shred mid-word (Minor-2)")
	}
	if strings.Contains(fileName, "word-break: break-all") {
		t.Errorf(".file-name still carries word-break: break-all — the mid-word shredder is gone by contract (Minor-2)")
	}
	nameBtn := cssBlock(t, css, ".name-btn {")
	if !strings.Contains(nameBtn, "overflow-wrap: anywhere") {
		t.Errorf(".name-btn does not wrap gracefully — folder buttons shred mid-word (Minor-2)")
	}
	if strings.Contains(nameBtn, "word-break: break-all") {
		t.Errorf(".name-btn still carries word-break: break-all (Minor-2)")
	}

	// No raw hex anywhere in the round-1 blocks: the token ramp is the only
	// palette. The WHOLE 640px block rides the existing Task 10/11 sweeps;
	// these are the blocks THIS round changed.
	for name, block := range map[string]string{
		".card-actions":                    group,
		".card-actions:empty":              emptyGroup,
		".mgmt-card .card-actions (640px)": groupPhone,
		".file-name":                       fileName,
		".name-btn":                        nameBtn,
	} {
		if strings.Contains(block, "#") {
			t.Errorf("%s uses a raw hex color — the round-1 polish stays on the token ramp", name)
		}
	}
}

func TestSelfEvalRound1JSWiring(t *testing.T) {
	// Minor-1: both mgmtCard implementations route their verbs through the
	// group node, and every post-build append (password card, address copy,
	// files open) lands in the group too — a loose card.appendChild(button)
	// is exactly the orphan-verb wiring this round removed.
	page := readWebFile(t, "js/views/sandboxpage.js")
	for _, want := range []string{
		`el("div", "card-actions")`,
		"actionsNode.appendChild(action)",
		"built.actionsNode.appendChild(reveal)",
		"built.actionsNode.appendChild(copy)",
		"built.actionsNode.appendChild(change)",
		"addressCard.actionsNode.appendChild(copyAddress)",
		"filesCard.actionsNode.appendChild(openFiles)",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("sandboxpage.js lost %q — the card verbs must ride in the action group (Minor-1)", want)
		}
	}
	if strings.Contains(page, "built.card.appendChild(reveal)") {
		t.Errorf("sandboxpage.js still appends Reveal as a loose card child — the orphan-verb wiring is back (Minor-1)")
	}

	server := readWebFile(t, "js/views/server.js")
	for _, want := range []string{
		`el("div", "card-actions")`,
		"actionsNode.appendChild(action)",
	} {
		if !strings.Contains(server, want) {
			t.Errorf("server.js lost %q — the model card's verb must ride in the action group (Minor-1)", want)
		}
	}
}
