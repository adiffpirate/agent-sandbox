package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/orchestrator"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

type routeRunner struct{ calls []string }

func (r *routeRunner) Exec(user, cmd string, quiet bool) (string, error) {
	r.calls = append(r.calls, cmd)
	return "", nil
}
func (r *routeRunner) CopyToVM(_, _, _ string) error { return nil }

type testOps struct {
	runs, stops, resets, deletes, startAgent int
	setupCalls, teardownCalls                int
	lastState                                orchestrator.RunState
	lastEnv                                  *sandbox.Env
	backupFirst, keepFolder                  bool
	runningDirs                              map[string]bool
	memMB                                    int
	secret                                   string
}

func newTestService(t *testing.T) (*sandboxService, http.Handler, *testOps, string) {
	t.Helper()
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	mgr := jobs.NewManager()
	svc := newSandboxService(Deps{
		Cfg:      &config.ServerConfig{},
		Reg:      reg,
		StateDir: dir,
		Jobs:     mgr,
	})
	ops := &testOps{runningDirs: make(map[string]bool), memMB: 100000, secret: strings.Repeat("a1b2c3d4", 6)}
	runner := &routeRunner{}
	svc.run = func(sb *sandbox.Sandbox, st orchestrator.RunState) error {
		ops.runs++
		ops.lastState = st
		if st.StartAgent != nil {
			// Exercise the composed hook the way Run does.
			if err := st.StartAgent(st.Guest, st.Ports, st.Env); err != nil {
				return err
			}
		}
		return nil
	}
	svc.stop = func(_ *sandbox.Sandbox, _ sandbox.Paths, _ func(string)) error { ops.stops++; return nil }
	svc.reset = func(_ *sandbox.Sandbox, _ sandbox.Paths, backup bool, _ func(string)) error {
		ops.resets++
		ops.backupFirst = backup
		return nil
	}
	svc.deleteSandbox = func(_ *sandbox.Sandbox, _ *sandbox.Registry, keep bool, _ sandbox.Paths) error {
		ops.deletes++
		ops.keepFolder = keep
		return nil
	}
	svc.canStart = orchestrator.CanStart
	svc.instanceRunning = func(dir string) bool { return ops.runningDirs[dir] }
	svc.memAvailable = func() (int, error) { return ops.memMB, nil }
	svc.runner = func(_ *sandbox.Sandbox, _ sandbox.Paths, _ func(string)) (guest.Runner, error) { return runner, nil }
	svc.randomSecret = func() string { return ops.secret }
	svc.networkFor = func(_ *sandbox.Sandbox) (orchestrator.NetworkSetup, orchestrator.NetworkTeardown) {
		return func(guest.Runner, sandbox.Paths, sandbox.Ports, func(string)) error {
				ops.setupCalls++
				return nil
			}, func(guest.Runner, sandbox.Paths, func(string)) error {
				ops.teardownCalls++
				return nil
			}
	}
	svc.startAgent = func(sb *sandbox.Sandbox, _ guest.Runner, _ sandbox.Ports, e *sandbox.Env) error {
		ops.startAgent++
		captured := *e
		ops.lastEnv = &captured
		return nil
	}
	h := NewHandler(Deps{
		Cfg:      &config.ServerConfig{},
		Reg:      reg,
		StateDir: dir,
		Jobs:     mgr,
		service:  svc,
	})
	return svc, h, ops, dir
}

func doRequest(t *testing.T, h http.Handler, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, reader))
	return rec.Code, rec.Body.Bytes()
}

func waitRouteJob(t *testing.T, svc *sandboxService, id string) jobs.Snapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		j, ok := svc.jobs.Get(id)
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

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("error body %q is not JSON: %v", body, err)
	}
	return resp.Error.Code
}

