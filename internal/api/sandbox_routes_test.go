package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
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
func (r *routeRunner) StreamOut(_, _ string, _ io.Writer) error { return nil }
func (r *routeRunner) CopyToVM(_, _, _ string) error            { return nil }

// restoreRunner turns in-guest steps into an ordered trace for the restore
// route test: CopyToVM installs the archive and Exec extracts it.
type restoreRunner struct{ events *[]string }

func (r *restoreRunner) Exec(_, _ string, _ bool) (string, error) {
	*r.events = append(*r.events, "extract")
	return "", nil
}
func (r *restoreRunner) StreamOut(_, _ string, _ io.Writer) error { return nil }
func (r *restoreRunner) CopyToVM(_, _, _ string) error {
	*r.events = append(*r.events, "install")
	return nil
}

type testOps struct {
	runs, stops, resets, deletes, startAgent int
	setupCalls, teardownCalls                int
	lastState                                orchestrator.RunState
	lastEnv                                  *sandbox.Env
	backupFirst, keepFolder                  bool
	runningDirs                              map[string]bool
	memMB                                    int
	secret                                   string
	events                                   []string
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
	// The budget is enforced inside the job, so the HTTP response is a job;
	// the refusal and its message are on the job snapshot.
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+big.ID+"/start", nil)
	if code != http.StatusOK {
		t.Fatalf("start refusal = %d %s", code, body)
	}
	var refused struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &refused); err != nil {
		t.Fatal(err)
	}
	snap := waitRouteJob(t, svc, refused.Job.ID)
	if snap.Status != jobs.StatusError || !strings.Contains(snap.Error, "Kitchen Notes") || !strings.Contains(snap.Error, "Stop") {
		t.Fatalf("memory refusal job = %#v", snap)
	}
	if ops.runs != 0 {
		t.Errorf("refused start ran the VM %d times", ops.runs)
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
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("start job = %#v", snap)
	}
}

// Review Focus #3 at the route level: a double start is refused, not queued.
func TestJobRunningConflict(t *testing.T) {
	svc, h, ops, _ := newTestService(t)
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
	// A second start must also lose to the lock, even when the memory probe
	// would refuse it (job_running wins over memory).
	ops.memMB = 1
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/start", nil)
	if code != http.StatusConflict || errorCode(t, body) != "job_running" {
		t.Fatalf("concurrent start = %d %s", code, body)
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
		snap := waitRouteJob(t, svc, resp.Job.ID)
		if verb == "reset" {
			// The step list must match what Reset() actually does: it backs
			// the agent home up FIRST (SSH needs the live VM), then stops
			// the instance (orchestrator/lifecycle.go Reset).
			want := []string{"Backing up agent home", "Stopping VM", "Clean state restored"}
			if strings.Join(snap.Steps, ",") != strings.Join(want, ",") {
				t.Errorf("reset job steps = %v, want %v (Reset backs up while the VM still runs)", snap.Steps, want)
			}
		}
	}
	if ops.stops < 2 || ops.runs != 2 || ops.resets != 1 || !ops.backupFirst {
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
	if code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, raw)
	}
	var delResp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &delResp); err != nil {
		t.Fatal(err)
	}
	if snap := waitRouteJob(t, svc, delResp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("delete job = %#v", snap)
	}
	if !ops.keepFolder || ops.deletes != 1 {
		t.Errorf("delete job did not call Delete: keepFolder=%v deletes=%d", ops.keepFolder, ops.deletes)
	}
}

