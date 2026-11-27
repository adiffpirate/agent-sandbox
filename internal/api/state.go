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

type stateResponse struct {
	Sandboxes []sandboxState `json:"sandboxes"`
	Golden    goldenState    `json:"golden"`
	Server    serverState    `json:"server"`
	FirstRun  bool           `json:"firstRun"`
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
	if h.deps.Cfg != nil {
		panelPort = h.deps.Cfg.PanelPort
	}
	firstRun := h.deps.Cfg == nil || h.deps.Cfg.PassHash == ""
	resp := stateResponse{
		Sandboxes: items,
		Golden:    golden,
		FirstRun:  firstRun,
		Server: serverState{
			Hostname:       hostname,
			MemAvailableMB: memMB,
			PanelPort:      panelPort,
		},
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		// Headers are already sent; nothing sensible can be written here.
		return
	}
}
