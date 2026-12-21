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
// the operator must stop (spec's memory-refusal matrix). The budget charges
// the 2 GB per-VM baseline, not the configured 4G/8G ceiling.
func TestCanStartRefusesAndNames(t *testing.T) {
	running := []*sandbox.Sandbox{sbWithMemory("Kitchen Notes", "4G")}
	err := CanStart(running, "8G", 4818, 0)
	if err == nil {
		t.Fatal("CanStart accepted two 2 GB baselines on a 4818 MB host")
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
// Two VMs count 2 GB each (4096 total; 4096/0.85 = 4818.82); one counts 2048
// (2048/0.85 = 2409.41). Configured 4G vs 8G does not change the admission
// charge.
func TestCanStartHeadroomBoundary(t *testing.T) {
	running := []*sandbox.Sandbox{sbWithMemory("Kitchen Notes", "4G")}
	if err := CanStart(running, "4G", 4819, 0); err != nil {
		t.Errorf("exact boundary 4096 <= 4819*0.85 refused: %v", err)
	}
	if err := CanStart(running, "4G", 4818, 0); err == nil {
		t.Error("4096 > 4818*0.85 must be refused")
	}
	if err := CanStart(running, "8G", 4819, 0); err != nil {
		t.Errorf("an 8G configured ceiling must still count the 2 GB baseline: %v", err)
	}
	if err := CanStart(nil, "4G", 2410, 0); err != nil {
		t.Errorf("one 2 GB baseline on a 2410 MB host refused: %v", err)
	}
	if err := CanStart(nil, "4G", 2409, 0); err == nil {
		t.Error("one 2 GB baseline on a 2409 MB host must be refused")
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
// One baseline (2048 MB) plus a 1152 MB sample reserve fits in
// 3765*0.85=3200.25 and is refused one MB lower; the reserve also rides the
// same budget as a running VM's two baselines (4096 MB).
func TestCanStartWebReserve(t *testing.T) {
	if err := CanStart(nil, "4G", 3765, 1152); err != nil {
		t.Errorf("2048+1152 <= 3765*0.85 refused: %v", err)
	}
	if err := CanStart(nil, "4G", 3764, 1152); err == nil {
		t.Error("2048 > 3764*0.85-1152 must be refused")
	}
	// The reserve rides the same budget as the running VMs.
	running := []*sandbox.Sandbox{sbWithMemory("Web Box", "4G")}
	if err := CanStart(running, "4G", 4819, 0); err != nil {
		t.Errorf("web-off pair must fit: %v", err)
	}
	if err := CanStart(running, "4G", 6175, 1152); err != nil {
		t.Errorf("4096+1152 <= 6175*0.85 refused: %v", err)
	}
	if err := CanStart(running, "4G", 6174, 1152); err == nil {
		t.Error("4096 > 6174*0.85-1152 must be refused")
	}
}
