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
	err := CanStart(running, "8G", 7700, 0)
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
	if err := CanStart(running, "4G", 9638, 0); err != nil {
		t.Errorf("exact boundary 8192 <= 9638*0.85 refused: %v", err)
	}
	if err := CanStart(running, "4G", 9637, 0); err == nil {
		t.Error("8192 > 9637*0.85 must be refused")
	}
	if err := CanStart(running, "8G", 100000, 0); err != nil {
		t.Errorf("ample memory refused: %v", err)
	}
	if err := CanStart(nil, "", 100000, 0); err == nil {
		t.Error("empty memory size accepted")
	}
}

// TestCanStartWebReserve: the reserve argument comes straight off the 85%
// budget (the arithmetic seam; the api layer decides the value — 512 today).
// 4G alone fits in 6175*0.85=5248.75 with a 1152 MB sample reserve, and is
// refused one MB lower.
func TestCanStartWebReserve(t *testing.T) {
	if err := CanStart(nil, "4G", 6175, 1152); err != nil {
		t.Errorf("4096+1152 <= 6175*0.85 refused: %v", err)
	}
	if err := CanStart(nil, "4G", 6174, 1152); err == nil {
		t.Error("4096 > 6174*0.85-1152 must be refused")
	}
	// The reserve rides the same budget as the running VMs.
	running := []*sandbox.Sandbox{sbWithMemory("Web Box", "4G")}
	if err := CanStart(running, "4G", 10576, 0); err != nil {
		t.Errorf("web-off pair must fit: %v", err)
	}
	if err := CanStart(running, "4G", 10576, 1152); err == nil {
		t.Error("4G+4G+1152 reserve on a 10576 MB host must be refused")
	}
}
