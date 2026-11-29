package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
)

// newUpdateChannel is the hermetic stand-in for GitHub's releases/latest
// API used by the route tests: JSON at /latest, files at /dl/<name>. No
// test here may reach the real GitHub channel.
func newUpdateChannel(t *testing.T, tag string, asset []byte, sums string, block <-chan struct{}) string {
	t.Helper()
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, _ *http.Request) {
		if block != nil {
			<-block
		}
		var assets []string
		if asset != nil {
			assets = append(assets, fmt.Sprintf(`{"name":"agentsandboxd-linux-amd64","browser_download_url":%q}`, srv.URL+"/dl/agentsandboxd-linux-amd64"))
		}
		if sums != "" {
			assets = append(assets, fmt.Sprintf(`{"name":"SHA256SUMS.txt","browser_download_url":%q}`, srv.URL+"/dl/SHA256SUMS.txt"))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"tag_name":%q,"assets":[%s]}`, tag, strings.Join(assets, ","))
	})
	mux.HandleFunc("/dl/agentsandboxd-linux-amd64", func(w http.ResponseWriter, _ *http.Request) {
		if asset == nil {
			http.NotFound(w, nil)
			return
		}
		_, _ = w.Write(asset)
	})
	mux.HandleFunc("/dl/SHA256SUMS.txt", func(w http.ResponseWriter, _ *http.Request) {
		if sums == "" {
			http.NotFound(w, nil)
			return
		}
		fmt.Fprint(w, sums)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func updateSumsFor(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) + "  agentsandboxd-linux-amd64\n"
}

func newUpdateTestHandler(t *testing.T, channelURL string) (http.Handler, *jobs.Manager) {
	t.Helper()
	mgr := jobs.NewManager()
	cfg := &config.ServerConfig{UpdateChannelURL: channelURL}
	return NewHandler(Deps{Cfg: cfg, StateDir: t.TempDir(), Jobs: mgr}), mgr
}

// setBuildVersion pins the package Version seam (the ldflag stamp) for one
// test; every update route test names the version it is pretending to run.
func setBuildVersion(t *testing.T, v string) {
	t.Helper()
	previous := Version
	Version = v
	t.Cleanup(func() { Version = previous })
}

func TestUpdateCheckJobEnvelopeAndDTO(t *testing.T) {
	setBuildVersion(t, "v0.4.2")
	asset := []byte("NEWER-BINARY")
	channel := newUpdateChannel(t, "v0.4.3", asset, updateSumsFor(asset), nil)
	h, mgr := newUpdateTestHandler(t, channel+"/latest")

	// Before any check: the DTO carries the current version and nothing else
	// about updates (no latest, no checkedAt).
	rec := serverRequest(t, h, http.MethodGet, "/api/server/diagnostics", nil)
	responseCode(t, rec, http.StatusOK)
	var before map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil {
		t.Fatal(err)
	}
	upd := before["update"].(map[string]any)
	if upd["current"] != "v0.4.2" {
		t.Errorf("update.current = %v, want v0.4.2", upd["current"])
	}
	if _, ok := upd["latest"]; ok {
		t.Errorf("update.latest present before any check: %v", upd)
	}
	if _, ok := upd["checkedAt"]; ok {
		t.Errorf("update.checkedAt present before any check: %v", upd)
	}
	if upd["upToDate"] != false {
		t.Errorf("update.upToDate = %v before a check, want false", upd["upToDate"])
	}

	// The POST answers with the same {"job": …} envelope every job route
	// uses, on a global-barrier job (empty sandboxId).
	rec = serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "check"})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Job.Kind != "update-check" || resp.Job.SandboxID != "" {
		t.Errorf("job = {kind %q sandboxId %q}, want update-check with an empty sandbox id",
			resp.Job.Kind, resp.Job.SandboxID)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusDone {
		t.Fatalf("check job = %+v, want done", snap)
	}

	rec = serverRequest(t, h, http.MethodGet, "/api/server/diagnostics", nil)
	responseCode(t, rec, http.StatusOK)
	var after map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	upd = after["update"].(map[string]any)
	if upd["latest"] != "v0.4.3" {
		t.Errorf("update.latest = %v, want v0.4.3", upd["latest"])
	}
	if upd["upToDate"] != false {
		t.Errorf("update.upToDate = %v, want false when an update exists", upd["upToDate"])
	}
	if at, _ := upd["checkedAt"].(string); at == "" {
		t.Errorf("update.checkedAt = %v, want an RFC3339 timestamp", upd["checkedAt"])
	} else if _, err := time.Parse(time.RFC3339, at); err != nil {
		t.Errorf("update.checkedAt %q does not parse as RFC3339: %v", at, err)
	}
}

func TestUpdateCheckDevBuildIsHonest(t *testing.T) {
	// Version stays "dev" (the default stamp). The check still answers with
	// a job, and that job's error says plainly why there is nothing to check.
	channel := newUpdateChannel(t, "v9.9.9", []byte("x"), updateSumsFor([]byte("x")), nil)
	h, mgr := newUpdateTestHandler(t, channel+"/latest")
	rec := serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "check"})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusError {
		t.Fatalf("dev check job = %+v, want error status", snap)
	}
	if !strings.Contains(snap.Error, "Development build") {
		t.Errorf("job error = %q, want the honest development-build sentence", snap.Error)
	}

	// A failed check never authorizes an install.
	rec = serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "install"})
	responseCode(t, rec, http.StatusBadRequest)
	if msg := responseError(t, rec).Message; msg != "Check for an update first." {
		t.Errorf("install after a failed check = %q, want the check-first refusal", msg)
	}
}

func TestUpdateInstallGateBeforeAnyCheck(t *testing.T) {
	setBuildVersion(t, "v0.4.2")
	h, mgr := newUpdateTestHandler(t, "http://127.0.0.1:1/latest")
	rec := serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "install"})
	responseCode(t, rec, http.StatusBadRequest)
	err := responseError(t, rec)
	if err.Code != "check_first" || err.Message != "Check for an update first." {
		t.Errorf("install with no check = %+v, want check_first / 'Check for an update first.'", err)
	}
	if n := mgr.Len(); n != 0 {
		t.Errorf("refused install queued %d jobs, want 0", n)
	}
}

func TestUpdateInstallRefusesWhenUpToDate(t *testing.T) {
	setBuildVersion(t, "v0.4.2")
	asset := []byte("same")
	channel := newUpdateChannel(t, "v0.4.2", asset, updateSumsFor(asset), nil)
	h, mgr := newUpdateTestHandler(t, channel+"/latest")
	rec := serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "check"})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if snap := waitServerJob(t, mgr, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("check job = %+v, want done", snap)
	}
	rec = serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "install"})
	responseCode(t, rec, http.StatusBadRequest)
	err := responseError(t, rec)
	if err.Code != "up_to_date" || err.Message != "This version is already the latest." {
		t.Errorf("install when up to date = %+v, want up_to_date refusal", err)
	}
}

func TestUpdateInstallJobRefusedOutsideService(t *testing.T) {
	setBuildVersion(t, "v0.4.2")
	asset := []byte("NEWER-BINARY")
	channel := newUpdateChannel(t, "v0.4.3", asset, updateSumsFor(asset), nil)
	h, mgr := newUpdateTestHandler(t, channel+"/latest")
	// Go test processes are not systemd services: no INVOCATION_ID. Pin it
	// empty so a suite ever run under systemd cannot flip this.
	t.Setenv("INVOCATION_ID", "")

	rec := serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "check"})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if snap := waitServerJob(t, mgr, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("check job = %+v, want done", snap)
	}

	rec = serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "install"})
	responseCode(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Job.Kind != "update-install" || resp.Job.SandboxID != "" {
		t.Errorf("install job = {kind %q sandboxId %q}, want update-install on the global barrier",
			resp.Job.Kind, resp.Job.SandboxID)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusError {
		t.Fatalf("install job outside a service = %+v, want error status", snap)
	}
	// M3: the job's steps narrate the real install flow, not one blanket
	// step — the refusal lands inside the first one.
	if len(snap.Steps) == 0 || snap.Steps[0] != "Checking the release channel" {
		t.Errorf("install job steps = %v, want the first step to be 'Checking the release channel'", snap.Steps)
	}
	want := "Not running as a service — update disabled. Start the daemon with: systemctl --user start agentsandboxd"
	if snap.Error != want {
		t.Errorf("install job error = %q, want the exact refusal %q", snap.Error, want)
	}
}

// M4: once an update has been installed and a restart requested (spawn
// succeeded, the stop is async), every further update job is refused with
// the honest sentence. The latch lives on serverService, so a restarted
// process simply starts with it false.
func TestUpdateRefusedWhileRestartPending(t *testing.T) {
	setBuildVersion(t, "v0.4.2")
	mgr := jobs.NewManager()
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	srv := &serverService{cfg: cfg, stateDir: stateDir, jobs: mgr}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir, Jobs: mgr, server: srv})
	srv.restartPending.Store(true)

	for _, action := range []string{"check", "install"} {
		rec := serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": action})
		responseCode(t, rec, http.StatusConflict)
		err := responseError(t, rec)
		if err.Code != "restart_pending" || err.Message != "An update was installed — the server is restarting." {
			t.Errorf("%s while restart pending: %+v, want restart_pending with the honest sentence", action, err)
		}
	}
	if n := mgr.Len(); n != 0 {
		t.Errorf("restart-pending refusals queued %d jobs, want 0", n)
	}
}

func TestUpdateBarrierVsDockerPull(t *testing.T) {
	setBuildVersion(t, "v0.4.2")
	asset := []byte("NEWER-BINARY")

	t.Run("pull blocks the update check", func(t *testing.T) {
		release := filepath.Join(t.TempDir(), "release")
		t.Setenv("DOCKER_PULL_RELEASE", release)
		t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
		fakeDockerCLI(t, `
if [ "$1" = pull ]; then
  while [ ! -f "$DOCKER_PULL_RELEASE" ]; do sleep 0.05; done
  exit 0
fi
printf 'unexpected argv: %s\n' "$*" >&2
exit 9
`)
		channel := newUpdateChannel(t, "v0.4.3", asset, updateSumsFor(asset), nil)
		h, mgr := newUpdateTestHandler(t, channel+"/latest")
		rec := serverRequest(t, h, http.MethodPost, "/api/server/docker/pull", map[string]any{"image": "alpine:3.20"})
		responseCode(t, rec, http.StatusOK)
		var pull struct {
			Job jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &pull); err != nil {
			t.Fatal(err)
		}
		rec = serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "check"})
		responseCode(t, rec, http.StatusConflict)
		if code := responseError(t, rec).Code; code != "job_running" {
			t.Errorf("update check during a pull: code = %q, want job_running", code)
		}
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if snap := waitServerJob(t, mgr, pull.Job.ID); snap.Status != jobs.StatusDone {
			t.Fatalf("pull job = %+v, want done", snap)
		}
	})

	t.Run("update check blocks the pull", func(t *testing.T) {
		block := make(chan struct{})
		var closeOnce sync.Once
		release := func() { closeOnce.Do(func() { close(block) }) }
		t.Cleanup(release)
		channel := newUpdateChannel(t, "v0.4.3", asset, updateSumsFor(asset), block)
		fakeDockerCLI(t, `printf 'unexpected argv: %s\n' "$*" >&2; exit 9`)
		h, mgr := newUpdateTestHandler(t, channel+"/latest")
		rec := serverRequest(t, h, http.MethodPost, "/api/server/update", map[string]any{"action": "check"})
		responseCode(t, rec, http.StatusOK)
		var check struct {
			Job jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &check); err != nil {
			t.Fatal(err)
		}
		rec = serverRequest(t, h, http.MethodPost, "/api/server/docker/pull", map[string]any{"image": "alpine:3.20"})
		responseCode(t, rec, http.StatusConflict)
		if code := responseError(t, rec).Code; code != "job_running" {
			t.Errorf("pull during an update check: code = %q, want job_running", code)
		}
		release()
		if snap := waitServerJob(t, mgr, check.Job.ID); snap.Status != jobs.StatusDone {
			t.Fatalf("check job = %+v, want done", snap)
		}
	})
}

func TestUpdateRejectsUnknownActions(t *testing.T) {
	setBuildVersion(t, "v0.4.2")
	h, mgr := newUpdateTestHandler(t, "http://127.0.0.1:1/latest")
	for _, body := range []any{
		map[string]any{"action": "upgrade"},
		map[string]any{},
	} {
		rec := serverRequest(t, h, http.MethodPost, "/api/server/update", body)
		responseCode(t, rec, http.StatusBadRequest)
		if code := responseError(t, rec).Code; code != "bad_request" {
			t.Errorf("body %v: code = %q, want bad_request", body, code)
		}
	}
	if n := mgr.Len(); n != 0 {
		t.Errorf("bad update actions queued %d jobs, want 0", n)
	}
}
