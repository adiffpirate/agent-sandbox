package api

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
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

// lastBranchCheck is the cached branch-tracking verdict, written by the
// update-branch-check job and read by the upgrade gate and the diagnostics
// DTO. A failed check overwrites a previous success: only a check that
// succeeded can authorize an upgrade.
type lastBranchCheck struct {
	Behind    int
	Ahead     int
	Dirty     bool
	Remote    string
	checkedAt time.Time
	errText   string
}

// ok reports whether this verdict came from a check that succeeded.
func (c *lastBranchCheck) ok() bool { return c != nil && c.errText == "" }

// deployStampPath is the manifest install.sh --dev writes into the daemon's
// state dir (branch/commit/checkout/deployed). A daemon without one was not
// installed from a branch checkout and has nothing to track.
func deployStampPath(stateDir string) string { return filepath.Join(stateDir, "deploy.stamp") }

// branchCheckTimeout / branchUpgradeTimeout bound the git/go work of the
// branch jobs: a blackholed origin must not wedge the global job barrier
// forever — the release flow bounds its download the same way (3 minutes).
// The upgrade gets headroom for a real `go build` on slow hardware.
var (
	branchCheckTimeout   = 3 * time.Minute
	branchUpgradeTimeout = 10 * time.Minute
)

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
	case "branch-check":
		j := queueJob(w, h.srv.jobs, "update-branch-check", "", func(j *jobs.Job) error {
			return h.srv.runBranchCheck(j)
		})
		if j != nil {
			writeJSON(w, http.StatusOK, withJob(j))
		}
	case "branch-upgrade":
		// The upgrade gate mirrors the install gate's honesty: no successful
		// branch-check behind it → say so; a manifest-less server has no
		// branch to upgrade from in the first place.
		if h.srv.restartPending.Load() {
			WriteError(w, http.StatusConflict, "restart_pending", "An update was installed — the server is restarting.")
			return
		}
		stamp, err := update.ReadDeployStamp(deployStampPath(h.srv.stateDir))
		if err != nil {
			WriteError(w, http.StatusBadRequest, "no_deploy_manifest",
				"This server has no deploy manifest — install it with ./install.sh --dev to track a branch.")
			return
		}
		h.srv.branchMu.Lock()
		last := h.srv.lastBranch
		h.srv.branchMu.Unlock()
		if !last.ok() {
			WriteError(w, http.StatusBadRequest, "branch_check_first", "Check the tracked branch first.")
			return
		}
		if last.Behind == 0 {
			WriteError(w, http.StatusBadRequest, "branch_up_to_date",
				"The deploy checkout is already up to date with the tracked branch.")
			return
		}
		j := queueJob(w, h.srv.jobs, "update-branch-upgrade", "", func(j *jobs.Job) error {
			return h.srv.runBranchUpgrade(j, stamp)
		})
		if j != nil {
			writeJSON(w, http.StatusOK, withJob(j))
		}
	default:
		WriteError(w, http.StatusBadRequest, "bad_request", `Use action "check", "install", "branch-check", or "branch-upgrade".`)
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

// runBranchCheck is the branch-check job body. It reads the deploy manifest
// (install.sh --dev writes it), compares the deployed commit against
// origin/<branch>, and caches the verdict. The job never mutates the checkout
// beyond the fetch: the verdict only reports.
func (s *serverService) runBranchCheck(j *jobs.Job) error {
	j.AppendStep("Checking the tracked branch")
	stamp, err := update.ReadDeployStamp(deployStampPath(s.stateDir))
	if err != nil {
		s.branchMu.Lock()
		s.lastBranch = &lastBranchCheck{errText: err.Error(), checkedAt: time.Now().UTC()}
		s.branchMu.Unlock()
		return fmt.Errorf("no deploy manifest — this server was not installed with ./install.sh --dev: %w", err)
	}
	j.Log("Asking origin for " + stamp.Branch + "…")
	checkCtx, cancel := context.WithTimeout(context.Background(), branchCheckTimeout)
	defer cancel()
	v, err := update.CheckBranch(checkCtx, stamp)
	s.branchMu.Lock()
	if err != nil {
		s.lastBranch = &lastBranchCheck{errText: err.Error(), checkedAt: time.Now().UTC()}
	} else {
		s.lastBranch = &lastBranchCheck{Behind: v.Behind, Ahead: v.Ahead, Dirty: v.Dirty, Remote: v.RemoteCommit, checkedAt: time.Now().UTC()}
	}
	s.branchMu.Unlock()
	if err != nil {
		return err
	}
	if v.Behind == 0 {
		j.Log("The deploy checkout is up to date with origin/" + stamp.Branch + ".")
	} else {
		j.Log(fmt.Sprintf("%d commits behind origin/%s.", v.Behind, stamp.Branch))
	}
	return nil
}

// runBranchUpgrade is the branch-upgrade job body: re-verify (dirty /
// diverged / behind==0 all refuse inside the engine), fast-forward-pull,
// rebuild, swap through the atomic staging+rename seam, and restart. On
// success the restartPending latch stops further upgrade jobs from racing
// the dying process, exactly like the release install.
func (s *serverService) runBranchUpgrade(j *jobs.Job, stamp update.DeployStamp) error {
	j.AppendStep("Checking the tracked branch")
	logf := func(line string) {
		j.Log(line)
		switch {
		case strings.HasPrefix(line, "Pulling"):
			j.AppendStep("Pulling fast-forward")
		case strings.HasPrefix(line, "Building"):
			j.AppendStep("Building the daemon")
		case strings.HasPrefix(line, "Swapping"):
			j.AppendStep("Swapping the binary")
		case strings.HasPrefix(line, "Installed "):
			j.AppendStep(strings.TrimSuffix(line, ". Restarting…") + " — restarting")
		}
	}
	upgradeCtx, cancel := context.WithTimeout(context.Background(), branchUpgradeTimeout)
	defer cancel()
	err := update.UpgradeBranch(upgradeCtx, stamp, logf)
	if err == nil {
		s.restartPending.Store(true)
	}
	return err
}
