package api

import (
	"net/http"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/update"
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
	// Version echoes the package-level build stamp.
	Version string `json:"version"`
	// Update is the About card's version verdict (Task 8): always present,
	// with latest/checkedAt filled only after a successful check job.
	Update updateStateDTO `json:"update"`
	// Branch is the About card's branch-tracking section: present only when
	// a deploy manifest exists (install.sh --dev); verdict fields only after
	// a successful branch check. Release deployments never see it.
	Branch *branchStateDTO `json:"branch,omitempty"`
}

// branchStateDTO is the additive "branch" section of the diagnostics DTO.
// Identity fields ride the manifest; the verdict fields ride a successful
// check (an upgrade is never claimed on evidence the panel has not seen).
type branchStateDTO struct {
	Branch    string `json:"branch,omitempty"`
	Commit    string `json:"commit,omitempty"`
	Checkout  string `json:"checkout,omitempty"`
	Behind    int    `json:"behind,omitempty"`
	Ahead     int    `json:"ahead,omitempty"`
	Dirty     bool   `json:"dirty,omitempty"`
	CheckedAt string `json:"checkedAt,omitempty"`
	ErrText   string `json:"errText,omitempty"`
}

// updateStateDTO is the additive "update" section of the diagnostics DTO.
// current is always this daemon's build stamp; latest and checkedAt stay
// omitted until a check has succeeded (an update is never claimed on
// evidence the panel has not seen).
type updateStateDTO struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	UpToDate  bool   `json:"upToDate"`
	CheckedAt string `json:"checkedAt,omitempty"`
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

	var branch *branchStateDTO
	if stamp, err := update.ReadDeployStamp(deployStampPath(s.stateDir)); err == nil {
		branch = &branchStateDTO{Branch: stamp.Branch, Commit: stamp.Commit, Checkout: stamp.Checkout}
		s.branchMu.Lock()
		if c := s.lastBranch; c != nil {
			branch.CheckedAt = c.checkedAt.Format(time.RFC3339)
			branch.ErrText = c.errText
			if c.errText == "" {
				branch.Behind, branch.Ahead, branch.Dirty = c.Behind, c.Ahead, c.Dirty
			}
		}
		s.branchMu.Unlock()
	}

	update := updateStateDTO{Current: Version}
	s.updateMu.Lock()
	if c := s.lastUpdate; c.ok() {
		update.Latest = c.latest.Version
		update.UpToDate = c.upToDate
		update.CheckedAt = c.checkedAt.Format(time.RFC3339)
	}
	s.updateMu.Unlock()

	writeJSON(w, http.StatusOK, diagnosticsResponse{
		Prereqs:        rows,
		Golden:         golden,
		Sessions:       sessions.Count(),
		DiskFreeMB:     freeMB,
		MemAvailableMB: memMB,
		Version:        Version,
		Update:         update,
		Branch:         branch,
	})
}
