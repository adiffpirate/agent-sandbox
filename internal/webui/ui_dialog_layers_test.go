package webui

// Layered-dialog keyboard contract (design §3): openModal and openOverlay
// share one focus trap, both respect event.defaultPrevented, an overlay
// yields Escape/Tab while a modal sits above it, and openOverlay accepts
// restoreFocusTo so a caller (the sandbox settings panel) can resolve the
// current opener at close time or suppress focus restore on route teardown.

import (
	"strings"
	"testing"
)

func TestDialogLayerKeyboardHardening(t *testing.T) {
	ui := readWebFile(t, "js/ui.js")

	for _, want := range []string{
		"function focusableIn(container) {",
		"function trapTab(event, container) {",
		"export function openOverlay({ label, className = \"\", onDismiss, restoreFocusTo } = {})",
		"function close(restoreFocus = true) {",
		"if (restoreFocus === false) return;",
		`typeof restoreFocusTo === "function"`,
		`if (document.querySelector(".modal-backdrop")) return;`,
		"trapTab(event, modal);",
		"trapTab(event, sheet);",
	} {
		if !strings.Contains(ui, want) {
			t.Errorf("js/ui.js lost layered-dialog contract %q", want)
		}
	}
	// Both handlers respect defaultPrevented (modal + overlay).
	if n := strings.Count(ui, "if (event.defaultPrevented) return;"); n < 2 {
		t.Errorf("ui.js has %d defaultPrevented guards, want at least 2 (modal and overlay)", n)
	}
	// The shared trap: fixed-safe visibility filter (offsetParent), wraps both
	// ends, pulls escaped focus back, and holds focus on the dialog when empty.
	trapStart := strings.Index(ui, "function trapTab(event, container) {")
	trapEnd := strings.Index(ui, "/* ------------------------------- modals")
	if trapStart < 0 || trapEnd < 0 || trapStart > trapEnd {
		t.Fatalf("js/ui.js lost the shared trapTab helper")
	}
	trap := ui[trapStart:trapEnd]
	for _, want := range []string{
		"offsetParent !== null",
		"event.shiftKey",
		"first.focus()",
		"last.focus()",
		"container.contains(active)",
		"container.focus()",
	} {
		if !strings.Contains(trap, want) {
			t.Errorf("js/ui.js trapTab lost %q", want)
		}
	}
}
