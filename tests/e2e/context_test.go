package e2e

import "testing"

// TestCreateSandboxResolvesContext pins the dynamic context window end to end
// against the live daemon. The stub model server publishes context_length
// 512000 (tests/dev/stub-llm.py), so:
//
//   - a create with NO manual context detects the server's window (512000), and
//   - an explicit context overrides detection (manual wins).
//
// This is the regression pin for the old hardcoded 124000: with it gone, the
// stored context_size follows the model server, not a constant. The create
// response carries the resolved settings, so the assertion reads them straight
// from the POST /api/sandboxes reply (the createSandbox harness stops+deletes
// the sandbox afterwards either way).
func TestCreateSandboxResolvesContext(t *testing.T) {
	ensureGolden(t)

	detected := createSandbox(t, sandboxOptions{Name: "ctx-detect", Model: "stub-model"})
	if detected.Settings.ContextSize != 512000 {
		t.Fatalf("no context → context_size = %d, want detected 512000", detected.Settings.ContextSize)
	}

	manual := createSandbox(t, sandboxOptions{Name: "ctx-manual", Model: "stub-model", Context: 999999})
	if manual.Settings.ContextSize != 999999 {
		t.Fatalf("manual context → context_size = %d, want 999999", manual.Settings.ContextSize)
	}
}