package api

import (
	"net/http"
	"syscall"
)

// prereqDTO is the stable, lower-case JSON shape of a prerequisite row.
// build.PrereqCheck has no JSON tags, so it is mapped explicitly here.
type prereqDTO struct {
	Name     string `json:"name"`
	Help     string `json:"help"`
	OK       bool   `json:"ok"`
	Advisory bool   `json:"advisory"`
}

type diagnosticsResponse struct {
	Prereqs        []prereqDTO `json:"prereqs"`
	Golden         goldenState `json:"golden"`
	Sessions       int         `json:"sessions"`
	DiskFreeMB     int64       `json:"diskFreeMB"`
	MemAvailableMB int         `json:"memAvailableMB"`
	// Version echoes the package-level build stamp. The update channel is
	// deliberately not exposed here yet: the update engine is added by
	// Task 8, and until then there is no channel to report.
	Version string `json:"version"`
}

// diagnostics serves GET /api/server/diagnostics. Failing prereqs are
// advisory information, never a reason to withhold the report: the panel uses
// it to tell the operator what to install before the next rebuild.
func (h *handler) diagnostics(w http.ResponseWriter, _ *http.Request) {
	s := h.srv
	checks := s.checkPrereqs()
	rows := make([]prereqDTO, 0, len(checks))
	for _, check := range checks {
		rows = append(rows, prereqDTO{
			Name: check.Name, Help: check.Help,
			OK: check.OK, Advisory: check.Advisory,
		})
	}

	golden := goldenState{}
	if stamp, err := s.readStamp(s.stateDir); err == nil {
		golden.Present = true
		golden.Stamp = &stampState{
			Hermes:   stamp.Hermes,
			OpenCode: stamp.OpenCode,
			Built:    stamp.Built,
			Builder:  stamp.Builder,
		}
	}

	var freeMB int64
	var stats syscall.Statfs_t
	if err := s.statfsFn(s.stateDir, &stats); err == nil {
		freeMB = int64(stats.Bavail) * int64(stats.Bsize) / (1 << 20)
	}
	memMB, _ := s.memAvailable()
	sessions := s.sessions
	if sessions == nil {
		sessions = h.deps.Sessions
	}

	writeJSON(w, http.StatusOK, diagnosticsResponse{
		Prereqs:        rows,
		Golden:         golden,
		Sessions:       sessions.Count(),
		DiskFreeMB:     freeMB,
		MemAvailableMB: memMB,
		Version:        Version,
	})
}
