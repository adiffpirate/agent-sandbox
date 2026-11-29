package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/orchestrator"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

func serverRequest(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "fetch")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func findClosedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitServerJob(t *testing.T, mgr *jobs.Manager, id string) jobs.Snapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, ok := mgr.Get(id)
		if !ok {
			t.Fatalf("job %s vanished", id)
		}
		s := j.Snapshot()
		if s.Status != jobs.StatusRunning {
			return s
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return jobs.Snapshot{}
}

func TestPassphraseFirstRunOnly(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	sessions := NewSessions(stateDir)
	h := NewHandler(Deps{
		Cfg: cfg, StateDir: stateDir, Sessions: sessions,
		Auth: NewAuth(sessions, cfg),
	})

	// The bootstrap route is reachable without a cookie while PassHash is
	// unset, but it still requires the CSRF header.
	noCSRF := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/server/passphrase",
		strings.NewReader(`{"passphrase":"household"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(noCSRF, req)
	responseCode(t, noCSRF, http.StatusForbidden)

	rec := serverRequest(t, h, http.MethodPost, "/api/server/passphrase",
		map[string]any{"passphrase": "household"})
	responseCode(t, rec, http.StatusOK)
	reloaded, err := config.Load(filepath.Join(stateDir, "config.json"))
	if err != nil || reloaded.PassHash == "" {
		t.Fatalf("passphrase was not persisted: cfg=%+v err=%v", reloaded, err)
	}
	info, err := os.Stat(filepath.Join(stateDir, "config.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("config mode = %v, err=%v", info, err)
	}

	second := serverRequest(t, h, http.MethodPost, "/api/server/passphrase",
		map[string]any{"passphrase": "another"})
	responseCode(t, second, http.StatusForbidden)
	if !strings.Contains(strings.ToLower(responseError(t, second).Message), "already set") {
		t.Errorf("second passphrase error = %q, want 'already set'", responseError(t, second).Message)
	}

	// After bootstrap the cookie is required again, and sign-in works.
	login := serverRequest(t, h, http.MethodPost, "/api/session",
		map[string]any{"passphrase": "household"})
	responseCode(t, login, http.StatusOK)
	blocked := httptest.NewRecorder()
	h.ServeHTTP(blocked, httptest.NewRequest(http.MethodGet,
		"/api/server/model/list", nil))
	responseCode(t, blocked, http.StatusUnauthorized)
}

func TestStateFirstRunFlag(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir})
	_, body, root := getState(t, h)
	if root["firstRun"] != true {
		t.Fatalf("firstRun = %v, want true: %s", root["firstRun"], body)
	}
	if err := SetPassphrase(cfg, stateDir, "household"); err != nil {
		t.Fatal(err)
	}
	_, _, root = getState(t, h)
	if root["firstRun"] != false {
		t.Errorf("firstRun = %v, want false after bootstrap", root["firstRun"])
	}
}

func TestModelValidation(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir})

	cases := []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"host": "localhost", "port": 0, "key": ""}, "invalid_port"},
		{map[string]any{"host": "localhost", "port": 70000, "key": ""}, "invalid_port"},
		{map[string]any{"host": "bad host!", "port": 8080, "key": ""}, "invalid_host"},
		{map[string]any{"host": "localhost", "port": 8080, "key": "bad key!"}, "invalid_key"},
	}
	for _, tc := range cases {
		rec := serverRequest(t, h, http.MethodPost, "/api/server/model", tc.body)
		responseCode(t, rec, http.StatusBadRequest)
		if got := responseError(t, rec).Code; got != tc.code {
			t.Errorf("body %v: code = %q, want %q", tc.body, got, tc.code)
		}
	}

	key := "abc._:+/=-"
	rec := serverRequest(t, h, http.MethodPost, "/api/server/model",
		map[string]any{"host": "model.local", "port": 1234, "key": key})
	responseCode(t, rec, http.StatusOK)
	if cfg.ModelHost != "model.local" || cfg.ModelPort != 1234 || cfg.ModelKey != key {
		t.Fatalf("config = %+v, want model.local:1234 with key", cfg)
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "key") {
		t.Errorf("response echoed the model key: %s", rec.Body.String())
	}
	info, err := os.Stat(filepath.Join(stateDir, "config.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("config mode = %v, err=%v", info, err)
	}
	reloaded, err := config.Load(filepath.Join(stateDir, "config.json"))
	if err != nil || reloaded.ModelKey != key {
		t.Fatalf("saved key = %q, err=%v", reloaded.ModelKey, err)
	}
}

func TestModelTestUnreachable(t *testing.T) {
	port := findClosedPort(t)
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{ModelHost: "127.0.0.1", ModelPort: port}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir})

	rec := serverRequest(t, h, http.MethodPost, "/api/server/model/test", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body %q", rec.Code, rec.Body.String())
	}
	apiErr := responseError(t, rec)
	if apiErr.Code != "model_unreachable" {
		t.Errorf("code = %q, want model_unreachable", apiErr.Code)
	}
	want := "Could not reach 127.0.0.1:" + strconv.Itoa(port) +
		". Check the address and that the model server is running."
	if apiErr.Message != want {
		t.Errorf("message = %q, want %q", apiErr.Message, want)
	}
}

func TestModelListFallsBackManual(t *testing.T) {
	port := findClosedPort(t)
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{ModelHost: "127.0.0.1", ModelPort: port}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir})

	rec := serverRequest(t, h, http.MethodGet, "/api/server/model/list", nil)
	responseCode(t, rec, http.StatusOK)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["manual"] != true {
		t.Fatalf("fallback = %#v, want manual:true", got)
	}
}

func TestModelTestAndListProxyWithBearer(t *testing.T) {
	var seenAuth string
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"code"},{"id":"vision"}]}`))
	}))
	defer stub.Close()
	u, err := url.Parse(stub.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.ServerConfig{ModelHost: host, ModelPort: port, ModelKey: "secretkey"}
	h := NewHandler(Deps{Cfg: cfg, StateDir: t.TempDir()})

	rec := serverRequest(t, h, http.MethodPost, "/api/server/model/test", nil)
	responseCode(t, rec, http.StatusOK)
	if seenAuth != "Bearer secretkey" {
		t.Errorf("Authorization = %q, want Bearer secretkey", seenAuth)
	}
	if strings.Contains(rec.Body.String(), "secretkey") {
		t.Errorf("test response echoed the key: %s", rec.Body.String())
	}

	rec = serverRequest(t, h, http.MethodGet, "/api/server/model/list", nil)
	responseCode(t, rec, http.StatusOK)
	var got struct {
		Models []string `json:"models"`
		Manual bool     `json:"manual"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Manual || len(got.Models) != 2 || got.Models[0] != "code" || got.Models[1] != "vision" {
		t.Fatalf("list = %s, want models [code vision]", rec.Body.String())
	}
}

func TestBuildRefusesWhileRunning(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sb, err := reg.Create("demo", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeStatePidfile(t, p.HAProxyPID, startHaproxy(t, t.TempDir()))
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	_, h, mgr := newBuildHarness(t, svc.cfg, stateDir, reg, svc,
		map[string]bool{p.Dir: true})

	rec := serverRequest(t, h, http.MethodPost, "/api/server/build",
		map[string]any{"backupFirst": true})
	responseCode(t, rec, http.StatusConflict)
	apiErr := responseError(t, rec)
	if apiErr.Code != "sandboxes_running" || !strings.Contains(apiErr.Message, "demo") {
		t.Fatalf("error = %+v, want sandboxes_running naming demo", apiErr)
	}
	if !strings.Contains(apiErr.Message, "stopAll") {
		t.Errorf("error does not offer stopAll: %q", apiErr.Message)
	}
	if mgr.Len() != 0 {
		t.Errorf("a job was queued despite the refusal")
	}

	// With stopAll:true the build is accepted even while a sandbox is live.
	rec = serverRequest(t, h, http.MethodPost, "/api/server/build",
		map[string]any{"stopAll": true})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Job.Kind != "build" {
		t.Fatalf("build response = %s err=%v", rec.Body.String(), err)
	}
	if snap := waitServerJob(t, mgr, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("accepted build = %+v, want done", snap)
	}
}

// TestBuildRefusedOnLowMemory: POST /api/server/build boots a 4 GiB build VM
// that the Go registry cannot account for — a co-resident bash control
// plane's sandbox already held 3 G once and the build VM OOM-killed it on this
// 7.8 G host. runBuild must gate on the host memory probe BEFORE any backup,
// stop or boot, fail the job with the operator-facing budget, and leave every
// sandbox file untouched.
func TestBuildRefusedOnLowMemory(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sb, err := reg.Create("Live", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SessionImage, []byte("overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	harness, h, mgr := newBuildHarness(t, svc.cfg, stateDir, reg, svc,
		map[string]bool{p.Dir: true})

	harness.memMB = buildMemoryFloorMB - 1 // just below the floor (4 GiB build VM + headroom)
	rec := serverRequest(t, h, http.MethodPost, "/api/server/build",
		map[string]any{"backupFirst": true, "stopAll": true})
	responseCode(t, rec, http.StatusOK) // like every build failure, the refusal lives in the job
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusError ||
		!strings.Contains(snap.Error, "not enough free memory on this server to rebuild") {
		t.Fatalf("low-memory build job = %+v, want the memory refusal", snap)
	}
	if !strings.Contains(snap.Error, "4.6 GB") {
		t.Errorf("refusal does not state the needed budget: %q", snap.Error)
	}
	if events := harness.snapshot(); len(events) != 0 {
		t.Fatalf("the refusal touched the machine before gating: %v", events)
	}
	if _, err := os.Stat(p.SessionImage); err != nil {
		t.Errorf("session image vanished after the refusal: %v", err)
	}

	// Boundary: exactly the floor is accepted (>=, not >).
	harness.memMB = buildMemoryFloorMB
	rec = serverRequest(t, h, http.MethodPost, "/api/server/build", map[string]any{"stopAll": true})
	responseCode(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if snap := waitServerJob(t, mgr, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("build at exactly the floor = %+v, want done", snap)
	}
}

// buildHarness wires a hermetic build service around a stub sandbox service.
type buildHarness struct {
	events     []string
	mu         sync.Mutex
	buildCfg   config.ServerConfig
	buildErr   error
	backupErr  error
	blockBuild chan struct{}
	memMB      int
	memErr     error
}

func (b *buildHarness) add(event string) {
	b.mu.Lock()
	b.events = append(b.events, event)
	b.mu.Unlock()
}

func (b *buildHarness) snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.events...)
}

func newBuildHarness(t *testing.T, cfg *config.ServerConfig, stateDir string,
	reg *sandbox.Registry, svc *sandboxService, running map[string]bool,
) (*buildHarness, http.Handler, *jobs.Manager) {
	t.Helper()
	// Ample memory by default: the runBuild floor gate must not depend on
	// the test host's real MemAvailable. Low-memory tests lower memMB.
	b := &buildHarness{memMB: 64000}
	// Leak guard: this harness must never fall through to the real build Exec
	// seam (which would boot qemu on slot 0's port 2222 and outlive the test).
	// A test that forgets to inject buildGoldenFn now fails loudly instead.
	prevExec := build.Exec
	build.Exec = func(_ context.Context, _ string, name string, args ...string) (string, error) {
		return "", fmt.Errorf("api unit test attempted real build Exec(%q %v)", name, args)
	}
	t.Cleanup(func() { build.Exec = prevExec })
	firmware := filepath.Join(stateDir, "firmware-argv.fd")
	if err := os.WriteFile(firmware, []byte("firmware"), 0600); err != nil {
		t.Fatal(err)
	}
	svc.instanceRunning = func(dir string) bool { return running[dir] }
	svc.run = func(sb *sandbox.Sandbox, st orchestrator.RunState) error {
		if st.StartAgent != nil {
			b.add("agent-boot:" + sb.Name)
			return errors.New("temporary boot must be agentless")
		}
		b.add("temp-boot:" + sb.Name)
		return nil
	}
	svc.stop = func(sb *sandbox.Sandbox, _ sandbox.Paths, _ func(string)) error {
		b.add("temp-stop:" + sb.Name)
		return nil
	}
	svc.runner = func(_ *sandbox.Sandbox, _ sandbox.Paths, _ func(string)) (guest.Runner, error) {
		return &routeRunner{}, nil
	}
	srv := &serverService{
		cfg: cfg, reg: reg, stateDir: stateDir, jobs: svc.jobs, svc: svc,
		instanceRunning: svc.instanceRunning,
		backup: func(_ guest.Runner, p sandbox.Paths) (string, error) {
			if b.backupErr != nil {
				return "", b.backupErr
			}
			b.add("backup:" + filepath.Base(p.Dir))
			return filepath.Join(p.HomeBackups, "home.tar.gz"), nil
		},
		stopAllFn: func(func(string)) error { b.add("stopAll"); return nil },
		ensureUEFI: func(string, sandbox.Paths, func(string)) error {
			b.add("ensureUEFI")
			return nil
		},
		pflashFn: func(sandbox.Paths) []string {
			return []string{"-drive", "if=pflash,format=raw,file=" + firmware}
		},
		buildGoldenFn: func(_ context.Context, buildCfg *config.ServerConfig,
			dir string, logf func(string), _ func() error, pflash []string) error {
			b.add("buildGolden")
			b.buildCfg = *buildCfg
			if b.blockBuild != nil {
				<-b.blockBuild
			}
			if b.buildErr != nil {
				return b.buildErr
			}
			return build.WriteStamp(dir, build.Stamp{Builder: "go"})
		},
		memAvailable: func() (int, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.memMB, b.memErr
		},
	}
	h := NewHandler(Deps{
		Cfg: cfg, Reg: reg, StateDir: stateDir, Jobs: svc.jobs,
		service: svc, server: srv,
	})
	return b, h, svc.jobs
}

func TestBuildBackupFirstOrder(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	makeSB := func(name string) (*sandbox.Sandbox, sandbox.Paths) {
		sb, err := reg.Create(name, "", sandbox.Settings{Agent: "opencode"})
		if err != nil {
			t.Fatal(err)
		}
		p := sandbox.PathsFor(stateDir, sb.ID)
		if err := os.MkdirAll(p.Dir, 0700); err != nil {
			t.Fatal(err)
		}
		return sb, p
	}
	live, livePaths := makeSB("Live")
	withImage, imagePaths := makeSB("HasOverlay")
	_, noImagePaths := makeSB("Fresh")
	if err := os.WriteFile(imagePaths.SessionImage, []byte("overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagePaths.OVMFVars, []byte("vars"), 0600); err != nil {
		t.Fatal(err)
	}
	running := map[string]bool{livePaths.Dir: true}

	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{OpenCodePin: "original"},
		Reg: reg, StateDir: stateDir, Jobs: jobs.NewManager()})
	harness, h, mgr := newBuildHarness(t, svc.cfg, stateDir, reg, svc, running)

	rec := serverRequest(t, h, http.MethodPost, "/api/server/build", map[string]any{
		"backupFirst": true,
		"stopAll":     true,
		"pins":        map[string]any{"openCodePin": "pinned", "hermes_pin": "branch"},
	})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusDone {
		t.Fatalf("build job failed: %s", snap.Error)
	}

	events := harness.snapshot()
	// Live homes are backed up before stopAll; the temporary agentless boot
	// happens only after every VM is down, so it can never rewrite firmware
	// under a live guest.
	wantOrder := []string{
		"backup:" + live.ID,
		"stopAll",
		"temp-boot:" + withImage.Name,
		"temp-stop:" + withImage.Name,
		"ensureUEFI", "buildGolden",
	}
	cursor := 0
	for _, want := range wantOrder {
		found := false
		for ; cursor < len(events); cursor++ {
			if events[cursor] == want {
				found = true
				cursor++
				break
			}
		}
		if !found {
			t.Fatalf("missing event %q (in order) in %v", want, events)
		}
	}
	for _, event := range events {
		if strings.HasPrefix(event, "agent-boot") {
			t.Errorf("temporary boot installed an agent: %v", events)
		}
		if event == "temp-boot:"+live.Name {
			t.Errorf("a running sandbox was temporarily re-booted after stopAll: %v", events)
		}
	}
	liveBackups := 0
	for _, event := range events {
		if event == "backup:"+live.ID {
			liveBackups++
		}
	}
	if liveBackups != 1 {
		t.Errorf("live sandbox backed up %d times, want exactly one: %v", liveBackups, events)
	}
	joined := strings.Join(snap.Logs, "\n") + strings.Join(snap.Steps, "\n")
	for _, name := range []string{live.Name, withImage.Name} {
		if !strings.Contains(joined, name) {
			t.Errorf("no log line naming wiped sandbox %q: %s", name, joined)
		}
	}
	if strings.Contains(joined, noImagePaths.Dir) {
		t.Errorf("sandbox without a session image was mentioned: %s", joined)
	}
	for _, p := range []sandbox.Paths{livePaths, imagePaths} {
		if _, err := os.Stat(p.SessionImage); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("session image %s survived rebuild: %v", p.SessionImage, err)
		}
		if _, err := os.Stat(p.OVMFVars); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("OVMF vars %s survived rebuild: %v", p.OVMFVars, err)
		}
	}
	if _, err := os.Stat(filepath.Join(stateDir, "sandboxes.json")); err != nil {
		t.Errorf("registry was wiped by rebuild: %v", err)
	}
	if harness.buildCfg.OpenCodePin != "pinned" || harness.buildCfg.HermesPin != "branch" {
		t.Errorf("build pins = %+v, want pinned/branch", harness.buildCfg)
	}
	if svc.cfg.OpenCodePin != "original" || svc.cfg.HermesPin != "" {
		t.Errorf("body pins were persisted into config: %+v", svc.cfg)
	}
	stamp, err := build.ReadStamp(stateDir)
	if err != nil || !stamp.BuiltByGo() {
		t.Errorf("stamp = %+v, err=%v, want builder=go", stamp, err)
	}
}

func TestBuildBackupFailureAbortsBeforeWipe(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sb, err := reg.Create("Live", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SessionImage, []byte("overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	running := map[string]bool{p.Dir: true}
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	harness, h, mgr := newBuildHarness(t, svc.cfg, stateDir, reg, svc, running)
	harness.backupErr = errors.New("permission denied backing up home")

	rec := serverRequest(t, h, http.MethodPost, "/api/server/build",
		map[string]any{"backupFirst": true, "stopAll": true})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusError || !strings.Contains(snap.Error, "permission denied") {
		t.Fatalf("job = %+v, want backup error", snap)
	}
	for _, event := range harness.snapshot() {
		if event == "stopAll" || event == "buildGolden" || event == "ensureUEFI" {
			t.Fatalf("build continued after backup failure: %v", harness.snapshot())
		}
	}
	if _, err := os.Stat(p.SessionImage); err != nil {
		t.Errorf("session image was wiped after a failed backup: %v", err)
	}
}

func TestBuildSecondConcurrentRefused(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	harness, h, _ := newBuildHarness(t, svc.cfg, stateDir, reg, svc, map[string]bool{})
	harness.blockBuild = make(chan struct{})
	first := serverRequest(t, h, http.MethodPost, "/api/server/build", nil)
	responseCode(t, first, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	second := serverRequest(t, h, http.MethodPost, "/api/server/build", nil)
	responseCode(t, second, http.StatusConflict)
	if got := responseError(t, second).Code; got != "job_running" {
		t.Errorf("code = %q, want job_running", got)
	}
	close(harness.blockBuild)
	if snap := waitServerJob(t, svc.jobs, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("first build = %+v, want done", snap)
	}
}

func TestBuildGoldenErrorLeavesOldSessionFiles(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sb, err := reg.Create("Live", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SessionImage, []byte("overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	harness, h, mgr := newBuildHarness(t, svc.cfg, stateDir, reg, svc,
		map[string]bool{p.Dir: true})
	harness.buildErr = errors.New("cloud-init did not finish provisioning the golden image")

	rec := serverRequest(t, h, http.MethodPost, "/api/server/build",
		map[string]any{"stopAll": true})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitServerJob(t, mgr, resp.Job.ID)
	if snap.Status != jobs.StatusError || !strings.Contains(snap.Error, "provisioning") {
		t.Fatalf("job = %+v, want provisioning error", snap)
	}
	if _, err := os.Stat(p.SessionImage); err != nil {
		t.Errorf("old session image was wiped on a failed build: %v", err)
	}
}

// TestBuildTempBootHoldsBootMu: the rebuild's temporary agentless boot goes
// through the same bootMu gate as an ordinary start, so it cannot race a qemu
// pidfile or rewrite shared firmware while another boot is in flight.
func TestBuildTempBootHoldsBootMu(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sb, err := reg.Create("HasOverlay", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SessionImage, []byte("overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	_, h, mgr := newBuildHarness(t, svc.cfg, stateDir, reg, svc, map[string]bool{})

	release := make(chan struct{})
	booting := make(chan struct{})
	muHeld := make(chan struct{})
	svc.run = func(_ *sandbox.Sandbox, st orchestrator.RunState) error {
		if st.StartAgent != nil {
			t.Error("temporary boot must not install an agent")
		}
		close(booting)
		go func() {
			bootMu.Lock()
			close(muHeld)
			bootMu.Unlock()
		}()
		<-release
		return nil
	}

	rec := serverRequest(t, h, http.MethodPost, "/api/server/build",
		map[string]any{"backupFirst": true, "stopAll": true})
	responseCode(t, rec, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	select {
	case <-booting:
	case <-time.After(2 * time.Second):
		t.Fatal("temporary boot never started")
	}
	select {
	case <-muHeld:
		t.Fatal("bootMu was free during the build's temporary boot")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-muHeld:
	case <-time.After(2 * time.Second):
		t.Fatal("bootMu was never released after the temporary boot")
	}
	if snap := waitServerJob(t, mgr, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("build job = %+v, want done", snap)
	}
}

// TestBuildBlocksConcurrentSandboxJob: once the global build is registered,
// no sandbox lifecycle job may start (the manager-wide barrier, not the
// handler's Len() pre-check, is the guarantee).
func TestBuildBlocksConcurrentSandboxJob(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sb, err := reg.Create("demo", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	// Hold the golden-build step so the job stays running, but note that
	// Manager.Start registers the global lock synchronously before returning.
	harness, h, mgr := newBuildHarness(t, svc.cfg, stateDir, reg, svc, map[string]bool{})
	harness.blockBuild = make(chan struct{})

	first := serverRequest(t, h, http.MethodPost, "/api/server/build", nil)
	responseCode(t, first, http.StatusOK)
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if mgr.Len() != 1 {
		t.Fatalf("running jobs = %d, want 1 (the global build)", mgr.Len())
	}
	start := serverRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/start", nil)
	responseCode(t, start, http.StatusConflict)
	if got := responseError(t, start).Code; got != "job_running" {
		t.Errorf("sandbox start during build: code = %q, want job_running", got)
	}
	create := serverRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "late", "agent": "opencode",
	})
	responseCode(t, create, http.StatusConflict)
	if got := responseError(t, create).Code; got != "job_running" {
		t.Errorf("sandbox create during build: code = %q, want job_running", got)
	}
	close(harness.blockBuild)
	if snap := waitServerJob(t, mgr, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("build job = %+v, want done", snap)
	}
}

// TestBuildRefusedWhileSandboxJobRuns: a sandbox job in flight blocks the
// global build even when no pidfile exists (so the sandboxes_running check
// cannot mask the barrier) and even after the Len() UX pre-check is gone.
func TestBuildRefusedWhileSandboxJobRuns(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	sb, err := reg.Create("demo", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	svc := newSandboxService(Deps{Cfg: &config.ServerConfig{}, Reg: reg,
		StateDir: stateDir, Jobs: jobs.NewManager()})
	block := make(chan struct{})
	job, err := svc.jobs.Start("start", sb.ID, func(*jobs.Job) error { <-block; return nil })
	if err != nil {
		t.Fatal(err)
	}
	_, h, _ := newBuildHarness(t, svc.cfg, stateDir, reg, svc, map[string]bool{})

	rec := serverRequest(t, h, http.MethodPost, "/api/server/build", nil)
	responseCode(t, rec, http.StatusConflict)
	if got := responseError(t, rec).Code; got != "job_running" {
		t.Fatalf("build during sandbox job: code = %q, want job_running", got)
	}
	close(block)
	if snap := waitServerJob(t, svc.jobs, job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("sandbox job = %+v, want done", snap)
	}
	if n := svc.jobs.Len(); n != 0 {
		t.Errorf("running jobs = %d, want 0", n)
	}
}

// TestPassphraseConcurrentBootstrap: the first-run check and set must be one
// atomic critical section. Two simultaneous POSTs yield exactly one success,
// and the persisted hash belongs to that winner.
func TestPassphraseConcurrentBootstrap(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	sessions := NewSessions(stateDir)
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir, Sessions: sessions, Auth: NewAuth(sessions, cfg)})

	type result struct {
		pass string
		code int
	}
	out := make(chan result, 2)
	for _, pass := range []string{"winner", "loser"} {
		go func(pass string) {
			rec := httptest.NewRecorder()
			body, _ := json.Marshal(map[string]any{"passphrase": pass})
			req := httptest.NewRequest(http.MethodPost, "/api/server/passphrase", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Requested-With", "fetch")
			h.ServeHTTP(rec, req)
			out <- result{pass: pass, code: rec.Code}
		}(pass)
	}
	results := []result{<-out, <-out}
	codes := []int{results[0].code, results[1].code}
	sort.Ints(codes)
	if codes[0] != http.StatusOK || codes[1] != http.StatusForbidden {
		t.Fatalf("concurrent bootstrap codes = %v, want one 200 and one 403", codes)
	}
	winner := ""
	for _, r := range results {
		if r.code == http.StatusOK {
			winner = r.pass
		}
	}
	loser := "winner"
	if winner == "winner" {
		loser = "loser"
	}
	if !VerifyPassphrase(cfg, winner) || VerifyPassphrase(cfg, loser) {
		t.Errorf("final hash does not belong to the winning passphrase %q", winner)
	}
	reloaded, err := config.Load(filepath.Join(stateDir, "config.json"))
	if err != nil || reloaded.PassHash != cfg.PassHash {
		t.Fatalf("persisted hash mismatch: saved=%q live=%q err=%v", reloaded.PassHash, cfg.PassHash, err)
	}
}