// TestCreateRejectsEscapedFolder: a supplied folder outside projects/ is a
// 400 bad_folder and consumes neither a name nor a port slot.
func TestCreateRejectsEscapedFolder(t *testing.T) {
	svc, h, _, dir := newTestService(t)
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Bad Folder", "folder": "/etc", "agent": "opencode",
	})
	if code != http.StatusBadRequest || errorCode(t, body) != "bad_folder" {
		t.Fatalf("create with /etc = %d %s", code, body)
	}
	if !strings.Contains(string(body), "Sandbox folders live under the projects directory.") {
		t.Errorf("bad_folder message = %s", body)
	}
	if got := len(svc.reg.List()); got != 0 {
		t.Fatalf("refused create left %d sandboxes registered", got)
	}
	// A folder inside projects/ is accepted verbatim (cleaned).
	custom := filepath.Join(dir, "projects", "custom-notes")
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Good Folder", "folder": custom, "agent": "opencode",
	})
	if code != http.StatusOK {
		t.Fatalf("create with confined folder = %d %s", code, body)
	}
	var resp struct {
		Sandbox sandbox.Sandbox `json:"sandbox"`
		Job     jobs.Snapshot   `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Sandbox.Folder != custom {
		t.Errorf("folder = %q, want %q", resp.Sandbox.Folder, custom)
	}
	waitRouteJob(t, svc, resp.Job.ID)
	if info, err := os.Stat(custom); err != nil || !info.IsDir() {
		t.Errorf("confined folder was not created: %v", err)
	}
}

// TestDeleteQueuedUnderJobLock: DELETE is a mutation like every other verb;
// while a job owns the sandbox lock it is 409 and nothing is deleted.
func TestDeleteQueuedUnderJobLock(t *testing.T) {
	svc, h, ops, _ := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	release, started := make(chan struct{}), make(chan struct{})
	defer close(release)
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
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/delete", map[string]any{"purge": true})
	if code != http.StatusConflict || errorCode(t, body) != "job_running" {
		t.Fatalf("delete during job = %d %s", code, body)
	}
	if _, err := svc.reg.Get(sb.ID); err != nil {
		t.Fatalf("sandbox vanished after refused delete: %v", err)
	}
	if ops.deletes != 0 {
		t.Errorf("refused delete still called Delete %d times", ops.deletes)
	}
}

// TestRotateConflictLeavesEnvUntouched: the new password is written inside
// the job, so a 409 never rotates it.
func TestRotateConflictLeavesEnvUntouched(t *testing.T) {
	svc, h, _, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	oldSecret := strings.Repeat("b2c3d4e5", 6)
	if err := sandbox.WriteEnv(p.EnvFile, &sandbox.Env{OpenCodePassword: oldSecret}); err != nil {
		t.Fatal(err)
	}
	release, started := make(chan struct{}), make(chan struct{})
	defer close(release)
	svc.run = func(_ *sandbox.Sandbox, _ orchestrator.RunState) error {
		close(started)
		<-release
		return nil
	}
	if code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/start", nil); code != http.StatusOK {
		t.Fatalf("first start = %d %s", code, body)
	}
	<-started
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/rotate-password", map[string]any{"which": "agent"})
	if code != http.StatusConflict || errorCode(t, body) != "job_running" {
		t.Fatalf("rotate during job = %d %s", code, body)
	}
	env, err := sandbox.LoadEnv(p.EnvFile)
	if err != nil || env.OpenCodePassword != oldSecret {
		t.Fatalf("refused rotate changed .env: %#v, %v", env, err)
	}
}

func TestPatchConflictLeavesSettingsUntouched(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true
	release, started := make(chan struct{}), make(chan struct{})
	defer close(release)
	svc.run = func(_ *sandbox.Sandbox, _ orchestrator.RunState) error {
		close(started)
		<-release
		return nil
	}
	if code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/start", nil); code != http.StatusOK {
		t.Fatalf("first start = %d %s", code, body)
	}
	<-started
	code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusConflict || errorCode(t, body) != "job_running" {
		t.Fatalf("PATCH during job = %d %s", code, body)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil || got.Settings.Agent != "opencode" {
		t.Fatalf("refused PATCH changed settings: %#v, %v", got, err)
	}
}

// TestSerializedBootsEnforceMemory: two concurrent creates never observe the
// same live set — the second boot fails the budget check instead of racing
// qemu's pidfile into existence.
func TestSerializedBootsEnforceMemory(t *testing.T) {
	svc, h, ops, _ := newTestService(t)
	ops.memMB = 6000 // one 4G VM fits in 85%; two do not
	var active, maxActive int32
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	svc.run = func(sb *sandbox.Sandbox, _ orchestrator.RunState) error {
		n := atomic.AddInt32(&active, 1)
		for {
			old := atomic.LoadInt32(&maxActive)
			if n <= old || atomic.CompareAndSwapInt32(&maxActive, old, n) {
				break
			}
		}
		ops.runningDirs[svc.paths(sb).Dir] = true
		started <- struct{}{}
		<-release
		atomic.AddInt32(&active, -1)
		return nil
	}
	var jobIDs []string
	for _, name := range []string{"One", "Two"} {
		code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
			"name": name, "agent": "opencode", "memory": "4G",
		})
		if code != http.StatusOK {
			t.Fatalf("create %s = %d %s", name, code, body)
		}
		var resp struct {
			Job jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatal(err)
		}
		jobIDs = append(jobIDs, resp.Job.ID)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no boot started")
	}
	select {
	case <-started:
		t.Fatal("two boots overlapped; memory budget can be bypassed")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	done, failed := 0, 0
	for _, id := range jobIDs {
		snap := waitRouteJob(t, svc, id)
		switch snap.Status {
		case jobs.StatusDone:
			done++
		case jobs.StatusError:
			failed++
			if !strings.Contains(snap.Error, "not enough free memory") {
				t.Errorf("second boot error = %q", snap.Error)
			}
		default:
			t.Errorf("unexpected job status %q", snap.Status)
		}
	}
	if done != 1 || failed != 1 || atomic.LoadInt32(&maxActive) != 1 {
		t.Errorf("boots done=%d failed=%d maxConcurrent=%d, want 1/1/1", done, failed, maxActive)
	}
}

// TestAddonSettingsRoutes: create accepts addons into settings; a DOCKER
// add-on edit persists on a live instance without ever bouncing it (the
// docker half of the bounce rule; the web-row kill-switch bounce is pinned
// by TestWebRowChangeBouncesLive); unknown add-on names, invalid image
// names and images on a disabled add-on are all refused with the route's
// bad_request style.
func TestAddonSettingsRoutes(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name":   "Docker Demo",
		"agent":  "opencode",
		"addons": map[string]any{"docker": map[string]any{"enabled": true, "images": []string{"alpine:3.20"}}},
	})
	if code != http.StatusOK {
		t.Fatalf("create with addons = %d %s", code, body)
	}
	var resp struct {
		Sandbox sandbox.Sandbox `json:"sandbox"`
		Job     jobs.Snapshot   `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	waitRouteJob(t, svc, resp.Job.ID)
	addon := resp.Sandbox.Settings.Addons["docker"]
	if !addon.Enabled || len(addon.Images) != 1 || addon.Images[0] != "alpine:3.20" {
		t.Fatalf("create response addons = %#v, want the docker add-on with alpine:3.20", resp.Sandbox.Settings.Addons)
	}
	if got, err := svc.reg.Get(resp.Sandbox.ID); err != nil || got.Settings.Addons["docker"].Images[0] != "alpine:3.20" {
		t.Fatalf("addons were not persisted: %#v, %v", got, err)
	}
	if code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Bad Addon", "addons": map[string]any{"puzzle": map[string]any{"enabled": true}},
	}); code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
		t.Errorf("create with unknown add-on = %d %s, want 400 bad_request", code, body)
	}

	sb := resp.Sandbox
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	for _, bad := range []any{
		map[string]any{"addons": map[string]any{"puzzle": map[string]any{"enabled": true}}},
		map[string]any{"addons": map[string]any{"docker": map[string]any{"enabled": true, "images": []string{"../x"}}}},
		map[string]any{"addons": map[string]any{"docker": map[string]any{"enabled": false, "images": []string{"alpine:3.20"}}}},
	} {
		code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", bad)
		if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
			t.Errorf("PATCH %v = %d %s, want 400 bad_request", bad, code, body)
		}
	}
	if got, err := svc.reg.Get(sb.ID); err != nil || len(got.Settings.Addons["docker"].Images) != 1 {
		t.Fatalf("a refused PATCH changed the persisted addons: %#v, %v", got, err)
	}

	// The valid change lands on the LIVE sandbox with no bounce: no restart
	// flag, no job, and neither stop nor run was called again.
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{
		"addons": map[string]any{"docker": map[string]any{"enabled": true, "images": []string{"alpine:3.20", "golang:1.22"}}},
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH addons on live sandbox = %d %s", code, body)
	}
	var patchResp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &patchResp); err != nil {
		t.Fatal(err)
	}
	if patchResp.Restart || patchResp.Job.ID != "" {
		t.Fatalf("addons PATCH bounced the running sandbox: %s", body)
	}
	if ops.stops != 0 || ops.runs != 1 {
		t.Errorf("addons change invoked the lifecycle: stops=%d runs=%d, want 0/1 (only the create job booted it)", ops.stops, ops.runs)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil || len(got.Settings.Addons["docker"].Images) != 2 || got.Settings.Addons["docker"].Images[1] != "golang:1.22" {
		t.Fatalf("addons after PATCH = %#v, %v", got, err)
	}

	// Turning the add-on off with no images left is accepted and persisted.
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{
		"addons": map[string]any{"docker": map[string]any{"enabled": false}},
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH addons off = %d %s", code, body)
	}
	if got, err := svc.reg.Get(sb.ID); err != nil || got.Settings.Addons["docker"].Enabled || len(got.Settings.Addons["docker"].Images) != 0 {
		t.Fatalf("addons off not persisted: %#v, %v", got, err)
	}
}

