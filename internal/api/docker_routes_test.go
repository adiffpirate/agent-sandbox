package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
)

// wantDockerAbsentSentence pins the operator-facing gate message verbatim
// (em dash included): it is part of the API contract, so the test carries
// its own copy instead of borrowing the handler's constant.
const wantDockerAbsentSentence = "this server has no Docker daemon running — the Docker add-on needs it."

// fakeDockerCLI installs a shell script named "docker" in a fresh dir and
// puts that dir first in PATH, the fake-binary pattern from internal/
// hostdocker tests. The host this suite runs on may have a real (rootless)
// docker daemon, so every docker-route test must install its own fake or an
// empty PATH — none of them may reach the real one.
func fakeDockerCLI(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// fakeDockerArgv points DOCKER_ARGV_FILE at a fresh path for the next fake
// docker to append one space-joined line per call to, and returns that path.
func fakeDockerArgv(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("DOCKER_ARGV_FILE", path)
	return path
}

func readDockerArgv(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatalf("read docker argv log: %v", err)
	}
	return string(data)
}

// newDockerTestHandler wires an otherwise bare handler with its own job
// manager; the docker routes ride the route table, so auth/CSRF middleware
// applies exactly as it does for every other route.
func newDockerTestHandler(t *testing.T) (http.Handler, *jobs.Manager) {
	t.Helper()
	mgr := jobs.NewManager()
	return NewHandler(Deps{
		Cfg:      &config.ServerConfig{},
		StateDir: t.TempDir(),
		Jobs:     mgr,
	}), mgr
}

type dockerImagesResponse struct {
	Available bool `json:"available"`
	Images    []struct {
		Name string `json:"name"`
		Size string `json:"size"`
	} `json:"images"`
	Error string `json:"error"`
}

func TestDockerImagesListsHostImages(t *testing.T) {
	// The fake answers the `docker info -f json` liveness probe and the
	// Catalog template call, and fails loudly on anything else, so a wrong
	// argv can never masquerade as a list.
	fakeDockerCLI(t, `
if [ "$1" = info ] && [ "$2" = -f ] && [ "$3" = json ]; then
  printf '{"ID":"fakedaemon","ServerVersion":"29.9.3"}\n'
  exit 0
fi
if [ "$1" = images ] && [ "$2" = --format ] && [ "$3" = '{{.Repository}}:{{.Tag}}\t{{.Size}}' ]; then
  printf 'ubuntu:22.04\t77.9MB\nalpine:3.20\t7.8MB\n127.0.0.1:5010/alpine:3.20\t7.8MB\n<none>:<none>\t1.21GB\n127.0.0.1/plain\t1MB\nalpine:3.19\t7.7MB\n'
  exit 0
fi
printf 'unexpected argv: %s\n' "$*" >&2
exit 9
`)
	h, _ := newDockerTestHandler(t)
	rec := serverRequest(t, h, http.MethodGet, "/api/server/docker/images", nil)
	responseCode(t, rec, http.StatusOK)

	var got dockerImagesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Available {
		t.Fatalf("available = false, want true: %s", rec.Body)
	}
	if got.Error != "" {
		t.Errorf("error = %q, want empty on an available daemon", got.Error)
	}
	want := []struct{ name, size string }{
		{"alpine:3.19", "7.7MB"},
		{"alpine:3.20", "7.8MB"},
		{"ubuntu:22.04", "77.9MB"},
	}
	if len(got.Images) != len(want) {
		t.Fatalf("images = %v, want %d entries", got.Images, len(want))
	}
	for i, w := range want {
		if got.Images[i].Name != w.name || got.Images[i].Size != w.size {
			t.Errorf("image %d = %+v, want {%s %s}", i, got.Images[i], w.name, w.size)
		}
	}
	body := rec.Body.String()
	if strings.Contains(body, "127.0.0.1") {
		t.Errorf("registry-mirror rows leaked into the catalog: %s", body)
	}
	if strings.Contains(body, "<none>") {
		t.Errorf("<none> rows leaked into the catalog: %s", body)
	}
}

func TestDockerImagesEmptyStoreIsAvailable(t *testing.T) {
	// A live daemon with nothing pulled yet: available:true and zero rows.
	// Availability is the `docker info` verdict, never a side effect of
	// the image store being empty.
	fakeDockerCLI(t, `
if [ "$1" = info ] && [ "$2" = -f ] && [ "$3" = json ]; then printf '{"ID":"fakedaemon","ServerVersion":"29.9.3"}\n'; exit 0; fi
if [ "$1" = images ] && [ "$2" = --format ]; then exit 0; fi
printf 'unexpected argv: %s\n' "$*" >&2
exit 9
`)
	h, _ := newDockerTestHandler(t)
	rec := serverRequest(t, h, http.MethodGet, "/api/server/docker/images", nil)
	responseCode(t, rec, http.StatusOK)
	var got dockerImagesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Available {
		t.Fatalf("available = false with a live daemon and an empty store: %s", rec.Body)
	}
	if len(got.Images) != 0 {
		t.Errorf("images = %v, want none", got.Images)
	}
}

