package api

import (
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/monitor"
)

type monitorSandboxRow struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name"`
	Running bool                   `json:"running"`
	Memory  string                 `json:"memory"`
	Latest  *monitor.SandboxPoint  `json:"latest"`
	Series  []monitor.SandboxPoint `json:"series"`
}

type monitorResponse struct {
	RetentionDays int                 `json:"retentionDays"`
	Window        string              `json:"window"`
	Now           int64               `json:"now"`
	Health        monitor.Health      `json:"health"`
	Latest        *monitor.Sample     `json:"latest"`
	Host          []monitor.HostPoint `json:"host"`
	Sandboxes     []monitorSandboxRow `json:"sandboxes"`
}

type monitoringSettingsDTO struct {
	RetentionDays int   `json:"retentionDays"`
	Presets       []int `json:"presets"`
	MinDays       int   `json:"minDays"`
	MaxDays       int   `json:"maxDays"`
}

func monitoringRetentionDays(cfg *config.ServerConfig) int {
	if cfg == nil {
		return monitor.DefaultRetentionDays
	}
	cfgMu.Lock()
	days := cfg.MonitoringRetentionDays
	cfgMu.Unlock()
	if days < monitor.MinRetentionDays || days > monitor.MaxRetentionDays {
		return monitor.DefaultRetentionDays
	}
	return days
}

const invalidRetentionMessage = "Keep history must be a whole number of days between 1 and 365."

// monitorView serves GET /api/monitor: host series + per-sandbox rows joined
// live with the registry (names/order/memory) so renames need no migration.
func (h *handler) monitorView(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("window")
	windowKey := raw
	var window time.Duration
	switch raw {
	case "":
		windowKey = "24h"
		window = 24 * time.Hour
	case "1h":
		window = time.Hour
	case "24h":
		window = 24 * time.Hour
	case "7d":
		window = 7 * 24 * time.Hour
	case "30d":
		window = 30 * 24 * time.Hour
	case "all":
		window = 0
	default:
		WriteError(w, http.StatusBadRequest, "invalid_window", "Window must be one of 1h, 24h, 7d, 30d or all.")
		return
	}

	var snap monitor.Snapshot
	if h.deps.Monitor != nil {
		snap = h.deps.Monitor.View(window)
	} else {
		snap = monitor.Snapshot{
			RetentionDays: monitoringRetentionDays(h.srv.cfg),
			Now:           time.Now().Unix(),
			Health:        monitor.Health{State: monitor.HealthUnknown, Reasons: []string{}},
			Host:          []monitor.HostPoint{},
			Sandboxes:     map[string][]monitor.SandboxPoint{},
		}
	}
	if snap.Health.Reasons == nil {
		snap.Health.Reasons = []string{}
	}
	if snap.Host == nil {
		snap.Host = []monitor.HostPoint{}
	}

	rows := make([]monitorSandboxRow, 0)
	keepID := make(map[string]bool)
	if h.deps.Reg != nil {
		for _, sb := range h.deps.Reg.List() {
			keepID[sb.ID] = true
			series := snap.Sandboxes[sb.ID]
			if series == nil {
				series = []monitor.SandboxPoint{}
			}
			var latest *monitor.SandboxPoint
			if len(series) > 0 {
				p := series[len(series)-1]
				latest = &p
			}
			rows = append(rows, monitorSandboxRow{
				ID:      sb.ID,
				Name:    sb.Name,
				Running: latest != nil && latest.Running,
				Memory:  sb.Settings.Memory,
				Latest:  latest,
				Series:  series,
			})
		}
	}
	latest := snap.Latest
	if latest != nil && h.deps.Reg != nil {
		filtered := make(map[string]monitor.SandboxMetrics, len(keepID))
		for id, m := range latest.Sandboxes {
			if keepID[id] {
				filtered[id] = m
			}
		}
		copied := *latest
		copied.Sandboxes = filtered
		latest = &copied
	}

	writeJSON(w, http.StatusOK, monitorResponse{
		RetentionDays: snap.RetentionDays,
		Window:        windowKey,
		Now:           snap.Now,
		Health:        snap.Health,
		Latest:        latest,
		Host:          snap.Host,
		Sandboxes:     rows,
	})
}

func settingsDTO(days int) monitoringSettingsDTO {
	return monitoringSettingsDTO{
		RetentionDays: days,
		Presets:       monitor.PresetRetentionDays,
		MinDays:       monitor.MinRetentionDays,
		MaxDays:       monitor.MaxRetentionDays,
	}
}

func (h *handler) getMonitoring(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, settingsDTO(monitoringRetentionDays(h.srv.cfg)))
}

func (h *handler) setMonitoring(w http.ResponseWriter, r *http.Request) {
	cfg := h.srv.cfg
	if cfg == nil {
		WriteError(w, http.StatusInternalServerError, "server_error", "Configuration is not available.")
		return
	}
	var body struct {
		RetentionDays float64 `json:"retentionDays"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_retention", invalidRetentionMessage)
		return
	}
	v := body.RetentionDays
	if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v ||
		v < float64(monitor.MinRetentionDays) || v > float64(monitor.MaxRetentionDays) {
		WriteError(w, http.StatusBadRequest, "invalid_retention", invalidRetentionMessage)
		return
	}
	days := int(v)

	cfgMu.Lock()
	previous := cfg.MonitoringRetentionDays
	cfg.MonitoringRetentionDays = days
	err := cfg.Save(filepath.Join(h.srv.stateDir, "config.json"))
	if err != nil {
		cfg.MonitoringRetentionDays = previous
	}
	cfgMu.Unlock()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", fmt.Errorf("save config: %w", err))
		return
	}
	if h.deps.Monitor != nil {
		h.deps.Monitor.SetRetention(days)
	}
	writeJSON(w, http.StatusOK, settingsDTO(days))
}
