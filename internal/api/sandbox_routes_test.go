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
	"sync"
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
	return newTestServiceWithProxies(t, nil)
}

// newTestServiceWithProxies is newTestService with an agent-proxy seam
// injected through Deps.AgentProxies. Passing nil keeps the tolerated no-op
// path every other test in this file runs; the lifecycle pins below inject a
// fake to observe the create/delete ordering without a real listener.
func newTestServiceWithProxies(t *testing.T, proxies AgentProxyManager) (*sandboxService, http.Handler, *testOps, string) {
	t.Helper()
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	mgr := jobs.NewManager()
	// One config instance for both the service and the handler: in production
	// they are the same pointer (fillDefaults wires srv.cfg from deps.Cfg), and
	// sharing it here lets a test aim the model endpoint (svc.cfg) at a stub and
	// have createSandbox — which reads the handler's cfg — see it.
	cfg := &config.ServerConfig{}
	svc := newSandboxService(Deps{
		Cfg:          cfg,
		Reg:          reg,
		StateDir:     dir,
		Jobs:         mgr,
		AgentProxies: proxies,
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
		Cfg:      cfg,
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

// TestSetPasswordVerbatimAndRefusals pins the operator-chosen password: the
// operator owns the policy, so every value except a line break is stored
// VERBATIM — quotes, backslashes, spaces, UTF-8, short and padded included —
// and an explicit Reveal shows exactly it. A line break is the one refusal
// the channel forces (every env file in the path is line-based) and is a 400
// BEFORE any env write or bounce. An absent password still rotates random, so
// the old contract survives.
func TestSetPasswordVerbatimAndRefusals(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	if err := sandbox.WriteEnv(p.EnvFile, &sandbox.Env{LLMAPIKey: "SUPERSECRETKEY", OpenCodePassword: "b2c3d4e5b2c3d4e5", HermesPassword: "b2c3d4e5b2c3d4e5"}); err != nil {
		t.Fatal(err)
	}

	for _, pw := range []string{"com espaço e ção", "pässwörd-ção-1", `pa"ss wör\d-1`, "short", " leading and trailing "} {
		code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/rotate-password",
			map[string]any{"which": "agent", "password": pw})
		if code != http.StatusOK {
			t.Fatalf("set %q = %d; %s", pw, code, body)
		}
		var resp struct {
			Job jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(body, &resp); err != nil || resp.Job.ID == "" {
			t.Fatalf("set %q response = %s (%v)", pw, body, err)
		}
		if bytes.Contains(body, []byte(pw)) {
			t.Errorf("set response leaked the password: %s", body)
		}
		snap := waitRouteJob(t, svc, resp.Job.ID)
		if strings.Contains(strings.Join(snap.Logs, "\n"), pw) {
			t.Errorf("job log leaked the set password: %#v", snap.Logs)
		}
		env, err := sandbox.LoadEnv(p.EnvFile)
		if err != nil || env.OpenCodePassword != pw {
			t.Fatalf("set %q stored as %q (err %v)", pw, env.OpenCodePassword, err)
		}
		code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/password", nil)
		var revealed struct {
			Password string `json:"password"`
		}
		if err := json.Unmarshal(body, &revealed); err != nil || revealed.Password != pw {
			t.Fatalf("reveal after setting %q = %d %s (err %v)", pw, code, body, err)
		}
	}

	// Refusals happen before the env write: nothing above moved, and each bad
	// value answers 400 without queuing a job.
	before, err := sandbox.LoadEnv(p.EnvFile)
	if err != nil {
		t.Fatal(err)
	}
	// The operator owns the policy: quotes, backslashes, short and padded
	// values all set verbatim above. The ONLY refusal the channel forces is
	// a line break — every env file in the path is line-based.
	for _, bad := range []string{"line\nbreak", "cr\rbreak"} {
		code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/rotate-password",
			map[string]any{"which": "agent", "password": bad})
		if code != http.StatusBadRequest {
			t.Errorf("refusal for %q = %d; %s", bad, code, body)
		}
	}
	after, err := sandbox.LoadEnv(p.EnvFile)
	if err != nil || after.OpenCodePassword != before.OpenCodePassword {
		t.Fatalf("a refused set touched the env: %#v vs %#v (err %v)", after, before, err)
	}

	// Absent password: the old random rotation, unchanged.
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/rotate-password",
		map[string]any{"which": "agent"})
	if code != http.StatusOK {
		t.Fatalf("random rotate = %d; %s", code, body)
	}
	var lastResp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &lastResp); err != nil || lastResp.Job.ID == "" {
		t.Fatalf("random rotate response = %s (%v)", body, err)
	}
	waitRouteJob(t, svc, lastResp.Job.ID)
	env, err := sandbox.LoadEnv(p.EnvFile)
	if err != nil || env.OpenCodePassword != ops.secret {
		t.Fatalf("random rotate stored %q, want the generated secret", env.OpenCodePassword)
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
	ops.memMB = 4818 // two 2 GB baselines need 4819 MB at 85% headroom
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
	ops.memMB = 3600 // one 2 GB baseline fits in 85%; two do not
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

// TestWebModelOnlyAllowedNow: the pipe is provider-free, so web browse is
// legal in EVERY network mode — the host web containers answer over the
// per-slot pipe listener regardless of the sandbox's whitelist. Creating a
// model-only sandbox with web on answers 200, and PATCHing web on an
// existing model-only box persists cleanly: no refusal, no mode flip, the
// stored web row simply enabled.
func TestWebModelOnlyAllowedNow(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Model Only Web", "networkMode": "model-only",
		"addons": map[string]any{"web": map[string]any{"enabled": true}},
	})
	if code != http.StatusOK {
		t.Fatalf("create web-on model-only = %d %s, want 200 (web is legal in every mode now)", code, body)
	}
	var resp struct {
		Sandbox sandbox.Sandbox `json:"sandbox"`
		Job     jobs.Snapshot   `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	waitRouteJob(t, svc, resp.Job.ID)
	got, err := svc.reg.Get(resp.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.NetworkMode != "model-only" || !got.Settings.Addons["web"].Enabled || len(got.Settings.Domains) != 0 {
		t.Fatalf("model-only create with web = %#v, want the mode untouched, web on, no domains involved", got.Settings)
	}

	sb, err := svc.reg.Create("patch me", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{
		"addons": map[string]any{"web": map[string]any{"enabled": true}},
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH web on model-only = %d %s, want 200 (no interlock survives)", code, body)
	}
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.NetworkMode != "model-only" || !got.Settings.Addons["web"].Enabled {
		t.Fatalf("after PATCH = %#v, want web on with the mode untouched", got.Settings)
	}
}

// TestWebRowChangeBouncesLive: the 2026-12-02 amendment, on an enabled-
// flip-only row. A LIVE sites box: each web-row change — OFF, then back
// ON — bounces through the existing restart job in its own right; there is
// nothing else the web row carries, and the whitelist never moves on its
// own (no provider hosts exist any more).
func TestWebRowChangeBouncesLive(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("live sites", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true}}})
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

	// 1. ON→OFF: off stops browsing NOW.
	bounced("web off", map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": false}}}, 1, 1)
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.Addons["web"].Enabled {
		t.Errorf("web-off not persisted: %#v", got.Settings.Addons)
	}
	if len(got.Settings.Domains) != 1 || got.Settings.Domains[0] != "bbc.co.uk" {
		t.Errorf("domains after web off = %#v, want the stored whitelist untouched", got.Settings.Domains)
	}

	// 2. OFF→ON: on wires the pipe NOW.
	bounced("web on", map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": true}}}, 2, 2)
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Settings.Addons["web"].Enabled {
		t.Errorf("web-on not persisted: %#v", got.Settings.Addons)
	}
	if len(got.Settings.Domains) != 1 || got.Settings.Domains[0] != "bbc.co.uk" {
		t.Errorf("domains after web on = %#v, want the stored whitelist untouched", got.Settings.Domains)
	}
}

// TestWebRowUnchangedNoBounce: the never-bounce half of the amended rule,
// pinned on a LIVE box. Re-sending the identical web row (same enabled bit)
// is not a row change, and a docker-row-only edit — the web row re-sent
// identical because the PATCH replaces the whole map — still never bounces
// (the Task-2 docker rule stands unchanged).
func TestWebRowUnchangedNoBounce(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("live sites", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true}}})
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

	quiet("identical web row", map[string]any{"addons": map[string]any{"web": map[string]any{"enabled": true}}})

	// Docker-row-only change: the web row must ride along byte-identical
	// (the server replaces the whole map), and only docker moves.
	quiet("docker-only change", map[string]any{"addons": map[string]any{
		"web":    map[string]any{"enabled": true},
		"docker": map[string]any{"enabled": true, "images": []string{"alpine:3.20"}},
	}})
	if ops.stops != 0 || ops.runs != 0 {
		t.Errorf("unchanged-row PATCHes invoked the lifecycle: stops=%d runs=%d, want 0/0", ops.stops, ops.runs)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Settings.Addons["web"].Enabled {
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
	sb, err := svc.reg.Create("stopped", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "sites", Domains: []string{"bbc.co.uk"}, Addons: map[string]sandbox.Addon{"web": {Enabled: true}}})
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
	ops.memMB = 3600 // one 2 GB baseline fits 85%; the neighbor plus this temp boot do not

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

// fakeAgentProxy is the api.AgentProxyManager seam the lifecycle pins below
// inject: it records every call (and the sandbox it received) so the create
// and delete ordering is observable without binding a real listener. The real
// implementation is *agentproxy.Manager; the api package only ever sees this
// narrow interface, which is what keeps unit tests free of the proxy package.
type fakeAgentProxy struct {
	mu      sync.Mutex
	events  []string
	adds    []*sandbox.Sandbox
	removes []string
	addErr  error
}

func (f *fakeAgentProxy) record(event string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

func (f *fakeAgentProxy) Sync([]*sandbox.Sandbox) map[string]error {
	f.record("sync")
	return map[string]error{}
}

func (f *fakeAgentProxy) Add(sb *sandbox.Sandbox) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adds = append(f.adds, sb)
	f.events = append(f.events, "add:"+sb.ID)
	return f.addErr
}

func (f *fakeAgentProxy) Remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, id)
	f.events = append(f.events, "remove:"+id)
}

func (f *fakeAgentProxy) Close() { f.record("close") }

func (f *fakeAgentProxy) trace() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func joined(events []string) string { return strings.Join(events, ",") }

// TestCreateBindsAgentProxyBeforeJobQueued pins the create lifecycle: once
// the registry record is final (record + folder update + folder mkdir), the
// sandbox's session-gated listener is bound through the manager BEFORE the
// boot job is queued, and the manager receives that finalized record.
func TestCreateBindsAgentProxyBeforeJobQueued(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, _, dir := newTestServiceWithProxies(t, proxies)
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Proxy Box", "agent": "opencode",
	})
	if code != http.StatusOK {
		t.Fatalf("POST /api/sandboxes = %d; %s", code, body)
	}
	var resp struct {
		Sandbox sandbox.Sandbox `json:"sandbox"`
		Job     jobs.Snapshot   `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if len(proxies.adds) != 1 {
		t.Fatalf("manager Add calls = %d, want 1", len(proxies.adds))
	}
	added := proxies.adds[0]
	wantFolder := filepath.Join(dir, "projects", resp.Sandbox.ID)
	if added.ID != resp.Sandbox.ID || added.Settings.Agent != "opencode" ||
		added.Ports.AgentWeb != sandbox.PortsForSlot(0).AgentWeb ||
		added.Ports.AgentVM != sandbox.PortsForSlot(0).AgentVM || added.Folder != wantFolder {
		t.Errorf("manager received %#v, want the finalized slot-0 record with folder %q", added, wantFolder)
	}
	if len(proxies.removes) != 0 {
		t.Errorf("successful create removed a listener: %v", proxies.trace())
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("create job = %#v", snap)
	}
}

// TestCreateRollsBackWhenAgentProxyAddFails: a sandbox whose agent port
// cannot be bound must not boot and must not linger in the registry. The
// request fails with an honest error naming the manager's own message, the
// registry keeps no orphan, the folder this request created is gone, and the
// port slot is reusable by the next create.
func TestCreateRollsBackWhenAgentProxyAddFails(t *testing.T) {
	proxies := &fakeAgentProxy{addErr: errors.New("listen :9090: permission denied")}
	svc, h, _, dir := newTestServiceWithProxies(t, proxies)
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Broken Port", "agent": "opencode",
	})
	if code != http.StatusInternalServerError || errorCode(t, body) != "agent_proxy_error" {
		t.Fatalf("create with a failing Add = %d %s", code, body)
	}
	if !strings.Contains(string(body), "listen :9090: permission denied") {
		t.Errorf("error message %q does not carry the manager's honest failure", body)
	}
	if got := len(svc.reg.List()); got != 0 {
		t.Fatalf("failed Add left %d sandbox(es) registered", got)
	}
	if len(proxies.adds) != 1 {
		t.Fatalf("manager Add calls = %d, want 1", len(proxies.adds))
	}
	if len(proxies.removes) != 0 {
		t.Errorf("a failed Add released a listener it never bound: %v", proxies.trace())
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "projects")); err == nil && len(entries) != 0 {
		t.Errorf("failed Add left %d project folder(s) behind", len(entries))
	}

	// The slot and the name are free again: the retry binds and boots.
	proxies.addErr = nil
	code, body = doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Retry Box", "agent": "opencode",
	})
	if code != http.StatusOK {
		t.Fatalf("retry create = %d %s", code, body)
	}
	var resp struct {
		Sandbox sandbox.Sandbox `json:"sandbox"`
		Job     jobs.Snapshot   `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Sandbox.Slot != 0 || resp.Sandbox.Ports.AgentWeb != sandbox.PortsForSlot(0).AgentWeb {
		t.Errorf("retry took slot %d with AgentWeb %d, want the freed slot 0", resp.Sandbox.Slot, resp.Sandbox.Ports.AgentWeb)
	}
	if len(proxies.adds) != 2 || proxies.adds[1].ID != resp.Sandbox.ID {
		t.Errorf("retry Add calls = %v, want the retried sandbox", proxies.adds)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("retry job = %#v", snap)
	}
}

// TestCreateRollsBackWhenJobQueueFails pins the other half of the ordering:
// the listener is bound BEFORE the job is queued, so a create refused while
// the global (golden-rebuild) job holds the control plane must not leave a
// bound listener, a registry record, or a folder behind.
func TestCreateRollsBackWhenJobQueueFails(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, _, dir := newTestServiceWithProxies(t, proxies)
	release := make(chan struct{})
	global, err := svc.jobs.Start("build", "", func(*jobs.Job) error {
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(release)
		waitRouteJob(t, svc, global.ID)
	}()

	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes", map[string]any{
		"name": "Busy Window", "agent": "opencode",
	})
	if code != http.StatusConflict || errorCode(t, body) != "job_running" {
		t.Fatalf("create during the global job = %d %s", code, body)
	}
	if len(proxies.adds) != 1 {
		t.Fatalf("manager Add calls = %d, want 1 (the listener is bound before the queue)", len(proxies.adds))
	}
	if len(proxies.removes) != 1 || proxies.removes[0] != proxies.adds[0].ID {
		t.Errorf("refused create did not release the listener it bound: %v", proxies.trace())
	}
	if got := len(svc.reg.List()); got != 0 {
		t.Fatalf("refused create left %d sandbox(es) registered", got)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "projects")); err == nil && len(entries) != 0 {
		t.Errorf("refused create left %d project folder(s) behind", len(entries))
	}
}

// TestDeleteReleasesAgentProxyAfterDelete: the listener comes down only once
// the delete job has succeeded — after orchestrator.Delete unregistered the
// sandbox — and the trace proves the order.
func TestDeleteReleasesAgentProxyAfterDelete(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, _, _ := newTestServiceWithProxies(t, proxies)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxies.Add(sb); err != nil {
		t.Fatal(err)
	}
	inner := svc.deleteSandbox
	svc.deleteSandbox = func(target *sandbox.Sandbox, reg *sandbox.Registry, keep bool, p sandbox.Paths) error {
		proxies.record("delete")
		return inner(target, reg, keep, p)
	}
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/delete", map[string]any{"purge": true})
	if code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("delete job = %#v", snap)
	}
	want := joined([]string{"add:" + sb.ID, "delete", "remove:" + sb.ID})
	if got := joined(proxies.trace()); got != want {
		t.Errorf("delete trace = %q, want %q (the listener drops only after the delete lands)", got, want)
	}
}

// TestDeleteFailureKeepsAgentProxy: a delete that fails leaves the sandbox
// registered, so its listener must stay up for the retry.
func TestDeleteFailureKeepsAgentProxy(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, _, _ := newTestServiceWithProxies(t, proxies)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxies.Add(sb); err != nil {
		t.Fatal(err)
	}
	svc.deleteSandbox = func(*sandbox.Sandbox, *sandbox.Registry, bool, sandbox.Paths) error {
		proxies.record("delete")
		return errors.New("delete instance directory: busy")
	}
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/delete", map[string]any{"purge": true})
	if code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusError {
		t.Fatalf("delete job = %#v, want error", snap)
	}
	if len(proxies.removes) != 0 {
		t.Errorf("failed delete released the listener: %v", proxies.trace())
	}
}

// TestStopResetRestartKeepAgentProxy: the listener deliberately OUTLIVES the
// VM. Every orchestrator.StopAll path (stop, reset, restart, and the rebuild/
// backup/restore temporary boots that reuse them) leaves the gate standing;
// only delete removes it.
func TestStopResetRestartKeepAgentProxy(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, _, _ := newTestServiceWithProxies(t, proxies)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxies.Add(sb); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"stop", "restart", "reset"} {
		code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/"+verb, nil)
		if code != http.StatusOK {
			t.Fatalf("POST %s = %d %s", verb, code, body)
		}
		var resp struct {
			Job jobs.Snapshot `json:"job"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatal(err)
		}
		if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
			t.Fatalf("%s job = %#v", verb, snap)
		}
	}
	if len(proxies.removes) != 0 {
		t.Errorf("stop/reset/restart released the listener: %v", proxies.trace())
	}
	if len(proxies.adds) != 1 {
		t.Errorf("stop/reset/restart re-bound the listener: %v", proxies.trace())
	}
}

