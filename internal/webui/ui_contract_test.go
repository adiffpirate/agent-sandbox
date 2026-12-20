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

// Task 8 modal plumbing (plan Task 8): openModal gains a `wide` option (the
// dialog element rides "modal modal-wide" plus its variant, the CSS pair
// .modal.modal-wide at ~720px), every open handle is tracked in a module
// Set, and the handle's close takes restoreFocus (default true keeps every
// existing caller; false skips the opener restore for teardown paths).
// closeAllModals({ restoreFocus = true } = {}) closes every tracked handle
// through the handle's own idempotent close — the sandbox page cleanup uses
// it on route teardown/401 so a modal opened over a page or panel can never
// survive into the next screen (security-phase-a finding).
func TestModalWideTrackingAndCloseAll(t *testing.T) {
	ui := readWebFile(t, "js/ui.js")

	// The signature carries the wide option.
	if !strings.Contains(ui, `export function openModal({ title, body, actions = [], variant = "", wide = false } = {}) {`) {
		t.Errorf("js/ui.js openModal lost the wide option in its signature")
	}
	// The dialog class: modal + modal-wide (when wide) + the variant — the
	// variant stays last so .modal.card-amber / .modal.card-red keep pairing.
	if !strings.Contains(ui, `el("div", "modal" + (wide ? " modal-wide" : "") + (variant ? " " + variant : ""))`) {
		t.Errorf("js/ui.js openModal does not build the dialog class as modal + modal-wide + variant")
	}
	// The module-level registry of open handles.
	if !strings.Contains(ui, "const openModals = new Set();") {
		t.Errorf("js/ui.js has no module-level openModals Set — closeAllModals needs a registry of open handles")
	}

	modalStart := strings.Index(ui, "export function openModal(")
	overlayStart := strings.Index(ui, "export function openOverlay(")
	if modalStart < 0 || overlayStart < 0 || modalStart > overlayStart {
		t.Fatalf("js/ui.js lost openModal/openOverlay ordering")
	}
	modalDy := ui[modalStart:overlayStart]
	for _, want := range []string{
		"close(restoreFocus = true) {", // the handle close takes the option
		"if (closed) return;",          // close stays idempotent (Escape then close(), closeAllModals, …)
		"openModals.add(handle);",
		"openModals.delete(handle);",
		"if (restoreFocus === false) return;",
	} {
		if !strings.Contains(modalDy, want) {
			t.Errorf("js/ui.js openModal lost %q", want)
		}
	}
	// The deregistration rides inside close, before the backdrop leaves the
	// DOM: a handle must never stay tracked after it is gone.
	iDelete := strings.Index(modalDy, "openModals.delete(handle);")
	iRemove := strings.Index(modalDy, "backdrop.remove();")
	if iDelete < 0 || iRemove < 0 || iDelete > iRemove {
		t.Errorf("js/ui.js openModal must deregister the handle from openModals BEFORE backdrop.remove() (offsets %d/%d)", iDelete, iRemove)
	}

	// closeAllModals: exported, option-shaped, and closing every tracked
	// handle through the handle's own close (each deregisters + detaches
	// itself; the snapshot copy keeps iteration safe while handles leave).
	if !strings.Contains(ui, "export function closeAllModals({ restoreFocus = true } = {}) {") {
		t.Errorf("js/ui.js does not export closeAllModals({ restoreFocus = true } = {})")
	} else {
		all := jsSlice(t, ui, "export function closeAllModals({ restoreFocus = true } = {}) {", "\n}")
		if !strings.Contains(all, "openModals") || !strings.Contains(all, "handle.close(restoreFocus);") {
			t.Errorf("js/ui.js closeAllModals must close every tracked handle via handle.close(restoreFocus) — found %q", all)
		}
	}
}
