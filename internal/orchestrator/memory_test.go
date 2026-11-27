package orchestrator

import (
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

func sbWithMemory(name, memory string) *sandbox.Sandbox {
	return &sandbox.Sandbox{Name: name, Settings: sandbox.Settings{Memory: memory}}
}

// TestCanStartRefusesAndNames: the refusal is an honest sentence naming what
// the operator must stop (spec's memory-refusal matrix).
func TestCanStartRefusesAndNames(t *testing.T) {
	running := []*sandbox.Sandbox{sbWithMemory("Kitchen Notes", "4G")}
	err := CanStart(running, "8G", 7700)
	if err == nil {
		t.Fatal("CanStart accepted 4G+8G on a 7700 MB host")
	}
	want := "not enough free memory on this server. Stop Kitchen Notes first."
	if err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if !strings.Contains(err.Error(), "Kitchen Notes") {
		t.Errorf("message does not name the running sandbox: %q", err)
	}
}

// TestCanStartHeadroomBoundary: budget is availMB * 0.85 and equality is OK.
func TestCanStartHeadroomBoundary(t *testing.T) {
	running := []*sandbox.Sandbox{sbWithMemory("Kitchen Notes", "4G")}
	if err := CanStart(running, "4G", 9638); err != nil {
		t.Errorf("exact boundary 8192 <= 9638*0.85 refused: %v", err)
	}
	if err := CanStart(running, "4G", 9637); err == nil {
		t.Error("8192 > 9637*0.85 must be refused")
	}
	if err := CanStart(running, "8G", 100000); err != nil {
		t.Errorf("ample memory refused: %v", err)
	}
	if err := CanStart(nil, "", 100000); err == nil {
		t.Error("empty memory size accepted")
	}
}