// ------------------- agent-switch listener rebuild (Task 5.4) ------------------
//
// agentproxy.Manager.Add captures the sandbox's agent AT BIND TIME, so a
// settings PATCH that really switches the agent must rebuild the listener
// (Remove then Add) through the same seam create/delete use — otherwise
// AgentWeb keeps serving the OLD agent's handler until the daemon restarts.
// An unchanged-agent PATCH must never churn the listener, and a failed
// rebuild must fail closed honestly (the stale listener stays released).

// seedSwitchSandbox seeds one opencode sandbox whose create-phase listener is
// already bound through the proxy seam, and returns the registry record.
func seedSwitchSandbox(t *testing.T, svc *sandboxService, proxies *fakeAgentProxy) *sandbox.Sandbox {
	t.Helper()
	sb, err := svc.reg.Create("switcher", "", sandbox.Settings{Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxies.Add(sb); err != nil { // the create-phase bind
		t.Fatal(err)
	}
	return sb
}

// TestPatchSettingsAgentSwitchRebuildsAgentProxy pins the stopped-path
// contract: a PATCH whose agent actually differs from the stored agent
// rebuilds the listener — Remove then Add, with the updated settings — while
// an unchanged-agent PATCH never touches it.
func TestPatchSettingsAgentSwitchRebuildsAgentProxy(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, _, _ := newTestServiceWithProxies(t, proxies)
	sb := seedSwitchSandbox(t, svc, proxies)

	// Stopped sandbox: the PATCH persists without a job, so the rebuild must
	// land synchronously before the success response.
	code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusOK {
		t.Fatalf("PATCH agent switch = %d; %s", code, body)
	}
	var resp struct {
		Restart bool `json:"restart"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Restart {
		t.Fatalf("stopped PATCH response = %s (%v)", body, err)
	}
	want := joined([]string{"add:" + sb.ID, "remove:" + sb.ID, "add:" + sb.ID})
	if got := joined(proxies.trace()); got != want {
		t.Fatalf("listener trace = %q, want %q (a real agent switch must rebuild the listener)", got, want)
	}
	if len(proxies.adds) != 2 {
		t.Fatalf("Add calls = %d, want 2 (the create bind + the rebuild)", len(proxies.adds))
	}
	if added := proxies.adds[1]; added.Settings.Agent != "hermes" {
		t.Errorf("rebuilt listener received agent %q, want hermes", added.Settings.Agent)
	}
	if first := proxies.adds[0]; first.Settings.Agent != "opencode" {
		t.Errorf("create-phase record mutated to %q — the pins must observe distinct snapshots", first.Settings.Agent)
	}
	if got, err := svc.reg.Get(sb.ID); err != nil || got.Settings.Agent != "hermes" {
		t.Fatalf("persisted settings = %#v, err %v", got, err)
	}

	// An unchanged-agent PATCH must NOT churn the listener.
	before := joined(proxies.trace())
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusOK {
		t.Fatalf("unchanged-agent PATCH = %d; %s", code, body)
	}
	if got := joined(proxies.trace()); got != before {
		t.Errorf("unchanged-agent PATCH churned the listener: %q -> %q", before, got)
	}
}

// TestPatchSettingsAgentSwitchAddFailureStoppedPathFailsClosed: when the
// rebuilt listener cannot bind, the stopped-path PATCH answers an honest 500
// agent_proxy_error carrying the manager's message. The stale listener is
// already released (no wrong-agent handler keeps serving), and the next
// daemon-start Sync rebinds — the settings change itself stays persisted.
func TestPatchSettingsAgentSwitchAddFailureStoppedPathFailsClosed(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, _, _ := newTestServiceWithProxies(t, proxies)
	sb := seedSwitchSandbox(t, svc, proxies)

	proxies.addErr = errors.New("listen :9090: permission denied")
	code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusInternalServerError || errorCode(t, body) != "agent_proxy_error" {
		t.Fatalf("switch with a failing Add = %d %s", code, body)
	}
	if !strings.Contains(string(body), "listen :9090: permission denied") {
		t.Errorf("error message %q does not carry the manager's honest failure", body)
	}
	// The stale listener is gone: Remove ran before the failed Add. (The fake
	// records the Add attempt before returning its error, so the trace ends
	// with the failed rebind; the real manager binds nothing on failure.)
	want := joined([]string{"add:" + sb.ID, "remove:" + sb.ID, "add:" + sb.ID})
	if got := joined(proxies.trace()); got != want {
		t.Errorf("listener trace = %q, want %q (the old listener must be released even when the rebuild fails)", got, want)
	}
	if len(proxies.removes) != 1 || proxies.removes[0] != sb.ID {
		t.Errorf("removes = %v, want exactly the one released listener", proxies.removes)
	}
	if got, err := svc.reg.Get(sb.ID); err != nil || got.Settings.Agent != "hermes" {
		t.Errorf("the accepted agent change should stay persisted for the next Sync: %#v, err %v", got, err)
	}
}

// TestPatchSettingsAgentSwitchRebuildsInsideRestartJob pins the running-path
// contract: the rebuild happens INSIDE the queued restart job — after the
// settings are persisted and BEFORE the VM bounce — so the listener receives
// the new settings and the swap is serialized with the restart. An
// unchanged-agent PATCH on a live box still bounces but never churns.
func TestPatchSettingsAgentSwitchRebuildsInsideRestartJob(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, ops, dir := newTestServiceWithProxies(t, proxies)
	sb := seedSwitchSandbox(t, svc, proxies)
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true
	// Trace the VM boot too: the rebuild must land before the bounce.
	innerRun := svc.run
	svc.run = func(target *sandbox.Sandbox, st orchestrator.RunState) error {
		proxies.record("run")
		return innerRun(target, st)
	}

	code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusOK {
		t.Fatalf("PATCH agent switch = %d; %s", code, body)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.ID == "" {
		t.Fatalf("running PATCH response = %s", body)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restart job = %#v", snap)
	}
	want := joined([]string{"add:" + sb.ID, "remove:" + sb.ID, "add:" + sb.ID, "run"})
	if got := joined(proxies.trace()); got != want {
		t.Fatalf("listener+boot trace = %q, want %q (rebuild inside the job, before the bounce)", got, want)
	}
	if added := proxies.adds[1]; added.Settings.Agent != "hermes" {
		t.Errorf("rebuilt listener received agent %q, want hermes", added.Settings.Agent)
	}

	// An unchanged-agent PATCH on a live box still bounces (existing agent
	// semantics: any agent write rides the bounce ladder) but must not churn
	// the listener.
	before := joined(proxies.trace())
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusOK {
		t.Fatalf("unchanged-agent PATCH = %d; %s", code, body)
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.ID == "" {
		t.Fatalf("unchanged-agent PATCH on a live box should still bounce: %s", body)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("unchanged-agent restart job = %#v", snap)
	}
	if got := joined(proxies.trace()); got != before+",run" {
		t.Errorf("unchanged-agent PATCH churned the listener: %q -> %q (want only the boot trace)", before, got)
	}
}

// TestPatchSettingsAgentSwitchJobFailureSurfaces: when the rebuild's Add
// fails inside the running-path restart job, the job fails honestly with the
// manager's message, the stale listener stays released, and the VM is NOT
// bounced (the boot never runs).
func TestPatchSettingsAgentSwitchJobFailureSurfaces(t *testing.T) {
	proxies := &fakeAgentProxy{}
	svc, h, ops, dir := newTestServiceWithProxies(t, proxies)
	sb := seedSwitchSandbox(t, svc, proxies)
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true
	proxies.addErr = errors.New("listen :9090: permission denied")

	code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"agent": "hermes"})
	if code != http.StatusOK {
		t.Fatalf("PATCH = %d; %s (the job is queued; its failure surfaces in the job)", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitRouteJob(t, svc, resp.Job.ID)
	if snap.Status != jobs.StatusError {
		t.Fatalf("restart job = %#v, want error", snap)
	}
	if !strings.Contains(snap.Error, "listen :9090: permission denied") {
		t.Errorf("job error %q does not carry the manager's honest failure", snap.Error)
	}
	if len(proxies.removes) != 1 || proxies.removes[0] != sb.ID {
		t.Errorf("failed rebuild did not release the old listener: %v", proxies.trace())
	}
	if len(proxies.adds) != 2 {
		t.Errorf("Add calls = %d, want 2 (the original bind + the failed rebuild)", len(proxies.adds))
	}
	if ops.runs != 0 {
		t.Errorf("failed rebuild still booted the VM (runs=%d)", ops.runs)
	}
}

// TestPatchNetworkModeWithoutDomainsPreservesWhitelist pins the server half
// of the final-confirmation M1 fix: the Internet-access modal promises
// "Nothing is deleted when the internet option changes." and now OMITS the
// domains field when the operator switches away from "Only these sites".
// patchSettings skips a nil Domains pointer, so the stored whitelist stays
// intact and returning to sites later shows the same list; an explicit
// domains list still replaces it.
func TestPatchNetworkModeWithoutDomainsPreservesWhitelist(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, err := svc.reg.Create("demo", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000, Memory: "4G",
		NetworkMode: "sites", Domains: []string{"github.com", "example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Stopped box: networkMode flips persist without a restart job.
	code, body := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"networkMode": "all"})
	if code != http.StatusOK {
		t.Fatalf("PATCH networkMode=all = %d; %s", code, body)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.NetworkMode != "all" {
		t.Fatalf("networkMode = %q, want all", got.Settings.NetworkMode)
	}
	if len(got.Settings.Domains) != 2 || got.Settings.Domains[0] != "github.com" || got.Settings.Domains[1] != "example.com" {
		t.Fatalf("domains after switching away from sites = %#v, want the stored whitelist untouched (M1)", got.Settings.Domains)
	}
	// Switching back to sites without domains keeps the list too.
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"networkMode": "sites"})
	if code != http.StatusOK {
		t.Fatalf("PATCH networkMode=sites = %d; %s", code, body)
	}
	got, _ = svc.reg.Get(sb.ID)
	if len(got.Settings.Domains) != 2 {
		t.Fatalf("domains after returning to sites = %#v, want the stored whitelist untouched (M1)", got.Settings.Domains)
	}
	// An explicit domains list (the modal's sites-mode Save) still replaces it.
	code, body = doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings", map[string]any{"networkMode": "sites", "domains": []string{"go.dev"}})
	if code != http.StatusOK {
		t.Fatalf("PATCH explicit domains = %d; %s", code, body)
	}
	got, _ = svc.reg.Get(sb.ID)
	if len(got.Settings.Domains) != 1 || got.Settings.Domains[0] != "go.dev" {
		t.Fatalf("domains after explicit sites save = %#v, want [go.dev]", got.Settings.Domains)
	}
}
