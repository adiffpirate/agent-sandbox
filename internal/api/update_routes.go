package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/update"
)

// lastUpdateCheck is the server's cached release-channel verdict, written
// by the update-check job and read by the install gate and the diagnostics
// DTO. A failed check overwrites a previous success: only a check that
// succeeded can authorize an install.
type lastUpdateCheck struct {
	latest    *update.Latest
	upToDate  bool
	checkedAt time.Time
	errText   string
}

// ok reports whether this verdict came from a check that succeeded.
func (c *lastUpdateCheck) ok() bool { return c != nil && c.errText == "" && c.latest != nil }

// updateChannelURL resolves the configured override (config field
// update_channel_url; tests and live rehearsals point it at a local server)
// against the built-in default. The read rides cfgMu like every other
// config access on a live request.
func (s *serverService) updateChannelURL() string {
	if s.cfg != nil {
		cfgMu.Lock()
		url := s.cfg.UpdateChannelURL
		cfgMu.Unlock()
		if url != "" {
			return url
		}
	}
	return update.DefaultChannelURL
}

// updateServer handles POST /api/server/update {"action":"check"|"install"}.
// Both verbs answer with the standard {"job": …} envelope on a global-barrier
// job (empty sandboxID): an update owns the whole control plane while it
// runs, exactly like the golden rebuild and a docker pull. The install
// gate is synchronous and honest: with no successful check behind it the
// refusal says to check first; when the check says this is the newest
// release the refusal says that.
func (h *handler) updateServer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	// After a successful install+spawn the swap is done and the stop is
	// merely in flight: further update jobs (a second install most of all)
	// would race the dying process, so refuse honestly.
	if h.srv.restartPending.Load() {
		WriteError(w, http.StatusConflict, "restart_pending", "An update was installed — the server is restarting.")
		return
	}
	// Snapshot the channel at request time so a config edit mid-job cannot
	// redirect a running download (buildGolden's copy-the-config pattern).
	channelURL := h.srv.updateChannelURL()
	switch body.Action {
	case "check":
		j := queueJob(w, h.srv.jobs, "update-check", "", func(j *jobs.Job) error {
			return h.srv.runUpdateCheck(j, channelURL)
		})
		if j != nil {
			writeJSON(w, http.StatusOK, withJob(j))
		}
	case "install":
		h.srv.updateMu.Lock()
		last := h.srv.lastUpdate
		h.srv.updateMu.Unlock()
		if !last.ok() {
			WriteError(w, http.StatusBadRequest, "check_first", "Check for an update first.")
			return
		}
		if last.upToDate {
			WriteError(w, http.StatusBadRequest, "up_to_date", "This version is already the latest.")
			return
		}
		j := queueJob(w, h.srv.jobs, "update-install", "", func(j *jobs.Job) error {
			return h.srv.runUpdateInstall(j, channelURL)
		})
		if j != nil {
			writeJSON(w, http.StatusOK, withJob(j))
		}
	default:
		WriteError(w, http.StatusBadRequest, "bad_request", `Use action "check" or "install".`)
	}
}

// runUpdateCheck is the check job body. It compares the newest release
// against this build's stamped Version and caches the verdict.
func (s *serverService) runUpdateCheck(j *jobs.Job, channelURL string) error {
	j.AppendStep("Checking the release channel")
	j.Log("Asking the release channel for the newest version…")
	latest, upToDate, err := update.Check(context.Background(), channelURL, Version)
	s.updateMu.Lock()
	if err != nil {
		s.lastUpdate = &lastUpdateCheck{errText: err.Error(), checkedAt: time.Now().UTC()}
	} else {
		s.lastUpdate = &lastUpdateCheck{latest: latest, upToDate: upToDate, checkedAt: time.Now().UTC()}
	}
	s.updateMu.Unlock()
	if err != nil {
		return err
	}
	if upToDate {
		j.Log("This server runs the newest release (" + Version + ").")
	} else {
		j.Log("Newer release found: " + latest.Version + " (this server runs " + Version + ").")
	}
	return nil
}

// runUpdateInstall is the install job body. update.Install re-checks the
// channel (it may have moved since the check job) and refuses unless this
// process is running under the user unit; the swap is an atomic rename and
// a successful restart spawn stops this daemon shortly after the job
// returns — so this body returns nil and the restart itself ends the
// process (the job machinery never gets to see anything else).
//
// The step list mirrors what the engine actually does (its honest logf
// lines are the contract: "Downloading…", "Verifying checksum…",
// "Installed <version>. Restarting…"), so the progress bar and step
// caption match reality instead of claiming one flat "Installing".
func (s *serverService) runUpdateInstall(j *jobs.Job, channelURL string) error {
	j.AppendStep("Checking the release channel")
	logf := func(line string) {
		j.Log(line)
		switch {
		case strings.HasPrefix(line, "Downloading"):
			j.AppendStep("Downloading update")
		case strings.HasPrefix(line, "Verifying checksum"):
			j.AppendStep("Verifying checksum")
		case strings.HasPrefix(line, "Installed "):
			j.AppendStep(strings.TrimSuffix(line, ". Restarting…") + " — restarting")
		}
	}
	err := update.Install(context.Background(), channelURL, Version, logf)
	if err == nil {
		s.restartPending.Store(true)
	}
	return err
}
