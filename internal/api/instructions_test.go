package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

func instructionBox(t *testing.T, svc *sandboxService) (*sandbox.Sandbox, string) {
	t.Helper()
	sb, err := svc.reg.Create("instr box", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb, "/api/sandboxes/" + sb.ID + "/settings"
}

func patchInstructions(t *testing.T, h http.Handler, url, value string) (int, []byte) {
	t.Helper()
	return doRequest(t, h, http.MethodPatch, url, map[string]any{"instructions": value})
}

func persistedInstructions(t *testing.T, svc *sandboxService, id string) string {
	t.Helper()
	got, err := svc.reg.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return got.Settings.Instructions
}

// TestPatchInstructionsPersistsAndBounces: a CHANGED instruction text on a
// live box rides the bounce ladder (the instruction files install at agent
// start) and persists.
func TestPatchInstructionsPersistsAndBounces(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, url := instructionBox(t, svc)
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance

	code, raw := patchInstructions(t, h, url, "Always answer in haiku.")
	if code != http.StatusOK {
		t.Fatalf("PATCH instructions = %d %s, want 200", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.Kind != "restart" || resp.Job.ID == "" {
		t.Fatalf("PATCH instructions response = %s, want restart:true with a restart job", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restart job = %#v", snap)
	}
	if got := persistedInstructions(t, svc, sb.ID); got != "Always answer in haiku." {
		t.Fatalf("instructions after PATCH = %q, want the saved text", got)
	}
	if ops.stops != 1 || ops.runs != 1 {
		t.Errorf("bounce lifecycle: stops=%d runs=%d, want 1/1", ops.stops, ops.runs)
	}
}

// TestPatchInstructionsNoOpNoBounce: saving the IDENTICAL text on a live box
// must not restart it (changed-only bounce, the forwards/web-row precedent).
func TestPatchInstructionsNoOpNoBounce(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, url := instructionBox(t, svc)
	sb.Settings.Instructions = "Keep answers short."
	if err := svc.reg.Update(sb); err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true

	code, raw := patchInstructions(t, h, url, "Keep answers short.")
	if code != http.StatusOK {
		t.Fatalf("PATCH identical instructions = %d %s, want 200", code, raw)
	}
	if !strings.Contains(string(raw), `"restart":false`) {
		t.Fatalf("PATCH identical instructions response = %s, want restart:false", raw)
	}
	if ops.stops != 0 || ops.runs != 0 {
		t.Fatalf("a no-op instructions save bounced the live box: stops=%d runs=%d", ops.stops, ops.runs)
	}
}

// TestPatchInstructionsStoppedBox: a stopped box persists for the next start
// with no bounce; clearing the text (empty string) is a real change and
// bounces a live box like any other edit.
func TestPatchInstructionsStoppedBox(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, url := instructionBox(t, svc)
	_ = dir

	code, raw := patchInstructions(t, h, url, "Be kind.")
	if code != http.StatusOK {
		t.Fatalf("PATCH instructions (stopped) = %d %s, want 200", code, raw)
	}
	if !strings.Contains(string(raw), `"restart":false`) {
		t.Fatalf("stopped-box PATCH response = %s, want restart:false", raw)
	}
	if got := persistedInstructions(t, svc, sb.ID); got != "Be kind." {
		t.Fatalf("instructions after stopped PATCH = %q, want the saved text", got)
	}
	if ops.stops != 0 || ops.runs != 0 {
		t.Fatalf("a stopped-box PATCH queued jobs: stops=%d runs=%d", ops.stops, ops.runs)
	}

	// Clearing on a LIVE box is a change: bounce, and the text empties.
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true
	code, raw = patchInstructions(t, h, url, "")
	if code != http.StatusOK {
		t.Fatalf("PATCH clear = %d %s, want 200", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart {
		t.Fatalf("clearing instructions on a live box = %s, want restart:true", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("clear job = %#v", snap)
	}
	if got := persistedInstructions(t, svc, sb.ID); got != "" {
		t.Fatalf("instructions after clear = %q, want empty", got)
	}
}

// TestPatchInstructionsTooLong: the cap refuses with invalid_instructions
// and persists nothing.
func TestPatchInstructionsTooLong(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, url := instructionBox(t, svc)
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true

	long := strings.Repeat("a", 8001)
	code, raw := patchInstructions(t, h, url, long)
	if code != http.StatusBadRequest || !strings.Contains(string(raw), "invalid_instructions") {
		t.Fatalf("PATCH 8001-char instructions = %d %s, want 400 invalid_instructions", code, raw)
	}
	if got := persistedInstructions(t, svc, sb.ID); got != "" {
		t.Fatalf("refused PATCH persisted %q, want nothing", got)
	}
	if ops.stops != 0 || ops.runs != 0 {
		t.Fatalf("a refused PATCH queued jobs: stops=%d runs=%d", ops.stops, ops.runs)
	}

	// Exactly at the cap is accepted.
	code, raw = patchInstructions(t, h, url, strings.Repeat("a", 8000))
	if code != http.StatusOK {
		t.Fatalf("PATCH 8000-char instructions = %d %s, want 200", code, raw)
	}
}
