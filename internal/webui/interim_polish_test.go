package webui

// Interim-review fix round (round 3) pins: the seven minors the two interim
// UI/UX reviews (A: MIN-1..4 + the D-series duplicates; B: D-1..4) queued,
// closed in one commit. Every pin below was mutation-confirmed: the mutation
// named in its comment fails THIS pin and nothing else.

import (
	"strings"
	"testing"
)

// TestInterimMin1AssistantStoppedStartDoor pins interim MIN-1/D-4: the
// stopped assistant state card carries the shared Start door (the stopped
// page header's verb) paired with the Back link — the card names "Start it to
// open the assistant", so it offers it. Mutation-confirmed: deleting the
// start button block fails this pin.
func TestInterimMin1AssistantStoppedStartDoor(t *testing.T) {
	asb := readWebFile(t, "js/views/assistant.js")

	// The pinned reason copy stays verbatim (the copy contract).
	if !strings.Contains(asb, "This sandbox is not running. Start it to open the assistant.") {
		t.Errorf("assistant.js lost the pinned stopped reason sentence — the card's copy contract (Task 12)")
	}
	// The stopped branch of stateCard builds the door with the page header's
	// handler shape: POST the start job, disable in flight, toast the
	// server's refusal, re-read (refreshState) so the card converges.
	card := jsSlice(t, asb, "function stateCard(state) {", "/* The full-bleed frame stage")
	if !strings.Contains(card, `el("button", "btn btn-primary", "Start")`) {
		t.Errorf("stateCard has no Start button — the stopped card names the action without offering it (interim MIN-1)")
	}
	if !strings.Contains(card, "start.disabled = !!activeJobFor(params.id);") {
		t.Errorf("stateCard's Start door is not gated on an in-flight job for this sandbox — a second start would 409 (interim MIN-1)")
	}
	if !strings.Contains(card, "row.appendChild(back);") {
		t.Errorf("stateCard's Start door is not paired with the Back link (interim MIN-1)")
	}
	for _, want := range []string{
		`startJob("/api/sandboxes/" + encodeURIComponent(params.id) + "/start")`,
		"button.disabled = true;",
		"toast(err instanceof ApiError ? err.message",
		"refreshState();",
	} {
		if !strings.Contains(asb, want) {
			t.Errorf("assistant.js lost the Start door's handler pattern %q — same shape as the stopped page header (interim MIN-1)", want)
		}
	}
	// The job this door starts is followed to its terminal frame: the route
	// owns no poller, so convergence (started -> frame, failed -> re-armed
	// door) rides the SSE stream.
	if !strings.Contains(asb, "function followStartJob(job, button) {") || !strings.Contains(asb, "jobEventSource(job.id)") {
		t.Errorf("assistant.js does not follow the started job — a failed start would strand a disabled door (interim MIN-1)")
	}
	// The missing/noport cards keep their single way back: nothing to start.
	if n := strings.Count(card, `state === "stopped"`); n != 1 {
		t.Errorf("stateCard gates the Start door on %d stopped branches, want exactly 1 — the missing/noport cards have nothing to start", n)
	}
}

// TestInterimMin2RestoreDestructiveFamily pins interim MIN-2/D-2: restoring
// REPLACES the assistant's home, so its modal wears the destructive family's
// treatment — red paper, danger-outline commit, M-5 neutral Cancel — while
// the body copy stays verbatim. Mutation-confirmed: any of the three swapped
// back fails this pin.
func TestInterimMin2RestoreDestructiveFamily(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")

	backups := jsSlice(t, mod, "function backups() {", "/* ---- Card 9: Delete")
	if !strings.Contains(backups, `button("Restore", "btn-danger-outline")`) {
		t.Errorf("Restore commit is not the danger outline — an overwrite must not wear the safe cobalt fill (interim MIN-2/D-2)")
	}
	if !strings.Contains(backups, `variant: "card-red"`) {
		t.Errorf("Restore modal is not on the red paper — a danger-outline commit on a theme-flipped surface measured 2.54:1 in dark (interim MIN-2/D-2)")
	}
	if !strings.Contains(backups, `button("Cancel", "btn-outline btn-cancel-neutral")`) {
		t.Errorf("Restore Cancel is not neutral — inside a red card only the commit verb wears red (M-5 rule, extended by D-2)")
	}
	// The body copy stays verbatim (the task's constraint).
	for _, want := range []string{
		"The backup's files replace the assistant's home inside the sandbox.",
		"Stop the sandbox before restoring.",
	} {
		if !strings.Contains(backups, want) {
			t.Errorf("Restore modal lost the pinned body copy %q — keep the body copy (interim MIN-2)", want)
		}
	}
	// The door on the Reset card stays OUT of the commit weight (the modal
	// is the destructive surface; the card door is not). Final re-review
	// MIN-7/CAR-2 moved it from an equal-weight red pill to the quiet floor
	// weight — the door census in task10's TestModalVerbWeights pins the
	// quiet door and forbids the pill coming back.
	page := readWebFile(t, "js/views/sandboxpage.js")
	if !strings.Contains(page, `el("button", "btn btn-quiet", "Restore a backup")`) {
		t.Errorf("sandboxpage.js lost the Restore-a-backup door on the Reset card")
	}
}