// TestCreateMakesFolder: POST creates the shared folder, returns sb+job, and
// the job composes Run fully (runner, env, golden image, network, agent hook).
func TestCreateMakesFolder(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name":        "Kitchen Notes",
		"agent":       "opencode",
		"networkMode": "sites",
		"domains":     []string{"github.com"},
	})
	if code != http.StatusOK {
		t.Fatalf("POST /api/sandboxes = %d; %s", code, body)
	}
	var resp struct {
		Sandbox sandbox.Sandbox `json:"sandbox"`
		Job     jobs.Snapshot   `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("create response is not JSON: %v; %s", err, body)
	}
	if resp.Job.ID == "" || resp.Job.Kind != "create" {
		t.Fatalf("job = %#v", resp.Job)
	}
	snap := waitRouteJob(t, svc, resp.Job.ID)
	if len(snap.Steps) == 0 || snap.Steps[len(snap.Steps)-1] != "Sandbox ready" {
		t.Errorf("job steps = %#v", snap.Steps)
	}
	wantFolder := filepath.Join(dir, "projects", resp.Sandbox.ID)
	if resp.Sandbox.Folder != wantFolder {
		t.Errorf("folder = %q, want %q", resp.Sandbox.Folder, wantFolder)
	}
	if info, err := os.Stat(wantFolder); err != nil || !info.IsDir() {
		t.Errorf("folder %q was not created: %v", wantFolder, err)
	}
	st := ops.lastState
	if st.GoldenImage != filepath.Join(dir, "vm-golden-image.qcow2") {
		t.Errorf("golden image = %q", st.GoldenImage)
	}
	if st.Guest == nil || st.Env == nil || st.Cfg == nil || st.StartAgent == nil || st.Network == nil {
		t.Fatalf("incomplete RunState: %#v", st)
	}
	wantPaths := sandbox.PathsFor(dir, resp.Sandbox.ID)
	if st.Paths.Dir != wantPaths.Dir || st.Ports.SSH != resp.Sandbox.Ports.SSH {
		t.Errorf("state paths/ports = %#v / %#v", st.Paths, st.Ports)
	}
	if err := st.Network(&routeRunner{}); err != nil {
		t.Fatalf("composed network hook: %v", err)
	}
	if ops.setupCalls != 1 || ops.teardownCalls != 0 {
		t.Errorf("network hook: setup=%d teardown=%d, want 1/0 for sites", ops.setupCalls, ops.teardownCalls)
	}
	if ops.startAgent != 1 {
		t.Errorf("StartAgent hook calls = %d, want 1", ops.startAgent)
	}

	// Validation and registry sentinels map to stable error codes.
	if code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{"name": "Bad!", "agent": "opencode"}); code != http.StatusBadRequest || errorCode(t, body) != "bad_name" {
		t.Errorf("bad name: code=%d body=%s", code, body)
	}
	if code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{"name": "Kitchen Notes", "agent": "opencode"}); code != http.StatusBadRequest || errorCode(t, body) != "name_taken" {
		t.Errorf("duplicate name: code=%d body=%s", code, body)
	}
	if code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{"name": "Bad Agent", "agent": "ChatGPT"}); code != http.StatusBadRequest || errorCode(t, body) != "invalid_agent" {
		t.Errorf("bad agent: code=%d body=%s", code, body)
	}
	for i := 0; i < 9; i++ {
		if _, err := svc.reg.Create("Extra "+string(rune('A'+i)), "", sandbox.Settings{Agent: "opencode"}); err != nil {
			t.Fatalf("fill slot %d: %v", i, err)
		}
	}
	if code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{"name": "Eleventh", "agent": "opencode"}); code != http.StatusConflict || errorCode(t, body) != "no_slots" {
		t.Errorf("11th create: code=%d body=%s", code, body)
	}
}

// TestSettingsBounceFlag: PATCH persists and only bounces a running instance.
func TestSettingsBounceFlag(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	ops.runningDirs[p.Dir] = true

	code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusOK {
		t.Fatalf("PATCH = %d; %s", code, body)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.ID == "" || resp.Job.Kind != "restart" {
		t.Fatalf("PATCH response = %s", body)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restart job = %#v", snap)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil || got.Settings.Agent != "hermes" {
		t.Fatalf("persisted settings = %#v, err %v", got, err)
	}
	if ops.startAgent == 0 {
		t.Error("restart did not call the StartAgent hook")
	}

	delete(ops.runningDirs, p.Dir)
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"model": "other"})
	if code != http.StatusOK {
		t.Fatalf("PATCH stopped = %d; %s", code, body)
	}
	var stoppedResp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &stoppedResp); err != nil || stoppedResp.Restart || stoppedResp.Job.ID != "" {
		t.Fatalf("stopped PATCH response = %s; %v", body, err)
	}
	if code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "chatgpt"}); code != http.StatusBadRequest || errorCode(t, body) != "invalid_agent" {
		t.Errorf("invalid agent PATCH: code=%d body=%s", code, body)
	}
}

// TestRotatePasswordRestartsAndRedacts is Review Focus #4: the new secret is
// written to .env, the agent is restarted via Stop+Run, and no response or job
// log echoes it. Explicit GET /password still reveals it.
func TestRotatePasswordRestartsAndRedacts(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	oldSecret := strings.Repeat("b2c3d4e5", 6)
	if err := sandbox.WriteEnv(p.EnvFile, &sandbox.Env{LLMAPIKey: "SUPERSECRETKEY", OpenCodePassword: oldSecret, HermesPassword: oldSecret}); err != nil {
		t.Fatal(err)
	}

	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/rotate-password", map[string]any{"which": "agent"})
	if code != http.StatusOK {
		t.Fatalf("rotate = %d; %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Job.ID == "" || resp.Job.Kind != "rotate-password" {
		t.Fatalf("job = %#v", resp.Job)
	}
	secretPattern := regexp.MustCompile(`[0-9a-f]{48}`)
	if secretPattern.Match(body) || bytes.Contains(body, []byte(oldSecret)) {
		t.Errorf("rotate response leaked a password: %s", body)
	}
	snap := waitRouteJob(t, svc, resp.Job.ID)
	if strings.Contains(strings.Join(snap.Logs, "\n"), ops.secret) {
		t.Errorf("job log leaked the new password: %#v", snap.Logs)
	}
	if ops.stops != 1 || ops.runs != 1 || ops.startAgent != 1 {
		t.Errorf("restart via Stop+Run: stops=%d runs=%d agent=%d", ops.stops, ops.runs, ops.startAgent)
	}
	if ops.lastEnv == nil || ops.lastEnv.OpenCodePassword != ops.secret {
		t.Errorf("agent hook saw wrong password: %#v", ops.lastEnv)
	}
	env, err := sandbox.LoadEnv(p.EnvFile)
	if err != nil || env.OpenCodePassword != ops.secret {
		t.Fatalf("env password = %q, err %v", env, err)
	}
	if env.HermesPassword != oldSecret {
		t.Errorf("unaffected agent password changed: %q", env.HermesPassword)
	}

	code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/password", nil)
	if code != http.StatusOK || !strings.Contains(string(body), ops.secret) {
		t.Fatalf("explicit password reveal = %d %s", code, body)
	}
	code, state := doRequest(t, h, http.MethodGet, "/api/state", nil)
	if code != http.StatusOK || strings.Contains(string(state), ops.secret) || strings.Contains(string(state), "SUPERSECRETKEY") {
		t.Errorf("list DTO leaked a secret: %d %s", code, state)
	}
}

func TestStartMemoryRefusal(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	small, err := svc.reg.Create("Kitchen Notes", "", sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	big, err := svc.reg.Create("Big Model", "", sandbox.Settings{Agent: "opencode", Memory: "8G"})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, small.ID).Dir] = true
	ops.memMB = 7700
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+big.ID+"/start", nil)
	if code != http.StatusConflict || errorCode(t, body) != "memory" {
		t.Fatalf("start refusal = %d %s", code, body)
	}
	if !strings.Contains(string(body), "Kitchen Notes") || !strings.Contains(string(body), "Stop") {
		t.Errorf("refusal did not name the sandbox: %s", body)
	}
	if ops.runs != 0 {
		t.Errorf("refused start queued %d runs", ops.runs)
	}
	ops.memMB = 100000
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes/"+big.ID+"/start", nil)
	if code != http.StatusOK {
		t.Fatalf("start with budget = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Job.ID == "" {
		t.Fatalf("start response = %s", body)
	}
	waitRouteJob(t, svc, resp.Job.ID)
}

// Review Focus #3 at the route level: a double start is refused, not queued.
func TestJobRunningConflict(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	started := make(chan struct{})
	svc.run = func(_ *sandbox.Sandbox, _ orchestrator.RunState) error {
		close(started)
		<-release
		return nil
	}
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/start", nil)
	if code != http.StatusOK {
		t.Fatalf("first start = %d %s", code, body)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first job never started")
	}
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/restart", nil)
	if code != http.StatusConflict || errorCode(t, body) != "job_running" {
		t.Fatalf("concurrent restart = %d %s", code, body)
	}
	close(release)
}

func TestJobErrorRedactsSecrets(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.Repeat("c3d4e5f6", 6)
	svc.run = func(*sandbox.Sandbox, orchestrator.RunState) error {
		return errors.New("failed with OPENCODE_PASSWORD=" + secret)
	}
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/start", nil)
	if code != http.StatusOK {
		t.Fatalf("start = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitRouteJob(t, svc, resp.Job.ID)
	if snap.Status != jobs.StatusError || strings.Contains(snap.Error, secret) {
		t.Errorf("job error = %#v", snap)
	}
	_, raw := doRequest(t, h, http.MethodGet, "/api/jobs/"+resp.Job.ID, nil)
	if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), "[REDACTED]") {
		t.Errorf("GET job leaked a secret: %s", raw)
	}
}

func TestLifecycleAndJobRoutes(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	if err := os.MkdirAll(p.HomeBackups, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.HomeBackups, "home.tar.gz"), []byte("tar"), 0600); err != nil {
		t.Fatal(err)
	}

	for _, verb := range []string{"stop", "restart", "reset", "restore-home"} {
		var body any
		if verb == "reset" {
			body = map[string]any{"backupFirst": true}
		}
		if verb == "restore-home" {
			body = map[string]any{"file": "home.tar.gz"}
		}
		code, raw := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/"+verb, body)
		if code != http.StatusOK {
			t.Fatalf("POST %s = %d %s", verb, code, raw)
		}
		var resp struct {
			Job jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || resp.Job.ID == "" {
			t.Fatalf("%s response = %s", verb, raw)
		}
		waitRouteJob(t, svc, resp.Job.ID)
	}
	if ops.stops < 2 || ops.runs != 1 || ops.resets != 1 || !ops.backupFirst {
		t.Errorf("verb wiring: stops=%d runs=%d resets=%d backupFirst=%v", ops.stops, ops.runs, ops.resets, ops.backupFirst)
	}
	code, raw := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/home-backups", nil)
	if code != http.StatusOK || !strings.Contains(string(raw), "home.tar.gz") {
		t.Errorf("home-backups = %d %s", code, raw)
	}
	code, raw = doRequest(t, h, http.MethodGet, "/api/jobs/does-not-exist", nil)
	if code != http.StatusNotFound {
		t.Errorf("unknown job route = %d %s, want 404", code, raw)
	}

	// A manually started job exposes both the snapshot and the SSE stream.
	j, err := svc.jobs.Start("probe", "", func(j *jobs.Job) error {
		time.Sleep(20 * time.Millisecond)
		j.AppendStep("one")
		j.Progress(100)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitRouteJob(t, svc, j.ID)
	code, raw = doRequest(t, h, http.MethodGet, "/api/jobs/"+j.ID, nil)
	if code != http.StatusOK || !strings.Contains(string(raw), `"step":1`) {
		t.Errorf("GET job = %d %s", code, raw)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs/"+j.ID+"/events", nil))
	if !strings.Contains(rec.Body.String(), "data: {") || !strings.Contains(rec.Body.String(), "event: done") {
		t.Errorf("SSE body = %q", rec.Body.String())
	}

	code, raw = doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/delete", map[string]any{"purge": false})
	if code != http.StatusOK || !ops.keepFolder {
		t.Errorf("delete = %d keepFolder=%v %s", code, ops.keepFolder, raw)
	}
}
