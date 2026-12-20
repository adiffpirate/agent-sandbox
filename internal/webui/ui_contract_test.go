package webui

// Layered-dialog keyboard hardening (plan Task 3): openModal and openOverlay
// share one focus trap, both ignore keys already consumed (defaultPrevented),
// an overlay yields Escape/Tab while a modal sits above it, and openOverlay
// accepts restoreFocusTo so a caller (the sandbox settings panel) can resolve
// the current opener at close time or suppress focus restore on route teardown.

import (
	"strings"
	"testing"
)

func TestDialogKeyboardHardening(t *testing.T) {
	ui := readWebFile(t, "js/ui.js")

	for _, want := range []string{
		"function focusableIn(container) {",
		"function trapTab(event, container) {",
		"export function openOverlay({ label, className = \"\", onDismiss, restoreFocusTo } = {})",
		// overlay yields to a modal above it and to an already-consumed key
		"if (event.defaultPrevented) return;",
		`if (document.querySelector(".modal-backdrop")) return;`,
		// restore target evaluated at close time; suppressible with restoreFocus=false
		`const target = typeof restoreFocusTo === "function"`,
		`restoreFocusTo()`,
		`if (restoreFocus === false) return;`,
	} {
		if !strings.Contains(ui, want) {
			t.Errorf("js/ui.js lost layered-dialog contract %q", want)
		}
	}
	// The modal handler gets both the consumed-key guard and Tab containment.
	modalStart := strings.Index(ui, "export function openModal(")
	overlayStart := strings.Index(ui, "export function openOverlay(")
	if modalStart < 0 || overlayStart < 0 || modalStart > overlayStart {
		t.Fatalf("js/ui.js lost openModal/openOverlay ordering")
	}
	modalDy := ui[modalStart:overlayStart]
	for _, want := range []string{
		"if (event.defaultPrevented) return;",
		`if (event.key === "Tab") {`,
		"trapTab(event, modal);",
		"if (event.key === \"Escape\") {",
	} {
		if !strings.Contains(modalDy, want) {
			t.Errorf("js/ui.js openModal handler lost %q", want)
		}
	}
	overlayDy := ui[overlayStart:]
	for _, want := range []string{
		`if (event.key === "Tab") {`,
		"trapTab(event, sheet);",
	} {
		if !strings.Contains(overlayDy, want) {
			t.Errorf("js/ui.js openOverlay handler lost %q", want)
		}
	}
	// The focus trap checks the fixed-safe offsetParent filter and wraps both
	// ends, including Shift+Tab from the first control / dialog padding.
	trapStart := strings.Index(ui, "function trapTab(event, container) {")
	trapEnd := strings.Index(ui, "/* ------------------------------- modals")
	if trapStart < 0 || trapEnd < 0 || trapStart > trapEnd {
		t.Fatalf("js/ui.js lost the shared trapTab helper")
	}
	trap := ui[trapStart:trapEnd]
	for _, want := range []string{
		"focusableIn(container)",
		"event.shiftKey",
		"first.focus()",
		"last.focus()",
		"container.contains(active)",
	} {
		if !strings.Contains(trap, want) {
			t.Errorf("js/ui.js trapTab lost %q", want)
		}
	}
	focusStart := strings.Index(ui, "function focusableIn(container) {")
	focusEnd := strings.Index(ui, "function trapTab(event, container) {")
	if focusStart < 0 || focusEnd < 0 || focusStart > focusEnd {
		t.Fatalf("js/ui.js lost focusableIn(container)")
	}
	for _, want := range []string{"offsetParent !== null", `a[href]`, `button:not([disabled])`} {
		if !strings.Contains(ui[focusStart:focusEnd], want) {
			t.Errorf("js/ui.js focusableIn lost %q", want)
		}
	}
}
