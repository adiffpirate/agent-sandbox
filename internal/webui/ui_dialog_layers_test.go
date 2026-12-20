package webui

// Layered-dialog keyboard contract (design §3): a settings modal opened over
// the sandbox panel must own Escape/Tab while it is the topmost dialog, and
// the overlay must yield to it; openOverlay's restoreFocusTo resolves the
// opener at close time so a re-rendered dock gear still receives focus.

import (
	"strings"
	"testing"
)

func TestDialogLayerKeyboardHardening(t *testing.T) {
	ui := readWebFile(t, "js/ui.js")

	modal := jsSlice(t, ui, "function onKeydown(event) {", "\n  }")
	// The first matching onKeydown in ui.js is openModal's; slice its body.
	if !strings.Contains(modal, "if (event.defaultPrevented) return;") {
		t.Errorf("openModal's key handler does not respect event.defaultPrevented — a palette-consumed key would close the modal too")
	}
	if !strings.Contains(modal, `if (event.key === "Tab") {`) {
		t.Errorf("openModal does not trap Tab — focus can leak behind the topmost modal")
	}
	for _, want := range []string{"const first = focusables[0];", "last.focus();", "first.focus();"} {
		if !strings.Contains(modal, want) {
			t.Errorf("openModal Tab containment is missing %q", want)
		}
	}

	if !strings.Contains(ui, "export function openOverlay({ label, className = \"\", onDismiss, restoreFocusTo } = {}) {") {
		t.Errorf("openOverlay lost the restoreFocusTo option")
	}
	if !strings.Contains(ui, "function close(restoreFocus = true) {") {
		t.Errorf("openOverlay close no longer accepts a restoreFocus flag (route teardown must not steal focus)")
	}
	if !strings.Contains(ui, "if (restoreFocus === false) return;") {
		t.Errorf("openOverlay close does not honor restoreFocus === false")
	}
	if !strings.Contains(ui, "typeof restoreFocusTo === \"function\"") {
		t.Errorf("openOverlay does not accept a function restoreFocusTo resolver")
	}
	if !strings.Contains(ui, `if (document.querySelector(".modal-backdrop")) return;`) {
		t.Errorf("openOverlay does not yield Escape/Tab while a modal sits above it")
	}
	// Both handlers respect defaultPrevented (modal + overlay).
	if n := strings.Count(ui, "if (event.defaultPrevented) return;"); n < 2 {
		t.Errorf("ui.js has %d defaultPrevented guards, want at least 2 (modal and overlay)", n)
	}
}