// TestWebAddonNameValidated: "web" is a known add-on; enabling it needs a
// catalog provider, and images never attach to it. A provider outside the
// catalog and images on web are refused with the route's bad_request style.
func TestWebAddonNameValidated(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	for _, bad := range []map[string]any{
		{"name": "Web Bogus", "addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "bogus"}}},
		{"name": "Web NoProvider", "addons": map[string]any{"web": map[string]any{"enabled": true}}},
		{"name": "Web Images", "addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily", "images": []string{"alpine:3.20"}}}},
		{"name": "Web Images Off", "addons": map[string]any{"web": map[string]any{"enabled": false, "provider": "tavily", "images": []string{"alpine:3.20"}}}},
	} {
		code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", bad)
		if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
			t.Errorf("create %v = %d %s, want 400 bad_request", bad, code, body)
		}
	}
	// The valid form is accepted and the provider persists. "all" mode keeps
	// this case about the add-on name: the model-only consent rule is a
	// settings-semantics concern (pinned separately), not validation's.
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Web Demo", "networkMode": "all",
		"addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily"}},
	})
	if code != http.StatusOK {
		t.Fatalf("create with web add-on = %d %s", code, body)
	}
	var resp struct {
		Sandbox sandbox.Sandbox `json:"sandbox"`
		Job     jobs.Snapshot   `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	waitRouteJob(t, svc, resp.Job.ID)
	addon := resp.Sandbox.Settings.Addons["web"]
	if !addon.Enabled || addon.Provider != "tavily" || len(addon.Images) != 0 {
		t.Fatalf("create response web addon = %#v, want enabled tavily with no images", addon)
	}
	if got, err := svc.reg.Get(resp.Sandbox.ID); err != nil || got.Settings.Addons["web"].Provider != "tavily" {
		t.Fatalf("web provider was not persisted: %#v, %v", got, err)
	}
}

// webNeedsInternetText is the verbatim refusal line (Review Focus #1): raw
// API calls that enable web browse on a model-only sandbox get exactly this
// message, and the server never flips the mode for them.
const webNeedsInternetText = "Web browse needs internet access. Switch this sandbox to 'Only these sites' or 'Everything' first."

func errorMessage(t *testing.T, body []byte) string {
	t.Helper()
	var resp struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("error body %q is not JSON: %v", body, err)
	}
	return resp.Error.Message
}

func hasDomain(domains []string, want string) bool {
	for _, d := range domains {
		if d == want {
			return true
		}
	}
	return false
}

func countFolded(domains []string, want string) int {
	n := 0
	for _, d := range domains {
		if normalizeDomain(d) == want {
			n++
		}
	}
	return n
}

// TestWebModelOnlyRefused: create AND patch enabling web with mode
// model-only get a 400 carrying exactly the refusal line, and nothing is
// persisted or mode-flipped. The mirror rule — PATCHing a web-on sandbox
// down to model-only — is refused the same way.
func TestWebModelOnlyRefused(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	for _, body := range []map[string]any{
		{"name": "Refused One", "networkMode": "model-only", "addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily"}}},
		{"name": "Refused Two", "addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily"}}}, // default mode is model-only
	} {
		code, raw := doRequest(t, h, http.MethodPost, "/api/sandboxes", body)
		if code != http.StatusBadRequest {
			t.Fatalf("create %v = %d %s, want 400", body, code, raw)
		}
		if got := errorMessage(t, raw); got != webNeedsInternetText {
			t.Errorf("create refusal message = %q, want exactly %q", got, webNeedsInternetText)
		}
	}
	if got := len(svc.reg.List()); got != 0 {
		t.Fatalf("refused creates left %d sandboxes registered", got)
	}

	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	code, raw := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{
		"addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily"}},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PATCH web on model-only = %d %s, want 400", code, raw)
	}
	if got := errorMessage(t, raw); got != webNeedsInternetText {
		t.Errorf("PATCH refusal message = %q, want exactly %q", got, webNeedsInternetText)
	}
	if got, err := svc.reg.Get(sb.ID); err != nil || got.Settings.NetworkMode != "model-only" || got.Settings.Addons["web"].Enabled {
		t.Fatalf("refused PATCH changed the sandbox: %#v, %v", got, err)
	}

	// Review Focus #1's mirror: a web-on sandbox can never be flipped down
	// to model-only either.
	on, err := svc.reg.Create("flipper", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"api.tavily.com"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}})
	if err != nil {
		t.Fatal(err)
	}
	code, raw = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+on.ID+"/settings", map[string]any{"networkMode": "model-only"})
	if code != http.StatusBadRequest {
		t.Fatalf("PATCH model-only on web-on = %d %s, want 400", code, raw)
	}
	if got := errorMessage(t, raw); got != webNeedsInternetText {
		t.Errorf("flip refusal message = %q, want exactly %q", got, webNeedsInternetText)
	}
	if got, err := svc.reg.Get(on.ID); err != nil || got.Settings.NetworkMode != "sites" {
		t.Fatalf("refused mode flip changed the sandbox: %#v, %v", got, err)
	}
}

// TestWebDomainUnionOnEveryWrite: with web on and mode sites the server
// re-unions the provider's catalog host into Settings.Domains on EVERY
// write, so a sites-editor full-replacement save can never drop it
// (Review Focus #2). Comparison is whitespace/case-folded like
// net.WriteWhitelist; user entries stay as entered.
func TestWebDomainUnionOnEveryWrite(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, err := svc.reg.Create("sites box", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}})
	if err != nil {
		t.Fatal(err)
	}
	url := "/api/sandboxes/" + sb.ID + "/settings"

	// A mode+domains write never mentioning the provider host still keeps
	// it: the stored set carries bbc.co.uk AND api.tavily.com.
	code, raw := doRequest(t, h, http.MethodPatch, url, map[string]any{"networkMode": "sites", "domains": []string{"bbc.co.uk"}})
	if code != http.StatusOK {
		t.Fatalf("PATCH sites+domains = %d %s", code, raw)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDomain(got.Settings.Domains, "bbc.co.uk") || !hasDomain(got.Settings.Domains, "api.tavily.com") {
		t.Fatalf("domains after mode write = %#v, want bbc.co.uk and api.tavily.com", got.Settings.Domains)
	}

	// The later replacement save (Review Focus #2): omits the provider
	// host entirely, which must still survive.
	code, raw = doRequest(t, h, http.MethodPatch, url, map[string]any{"domains": []string{"bbc.co.uk"}})
	if code != http.StatusOK {
		t.Fatalf("PATCH replacement domains = %d %s", code, raw)
	}
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDomain(got.Settings.Domains, "bbc.co.uk") || countFolded(got.Settings.Domains, "api.tavily.com") != 1 {
		t.Fatalf("replacement save dropped or duplicated the provider host: %#v", got.Settings.Domains)
	}

	// Case-folded: an entry the user typed that folds to the provider host
	// counts as present (kept as entered, no second add).
	code, raw = doRequest(t, h, http.MethodPatch, url, map[string]any{"domains": []string{"bbc.co.uk", "API.Tavily.com"}})
	if code != http.StatusOK {
		t.Fatalf("PATCH case variant = %d %s", code, raw)
	}
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Settings.Domains) != 2 || got.Settings.Domains[1] != "API.Tavily.com" {
		t.Fatalf("case-folded provider entry was rewritten or re-added: %#v", got.Settings.Domains)
	}

	// Whitespace-folded: WriteWhitelist strips all internal whitespace, so
	// "api . tavily .com" is the same host and must not trigger an add.
	code, raw = doRequest(t, h, http.MethodPatch, url, map[string]any{"domains": []string{"bbc.co.uk", "api . tavily .com"}})
	if code != http.StatusOK {
		t.Fatalf("PATCH whitespace variant = %d %s", code, raw)
	}
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Settings.Domains) != 2 || got.Settings.Domains[1] != "api . tavily .com" {
		t.Fatalf("whitespace-folded provider entry was rewritten or re-added: %#v", got.Settings.Domains)
	}
}

// TestWebAllModeNoDowngrade: Review Focus #5 — "Everything" is sacred.
// Patching a web-on sandbox to mode all is accepted as-is: no whitelist
// involvement (Domains untouched), no downgrade to sites, and the standard
// mode-change restart job on a live box.
func TestWebAllModeNoDowngrade(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("all mode", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	code, raw := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"networkMode": "all"})
	if code != http.StatusOK {
		t.Fatalf("PATCH mode all = %d %s", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.ID == "" || resp.Job.Kind != "restart" {
		t.Fatalf("mode all PATCH response = %s, want the standard restart job", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restart job = %#v", snap)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.NetworkMode != "all" || !got.Settings.Addons["web"].Enabled {
		t.Errorf("settings after mode all = %#v", got.Settings)
	}
	if len(got.Settings.Domains) != 1 || got.Settings.Domains[0] != "bbc.co.uk" {
		t.Errorf("domains after mode all = %#v, want untouched [bbc.co.uk] with no provider host involved", got.Settings.Domains)
	}
	if ops.stops != 1 || ops.runs != 1 {
		t.Errorf("mode all bounce lifecycle: stops=%d runs=%d, want 1/1", ops.stops, ops.runs)
	}
}

// TestWebEnableBouncesLiveOnlyWhenDomainsGrew: enabling web on a LIVE
// sites sandbox with no provider host yet unions it in — the merge grew
// the whitelist, so the write bounces through the existing restart job.
// Repeating the identical PATCH adds nothing: the stored web row and the
// merged one carry the same (Enabled, Provider) tuple, so restart:false
// and the row-unchanged rule from TestWebRowUnchangedNoBounce stand.
func TestWebEnableBouncesLiveOnlyWhenDomainsGrew(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("live sites", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk"}})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	url := "/api/sandboxes/" + sb.ID + "/settings"
	webPatch := map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily"}}}

	code, raw := doRequest(t, h, http.MethodPatch, url, webPatch)
	if code != http.StatusOK {
		t.Fatalf("PATCH enable web = %d %s", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.ID == "" || resp.Job.Kind != "restart" {
		t.Fatalf("enable-web PATCH response = %s, want restart:true with the restart job", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restart job = %#v", snap)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDomain(got.Settings.Domains, "api.tavily.com") || !got.Settings.Addons["web"].Enabled {
		t.Fatalf("enable-web not persisted: %#v", got.Settings)
	}
	if ops.stops != 1 || ops.runs != 1 {
		t.Errorf("enable-web bounce: stops=%d runs=%d, want 1/1", ops.stops, ops.runs)
	}

	// Idempotent repeat: the provider host is already stored and the web
	// row arrives identical, so nothing grew and nothing changed — this
	// PATCH stays bounce-free. Fresh struct: the first response's Job must
	// not bleed into this check.
	code, raw = doRequest(t, h, http.MethodPatch, url, webPatch)
	if code != http.StatusOK {
		t.Fatalf("repeat PATCH enable web = %d %s", code, raw)
	}
	var repeatResp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &repeatResp); err != nil {
		t.Fatal(err)
	}
	if repeatResp.Restart || repeatResp.Job.ID != "" {
		t.Fatalf("repeat PATCH response = %s, want restart:false with no job", raw)
	}
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if countFolded(got.Settings.Domains, "api.tavily.com") != 1 {
		t.Errorf("repeat PATCH duplicated the provider host: %#v", got.Settings.Domains)
	}
	if ops.stops != 1 || ops.runs != 1 {
		t.Errorf("repeat PATCH invoked the lifecycle: stops=%d runs=%d, want 1/1 (only the first bounce)", ops.stops, ops.runs)
	}
}

// TestWebOffKeepsDomains: disabling web never auto-removes domains — the
// provider entry stays in the whitelist (the sites editor owns removal).
// Under the 2026-12-02 amendment the off-toggle DOES bounce the live box
// (the kill-switch must stop browsing now), but that bounce leaves the
// stored whitelist untouched — provider hosts are kept even though the
// live box no longer needs them.
func TestWebOffKeepsDomains(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("web off", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk", "api.tavily.com"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	code, raw := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{
		"addons": map[string]any{"web": map[string]any{"enabled": false}},
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH web off = %d %s", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.ID == "" || resp.Job.Kind != "restart" {
		t.Fatalf("web-off PATCH response = %s, want restart:true with the restart job (the kill-switch bounces a live box)", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("web-off restart job = %#v", snap)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.Addons["web"].Enabled {
		t.Errorf("web still enabled: %#v", got.Settings.Addons)
	}
	if len(got.Settings.Domains) != 2 || got.Settings.Domains[0] != "bbc.co.uk" || got.Settings.Domains[1] != "api.tavily.com" {
		t.Errorf("domains after web off = %#v, want exactly [bbc.co.uk api.tavily.com]", got.Settings.Domains)
	}
	if ops.stops != 1 || ops.runs != 1 {
		t.Errorf("web-off change lifecycle: stops=%d runs=%d, want 1/1 (the amended kill-switch bounce)", ops.stops, ops.runs)
	}
}

// TestWebRowChangeBouncesLive: the 2026-12-02 amendment, isolated from the
// union rule. A LIVE sites box whose whitelist ALREADY carries every
// provider host (so the merge grows NOTHING and domainsGrew stays silent):
// each web-row change — OFF, back ON, and a provider switch — bounces
// through the existing restart job in its own right. Mirrors the
// TestWebEnableBouncesLiveOnlyWhenDomainsGrew harness exactly.
func TestWebRowChangeBouncesLive(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("live sites", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk", "api.tavily.com", "api.firecrawl.dev"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	url := "/api/sandboxes/" + sb.ID + "/settings"

	// Every PATCH below answers the standard restart job and completes.
	bounced := func(label string, body map[string]any, wantStops, wantRuns int) {
		t.Helper()
		code, raw := doRequest(t, h, http.MethodPatch, url, body)
		if code != http.StatusOK {
			t.Fatalf("%s PATCH = %d %s", label, code, raw)
		}
		var resp struct {
			Restart bool          `json:"restart"`
			Job     jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.Restart || resp.Job.ID == "" || resp.Job.Kind != "restart" {
			t.Fatalf("%s PATCH response = %s, want restart:true with the restart job (the web row alone must bounce)", label, raw)
		}
		if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
			t.Fatalf("%s restart job = %#v", label, snap)
		}
		if ops.stops != wantStops || ops.runs != wantRuns {
			t.Errorf("%s bounce lifecycle: stops=%d runs=%d, want %d/%d", label, ops.stops, ops.runs, wantStops, wantRuns)
		}
	}

	// 1. ON→OFF with the whitelist untouched by the merge: off stops
	// browsing NOW.
	bounced("web off", map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": false}}}, 1, 1)
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.Addons["web"].Enabled {
		t.Errorf("web-off not persisted: %#v", got.Settings.Addons)
	}
	if len(got.Settings.Domains) != 3 {
		t.Errorf("domains after web off = %#v, want the stored three untouched", got.Settings.Domains)
	}

	// 2. OFF→ON with the tavily host already whitelisted (its stay-behind
	// from the create): no growth, yet on configures NOW.
	bounced("web on", map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily"}}}, 2, 2)

	// 3. Provider switch tavily→firecrawl with BOTH hosts already in
	// Domains: the merge grows nothing — the provider bit alone bounces.
	bounced("web firecrawl", map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "firecrawl"}}}, 3, 3)
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.Addons["web"].Provider != "firecrawl" {
		t.Errorf("provider switch not persisted: %#v", got.Settings.Addons)
	}
	if len(got.Settings.Domains) != 3 || countFolded(got.Settings.Domains, "api.tavily.com") != 1 || countFolded(got.Settings.Domains, "api.firecrawl.dev") != 1 {
		t.Errorf("domains after provider switch = %#v, want the stored three untouched", got.Settings.Domains)
	}
}

// TestWebRowUnchangedNoBounce: the never-bounce half of the amended rule,
// pinned on a LIVE box. Re-sending the identical web row (same enabled bit
// AND provider) is not a row change, and a docker-row-only edit — the web
// row re-sent identical because the PATCH replaces the whole map — still
// never bounces (the Task-2 docker rule stands unchanged).
func TestWebRowUnchangedNoBounce(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("live sites", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk", "api.tavily.com"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	url := "/api/sandboxes/" + sb.ID + "/settings"
	quiet := func(label string, body map[string]any) {
		t.Helper()
		code, raw := doRequest(t, h, http.MethodPatch, url, body)
		if code != http.StatusOK {
			t.Fatalf("%s PATCH = %d %s", label, code, raw)
		}
		var resp struct {
			Restart bool          `json:"restart"`
			Job     jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Restart || resp.Job.ID != "" {
			t.Fatalf("%s PATCH response = %s, want restart:false with no job", label, raw)
		}
	}

	quiet("identical web row", map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": true, "provider": "tavily"}}})

	// Docker-row-only change: the web row must ride along byte-identical
	// (the server replaces the whole map), and only docker moves.
	quiet("docker-only change", map[string]any{"addons": map[string]any{
		"web":    map[string]any{"enabled": true, "provider": "tavily"},
		"docker": map[string]any{"enabled": true, "images": []string{"alpine:3.20"}},
	}})
	if ops.stops != 0 || ops.runs != 0 {
		t.Errorf("unchanged-row PATCHes invoked the lifecycle: stops=%d runs=%d, want 0/0", ops.stops, ops.runs)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Settings.Addons["web"].Enabled || got.Settings.Addons["web"].Provider != "tavily" {
		t.Errorf("web row drifted on a docker-only edit: %#v", got.Settings.Addons)
	}
	if !got.Settings.Addons["docker"].Enabled || len(got.Settings.Addons["docker"].Images) != 1 || got.Settings.Addons["docker"].Images[0] != "alpine:3.20" {
		t.Errorf("docker row not persisted: %#v", got.Settings.Addons)
	}
}

// TestWebRowChangeStoppedBox: the kill-switch bounce is for LIVE boxes
// only — a stopped sandbox already keeps the existing "!bounce ||
// !instanceRunning" pass-through: restart:false, no job at all, settings
// persisted for the next start.
func TestWebRowChangeStoppedBox(t *testing.T) {
	svc, h, ops, _ := newTestService(t) // NOT ops.runningDirs: stopped box
	sb, err := svc.reg.Create("stopped", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk", "api.tavily.com"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}})
	if err != nil {
		t.Fatal(err)
	}
	code, raw := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{
		"addons": map[string]any{"web": map[string]any{"enabled": false}},
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH web off (stopped) = %d %s", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Restart || resp.Job.ID != "" {
		t.Fatalf("stopped-box web-off PATCH response = %s, want restart:false with no job", raw)
	}
	if ops.stops != 0 || ops.runs != 0 {
		t.Errorf("stopped-box PATCH invoked the lifecycle: stops=%d runs=%d, want 0/0", ops.stops, ops.runs)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.Addons["web"].Enabled {
		t.Errorf("web-off not persisted on the stopped box: %#v", got.Settings.Addons)
	}
}

// TestRestoreRouteRefusesLiveAndBootsTemporarily: a live sandbox is refused
// synchronously; otherwise the job boots without an agent, installs+extracts
// the archive and leaves the sandbox stopped.
func TestRestoreRouteRefusesLiveAndBootsTemporarily(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	if err := os.MkdirAll(p.HomeBackups, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.HomeBackups, "home.tar.gz"), []byte("TAR"), 0600); err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[p.Dir] = true
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/restore-home", map[string]any{"file": "home.tar.gz"})
	if code != http.StatusConflict || errorCode(t, body) != "sandbox_running" ||
		!strings.Contains(string(body), "Stop the sandbox before restoring.") {
		t.Fatalf("restore on live sandbox = %d %s", code, body)
	}
	if len(ops.events) != 0 || ops.runs != 0 {
		t.Fatalf("refused restore booted the VM: events=%v runs=%d", ops.events, ops.runs)
	}
	delete(ops.runningDirs, p.Dir)
	svc.runner = func(_ *sandbox.Sandbox, _ sandbox.Paths, _ func(string)) (guest.Runner, error) {
		return &restoreRunner{events: &ops.events}, nil
	}
	svc.run = func(_ *sandbox.Sandbox, st orchestrator.RunState) error {
		ops.events = append(ops.events, "boot")
		if st.StartAgent != nil || st.Network == nil {
			t.Errorf("restore boot must have full network and no agent: %#v", st)
		}
		return nil
	}
	oldStop := svc.stop
	svc.stop = func(sb *sandbox.Sandbox, p sandbox.Paths, logf func(string)) error {
		ops.events = append(ops.events, "stop")
		return oldStop(sb, p, logf)
	}
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/restore-home", map[string]any{"file": "home.tar.gz"})
	if code != http.StatusOK {
		t.Fatalf("restore = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Job.Kind != "restore" {
		t.Errorf("restore job kind = %q", resp.Job.Kind)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restore job = %#v", snap)
	}
	if got, want := strings.Join(ops.events, ","), "boot,install,extract,stop"; got != want {
		t.Fatalf("restore order = %q, want %q", got, want)
	}
}

// TestRestoreTempBootHoldsBootMu: the restore route's temporary agentless
// boot must go through the same bootMu gate as runJobForBackup and every
// start, so it cannot race another VM's pidfile or shared firmware.
func TestRestoreTempBootHoldsBootMu(t *testing.T) {
	svc, h, _, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	if err := os.MkdirAll(p.HomeBackups, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.HomeBackups, "home.tar.gz"), []byte("TAR"), 0600); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	booting := make(chan struct{})
	muHeld := make(chan struct{})
	svc.run = func(_ *sandbox.Sandbox, st orchestrator.RunState) error {
		if st.StartAgent != nil {
			t.Error("restore temporary boot must be agentless")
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

	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/restore-home",
		map[string]any{"file": "home.tar.gz"})
	if code != http.StatusOK {
		t.Fatalf("restore = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	select {
	case <-booting:
	case <-time.After(2 * time.Second):
		t.Fatal("restore temporary boot never started")
	}
	select {
	case <-muHeld:
		t.Fatal("bootMu was free during the restore temporary boot")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-muHeld:
	case <-time.After(2 * time.Second):
		t.Fatal("bootMu was never released after the restore temporary boot")
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restore job = %#v, want done", snap)
	}
}

// TestRestoreRefusedUnderMemoryBudget: unlike the rebuild's post-stopAll
// temp boots, restore can run while other sandboxes are live (only the
// restore target's own liveness is refused), so its temporary boot must
// pass the same CanStart budget as a normal start before booting.
func TestRestoreRefusedUnderMemoryBudget(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	target, err := svc.reg.Create("Restore Target", "", sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	neighbor, err := svc.reg.Create("Neighbor", "", sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, target.ID)
	if err := os.MkdirAll(p.HomeBackups, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.HomeBackups, "home.tar.gz"), []byte("TAR"), 0600); err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, neighbor.ID).Dir] = true
	ops.memMB = 6000 // one 4G VM fits 85%; the neighbor plus this temp boot do not

	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+target.ID+"/restore-home",
		map[string]any{"file": "home.tar.gz"})
	if code != http.StatusOK {
		t.Fatalf("restore = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitRouteJob(t, svc, resp.Job.ID)
	if snap.Status != jobs.StatusError || !strings.Contains(snap.Error, "not enough free memory") ||
		!strings.Contains(snap.Error, "Neighbor") {
		t.Fatalf("restore under budget pressure = %#v, want a CanStart refusal naming Neighbor", snap)
	}
	if ops.runs != 0 || ops.stops != 0 {
		t.Errorf("refused restore booted (runs=%d) or stopped (stops=%d) a VM", ops.runs, ops.stops)
	}

	ops.memMB = 100000
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes/"+target.ID+"/restore-home",
		map[string]any{"file": "home.tar.gz"})
	if code != http.StatusOK {
		t.Fatalf("restore with budget = %d %s", code, body)
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restore with budget = %#v, want done", snap)
	}
	if ops.runs != 1 || ops.startAgent != 0 {
		t.Errorf("restore temp boot wiring: runs=%d startAgent=%d, want 1/0", ops.runs, ops.startAgent)
	}
}
