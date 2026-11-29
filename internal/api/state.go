package api

import (
	"encoding/json"
	"net/http"
	"os"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

type sandboxState struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Agent        string `json:"agent"`
	Memory       string `json:"memory"`
	AgentWebPort int    `json:"agentWebPort"`
}

type stampState struct {
	Hermes   string `json:"hermes"`
	OpenCode string `json:"opencode"`
	Built    string `json:"built"`
	Builder  string `json:"builder"`
}

type goldenState struct {
	Present bool        `json:"present"`
	Stamp   *stampState `json:"stamp,omitempty"`
}

type serverState struct {
	Hostname       string `json:"hostname"`
	MemAvailableMB int    `json:"memAvailableMB"`
	PanelPort      int    `json:"panelPort"`
}

// activeJobDTO is the trimmed live-job entry GET /api/state carries: the
// dashboard needs identity and status only. Full steps and log tails stay on
// GET /api/jobs/{id} (jobs.Snapshot is the complete shape there).
type activeJobDTO struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	SandboxID string `json:"sandboxId"`
	Status    string `json:"status"`
}

type stateResponse struct {
	Sandboxes []sandboxState `json:"sandboxes"`
	Golden    goldenState    `json:"golden"`
	Server    serverState    `json:"server"`
	FirstRun  bool           `json:"firstRun"`
	// Jobs lists only jobs that are still running. It is always an array
	// (empty when idle) so views can iterate without null checks.
	Jobs []activeJobDTO `json:"jobs"`
}

// state serves GET /api/state. It deliberately exposes only display data:
// config secrets and per-sandbox .env values never enter the response.
func (h *handler) state(w http.ResponseWriter, _ *http.Request) {
	var sandboxes []*sandbox.Sandbox
	if h.deps.Reg != nil {
		sandboxes = h.deps.Reg.List()
	}
	items := make([]sandboxState, 0, len(sandboxes))
	for _, sb := range sandboxes {
		status := "off"
		if vm.InstanceRunning(sandbox.PathsFor(h.deps.StateDir, sb.ID).Dir) {
			status = "on"
		}
		items = append(items, sandboxState{
			ID:           sb.ID,
			Name:         sb.Name,
			Status:       status,
			Agent:        sb.Settings.Agent,
			Memory:       sb.Settings.Memory,
			AgentWebPort: sb.Ports.AgentWeb,
		})
	}

	golden := goldenState{}
	if stamp, err := build.ReadStamp(h.deps.StateDir); err == nil {
		golden.Present = true
		golden.Stamp = &stampState{
			Hermes:   stamp.Hermes,
			OpenCode: stamp.OpenCode,
			Built:    stamp.Built,
			Builder:  stamp.Builder,
		}
	}

	hostname, _ := os.Hostname()
	memMB, _ := vm.MemAvailableMB()
	panelPort := 0
	firstRun := h.deps.Cfg == nil
	if h.deps.Cfg != nil {
		// Both reads ride cfgMu so the DTO's firstRun flag and port cannot
		// tear against a concurrent passphrase or boot-time edit commit.
		cfgMu.Lock()
		panelPort = h.deps.Cfg.PanelPort
		firstRun = h.deps.Cfg.PassHash == ""
		cfgMu.Unlock()
	}
	jobDTOs := make([]activeJobDTO, 0)
	for _, snap := range h.svc.jobs.Active() {
		jobDTOs = append(jobDTOs, activeJobDTO{
			ID: snap.ID, Kind: snap.Kind,
			SandboxID: snap.SandboxID, Status: snap.Status,
		})
	}
	resp := stateResponse{
		Sandboxes: items,
		Golden:    golden,
		FirstRun:  firstRun,
		Server: serverState{
			Hostname:       hostname,
			MemAvailableMB: memMB,
			PanelPort:      panelPort,
		},
		Jobs: jobDTOs,
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		// Headers are already sent; nothing sensible can be written here.
		return
	}
}