// TestInterimMin3WizardNextGated pins interim MIN-3: while the blocking
// no-system-image gate notice shows, the wizard's Next is disabled on every
// step (the notice's System Settings link stays the exit) — and with an image
// the wizard walks as before. Mutation-confirmed: restoring the step-4-only
// condition (or dropping the disable) fails this pin.
func TestInterimMin3WizardNextGated(t *testing.T) {
	wiz := readWebFile(t, "js/views/wizard.js")

	nav := jsSlice(t, wiz, "function renderStep() {", "/* ------------------------------ create")
	if !strings.Contains(nav, "if (goldenMissing()) {") || !strings.Contains(nav, "next.disabled = true;") {
		t.Fatalf("renderStep does not disable Next under the gate — the walk pretends to proceed into a refusal (interim MIN-3)")
	}
	if strings.Contains(nav, "step === 4 && goldenMissing()") {
		t.Errorf("renderStep gates the disable on step 4 only — interim MIN-3 blocks the walk at step 1 too")
	}
	// The notice's System Settings link remains the exit (the m2 contract).
	if !strings.Contains(wiz, `link.href = "#/server"`) {
		t.Errorf("wizard.js lost the gate notice's System Settings link — the exit with Next disabled")
	}
	// The disable carries a title: a disabled verb without a why reads dead.
	if !strings.Contains(nav, "next.title =") {
		t.Errorf("renderStep's gated Next carries no title explaining why")
	}
}

// TestInterimD1SystemImageCardLabel pins interim D-1: the System image
// card's door is labelled by the fact it acts on — "Build" while no image
// exists, "Rebuild" once one does — with the click semantics identical (the
// same rebuildDialog). Mutation-confirmed: reverting to the unconditional
// "Rebuild" fails this pin.
func TestInterimD1SystemImageCardLabel(t *testing.T) {
	srv := readWebFile(t, "js/views/server.js")

	card := jsSlice(t, srv, "function systemImageCard() {", "function modelCard() {")
	if !strings.Contains(card, `goldenState.present ? "Rebuild" : "Build"`) {
		t.Errorf("systemImageCard's action label is not conditional on the image's presence — the first-build door says \"Rebuild\" beside \"Not built\" (interim D-1)")
	}
	if !strings.Contains(card, "rebuildDialog()") {
		t.Errorf("systemImageCard's door no longer opens the rebuild dialog — the click semantics must stay identical (interim D-1)")
	}
	if !strings.Contains(card, `serverJobRunning()`) {
		t.Errorf("systemImageCard's door lost its busy gate")
	}
}

// TestInterimD3StopCommitAmberOutline pins interim D-3's ruling side: the
// Stop modal's commit wears the amber paper's outline — the door's own
// treatment — because the amber outline clears AA on both fixed papers in
// every ramp (the measurement pin lives in color_contract_test:
// TestAmberOutlineClearsBothFixedPapers). The modal keeps the amber paper
// and the verbatim digest one-liner. Mutation-confirmed: swapping the commit
// back to btn-primary fails this pin.
func TestInterimD3StopCommitAmberOutline(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")

	stop := jsSlice(t, mod, "function stop() {", "/* ---- Card 8: Reset")
	if !strings.Contains(stop, `button("Stop", "btn-outline")`) {
		t.Errorf("Stop commit is not the amber paper's outline — the modal and its door must wear one treatment (interim D-3)")
	}
	if !strings.Contains(stop, `variant: "card-amber"`) {
		t.Errorf("Stop modal lost the amber paper")
	}
	if !strings.Contains(stop, "The assistant goes offline. Nothing is lost.") {
		t.Errorf("Stop modal lost the pinned digest one-liner")
	}
}

// TestInterimMin4AssistantContextHelper pins interim MIN-4: the Assistant
// modal carries the wizard's blank-means-detect meaning as ADJACENT helper
// copy — the wizard's clauses verbatim, reframed for this modal's true
// contract — beside the pinned "The model's context window, in tokens."
// sentence, which stays verbatim. Mutation-confirmed: dropping the mirror
// line fails this pin.
func TestInterimMin4AssistantContextHelper(t *testing.T) {
	mod := readWebFile(t, "js/views/sandboxmodals.js")
	wiz := readWebFile(t, "js/views/wizard.js")

	// The wizard's own sentence stays verbatim (its pin in (b) reads it).
	if !strings.Contains(wiz, "Leave blank to detect it from the model server; 256000 is used when detection fails.") {
		t.Errorf("wizard.js lost the pinned context-window helper sentence")
	}
	// The modal: pinned sentence verbatim + the mirrored meaning adjacent.
	if !strings.Contains(mod, "The model's context window, in tokens.") {
		t.Errorf("Assistant modal lost the pinned context-window helper sentence")
	}
	if !strings.Contains(mod, "detect it from the model server; 256000 is used when detection fails") {
		t.Errorf("Assistant modal does not mirror the wizard's detect/fallback meaning (interim MIN-4)")
	}
	if !strings.Contains(mod, "This box keeps the resolved number, so it must stay positive.") {
		t.Errorf("Assistant modal's mirror sentence lost the modal-true half (an existing box keeps a resolved positive number — blank is refused there)")
	}
}
