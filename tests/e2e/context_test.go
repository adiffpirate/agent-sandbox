package e2e

import "testing"

// TestCreateSandboxResolvesContext pins the dynamic context window end to end
// against the live daemon. The stub model server publishes context_length
// 512000 (tests/dev/stub-llm.py), so a create with NO manual context must
// detect it — the old hardcoded 124000 silently capped every OpenCode sandbox
// regardless of the model.
//
// The manual-override branch is pinned at the handler level instead
// (internal/api TestCreateSandboxResolvesContext runs both branches through the
// real createSandbox handler against a stub, with no VM), so this live test
// boots exactly ONE sandbox. The harness budget fits one 4 GB VM, and a create
// that is not waited out leaves its VM booting in the background — the cleanup
// then races the in-flight create job and the VM outlives the test, colliding
// with the next scenario's memory/port budget. So the create job is waited to a
// terminal state here; the registered cleanup then stops a fully-created
// sandbox cleanly.
func TestCreateSandboxResolvesContext(t *testing.T) {
	ensureGolden(t)

	sb, job := createSandboxWithJob(t, sandboxOptions{Name: "ctx-detect", Model: "stub-model"})
	// The resolved context is stored synchronously at create time and rides the
	// create response — assert it before the (slower) VM lifecycle completes.
	if sb.Settings.ContextSize != 512000 {
		t.Fatalf("no context → context_size = %d, want detected 512000", sb.Settings.ContextSize)
	}
	if done := waitJob(t, job.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("ctx-detect create job = %+v", done)
	}
}