func TestDockerImagesReportsMissingDaemon(t *testing.T) {
	t.Run("no docker CLI at all", func(t *testing.T) {
		// An empty PATH guarantees no real host daemon is reachable.
		t.Setenv("PATH", t.TempDir())
		h, _ := newDockerTestHandler(t)
		rec := serverRequest(t, h, http.MethodGet, "/api/server/docker/images", nil)
		responseCode(t, rec, http.StatusOK)
		var got dockerImagesResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Available {
			t.Errorf("available = true without a docker CLI: %s", rec.Body)
		}
		if got.Error != wantDockerAbsentSentence {
			t.Errorf("error = %q, want the exact gate sentence", got.Error)
		}
	})

	t.Run("CLI present but daemon unreachable", func(t *testing.T) {
		fakeDockerCLI(t, `printf 'Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n' >&2; exit 1`)
		h, _ := newDockerTestHandler(t)
		rec := serverRequest(t, h, http.MethodGet, "/api/server/docker/images", nil)
		responseCode(t, rec, http.StatusOK)
		var got dockerImagesResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Available {
			t.Errorf("available = true with an unreachable daemon: %s", rec.Body)
		}
		if got.Error != wantDockerAbsentSentence {
			t.Errorf("error = %q, want the exact gate sentence", got.Error)
		}
	})
}

func TestDockerPullRejectsInvalidImageNames(t *testing.T) {
	argv := fakeDockerArgv(t)
	fakeDockerCLI(t, `printf '%s\n' "$*" >> "$DOCKER_ARGV_FILE"; exit 0`)
	h, mgr := newDockerTestHandler(t)

	for _, bad := range []string{"", "a/../b", "-x", "x:bad tag", "x y"} {
		rec := serverRequest(t, h, http.MethodPost, "/api/server/docker/pull",
			map[string]any{"image": bad})
		responseCode(t, rec, http.StatusBadRequest)
		if code := responseError(t, rec).Code; code != "bad_request" {
			t.Errorf("image %q: code = %q, want bad_request", bad, code)
		}
	}
	if n := mgr.Len(); n != 0 {
		t.Errorf("invalid image names queued %d jobs, want 0", n)
	}
	if got := readDockerArgv(t, argv); got != "" {
		t.Errorf("invalid image names reached the docker CLI: %q", got)
	}
}

func TestDockerPullSecondConcurrentRefused(t *testing.T) {
	// The fake pull blocks on a release file so the first job is provably
	// still running when the second POST arrives.
	release := filepath.Join(t.TempDir(), "release")
	t.Setenv("DOCKER_PULL_RELEASE", release)
	t.Cleanup(func() {
		// Never leave the job (and its PATH-faked docker) blocked past the
		// test, even if an assertion failed with t.Fatal.
		_ = os.WriteFile(release, nil, 0o600)
	})
	argv := fakeDockerArgv(t)
	fakeDockerCLI(t, `
printf '%s\n' "$*" >> "$DOCKER_ARGV_FILE"
if [ "$1" = pull ]; then
  while [ ! -f "$DOCKER_PULL_RELEASE" ]; do sleep 0.05; done
  printf 'Status: Downloaded newer image for alpine:3.20\n'
  exit 0
fi
printf 'unexpected argv: %s\n' "$*" >&2
exit 9
`)
	h, mgr := newDockerTestHandler(t)

	first := serverRequest(t, h, http.MethodPost, "/api/server/docker/pull",
		map[string]any{"image": "alpine:3.20"})
	responseCode(t, first, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Job.Kind != "pull" || resp.Job.SandboxID != "" {
		t.Errorf("job = {kind %q sandboxId %q}, want pull with an empty sandbox id",
			resp.Job.Kind, resp.Job.SandboxID)
	}

	second := serverRequest(t, h, http.MethodPost, "/api/server/docker/pull",
		map[string]any{"image": "alpine:3.19"})
	responseCode(t, second, http.StatusConflict)
	if code := responseError(t, second).Code; code != "job_running" {
		t.Errorf("second pull: code = %q, want job_running", code)
	}

	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusDone {
		t.Fatalf("first pull = %+v, want done", snap)
	}
	if got, want := readDockerArgv(t, argv), "pull alpine:3.20\n"; got != want {
		t.Errorf("docker calls = %q, want %q", got, want)
	}
	if !strings.Contains(strings.Join(snap.Logs, "\n"), "Status: Downloaded newer image for alpine:3.20") {
		t.Errorf("job logs = %v, want the CLI's status line", snap.Logs)
	}
}

func TestDockerPullFailureSurfacesCLIStderr(t *testing.T) {
	fakeDockerCLI(t, `
if [ "$1" = pull ]; then
  printf 'Error response from daemon: pull access denied for nosuch/image\n' >&2
  exit 1
fi
printf 'unexpected argv: %s\n' "$*" >&2
exit 9
`)
	h, mgr := newDockerTestHandler(t)
	rec := serverRequest(t, h, http.MethodPost, "/api/server/docker/pull",
		map[string]any{"image": "nosuch/image"})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusError {
		t.Fatalf("pull job = %+v, want error status", snap)
	}
	if !strings.Contains(snap.Error, "pull access denied for nosuch/image") {
		t.Errorf("job error = %q, want the docker daemon's own complaint", snap.Error)
	}
	if !strings.Contains(strings.Join(snap.Logs, "\n"),
		"Error response from daemon: pull access denied for nosuch/image") {
		t.Errorf("job logs = %v, want the stderr line in the job log", snap.Logs)
	}
}
