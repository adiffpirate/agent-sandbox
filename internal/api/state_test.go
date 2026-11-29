package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// startHaproxy writes a helper script whose name makes /proc/<pid>/cmdline
// contain the "haproxy" fragment, and returns its pid.
func startHaproxy(t *testing.T, dir string) int {
	t.Helper()
	script := filepath.Join(dir, "haproxy")
	// The loop keeps the shell alive with the script name in its cmdline;
	// dash would exec-optimize a trailing `sleep` and lose the name.
	if err := os.WriteFile(script, []byte("#!/bin/sh\nwhile :; do sleep 1; done\n"), 0700); err != nil {
		t.Fatalf("write helper script %q: %v", script, err)
	}
	cmd := exec.Command(script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper script %q: %v", script, err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	})
	// Wait for exec to populate /proc/<pid>/cmdline; it is briefly empty.
	for i := 0; i < 200; i++ {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cmdline")
		if err == nil && len(data) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cmd.Process.Pid
}

func writeStatePidfile(t *testing.T, path string, pid int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0600); err != nil {
		t.Fatalf("write pidfile %q: %v", path, err)
	}
}

func getState(t *testing.T, h http.Handler) (int, []byte, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("response is not JSON: %v; body %q", err, rec.Body.String())
	}
	return rec.Code, rec.Body.Bytes(), decoded
}

func mapAt(t *testing.T, root map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := root[key].(map[string]any)
	if !ok {
		t.Fatalf("%s is not an object: %#v", key, root[key])
	}
	return v
}

func TestAPIStateShape(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatalf("Open registry: %v", err)
	}
	sb, err := reg.Create("demo", "", sandbox.Settings{Agent: "opencode", Memory: "8G"})
	if err != nil {
		t.Fatalf("Create sandbox: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	paths := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(paths.Dir, 0700); err != nil {
		t.Fatalf("create instance dir: %v", err)
	}
	writeStatePidfile(t, paths.HAProxyPID, startHaproxy(t, t.TempDir()))

	cfg := &config.ServerConfig{PanelPort: 7678}
	h := NewHandler(Deps{Cfg: cfg, Reg: reg, StateDir: stateDir})

	code, body, root := getState(t, h)
	if code != http.StatusOK {
		t.Fatalf("GET /api/state status = %d, want 200; body %q", code, body)
	}
	items, ok := root["sandboxes"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("sandboxes = %#v, want one entry", root["sandboxes"])
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("sandboxes[0] = %#v, want an object", items[0])
	}
	if item["id"] != sb.ID || item["name"] != "demo" {
		t.Errorf("sandbox identity = %v/%v, want %s/demo", item["id"], item["name"], sb.ID)
	}
	if item["status"] != "on" {
		t.Errorf("sandbox status = %v, want on", item["status"])
	}
	if item["agent"] != "opencode" || item["memory"] != "8G" {
		t.Errorf("agent/memory = %v/%v, want opencode/8G", item["agent"], item["memory"])
	}
	if port, ok := item["agentWebPort"].(float64); !ok || int(port) != sb.Ports.AgentWeb {
		t.Errorf("agentWebPort = %v, want %d", item["agentWebPort"], sb.Ports.AgentWeb)
	}

	golden := mapAt(t, root, "golden")
	if golden["present"] != false {
		t.Errorf("golden.present = %v, want false", golden["present"])
	}
	if _, exists := golden["stamp"]; exists {
		t.Errorf("golden.stamp should be absent when no stamp exists: %q", body)
	}

	server := mapAt(t, root, "server")
	if server["hostname"] == "" || server["hostname"] == nil {
		t.Errorf("server.hostname is empty: %q", body)
	}
	if _, ok := server["memAvailableMB"].(float64); !ok {
		t.Errorf("server.memAvailableMB is not a number: %q", body)
	}
	if port, ok := server["panelPort"].(float64); !ok || int(port) != cfg.PanelPort {
		t.Errorf("server.panelPort = %v, want %d", server["panelPort"], cfg.PanelPort)
	}
}

func TestStateHidesSecrets(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatalf("Open registry: %v", err)
	}
	sb, err := reg.Create("demo", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatalf("Create sandbox: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })

	paths := sandbox.PathsFor(stateDir, sb.ID)
	if err := sandbox.WriteEnv(paths.EnvFile, &sandbox.Env{
		LLMAPIKey:        "SUPERSECRETAPIKEY",
		OpenCodePassword: "SUPERSECRETPASSWORD",
		HermesPassword:   "ANOTHERSECRETPASSWORD",
	}); err != nil {
		t.Fatalf("WriteEnv: %v", err)
	}
	cfg := &config.ServerConfig{
		PanelPort:      7678,
		ModelKey:       "SUPERSECRETAPIKEY",
		PassHash:       "SUPERSECRETPASSWORDHASH",
		OpenCodePin:    "SUPERSECRETPIN",
		HermesPin:      "SUPERSECRETPIN",
		HermesWebuiPin: "SUPERSECRETPIN",
	}

	h := NewHandler(Deps{Cfg: cfg, Reg: reg, StateDir: stateDir})
	code, body, _ := getState(t, h)
	if code != http.StatusOK {
		t.Fatalf("GET /api/state status = %d, want 200; body %q", code, body)
	}
	lower := strings.ToLower(string(body))
	for _, needle := range []string{"password", "key", "supersecret"} {
		if strings.Contains(lower, needle) {
			t.Errorf("GET /api/state leaked %q: %s", needle, body)
		}
	}
}

// GET /api/state carries the live job list so the dashboard can show running
// actions on load without opening an SSE stream first. The entry shape is a
// trimmed jobs.Snapshot: full steps and log tails stay on /api/jobs/{id}.
func TestStateCarriesActiveJobs(t *testing.T) {
	stateDir := t.TempDir()
	mgr := jobs.NewManager()
	h := NewHandler(Deps{Cfg: &config.ServerConfig{PanelPort: 7678}, StateDir: stateDir, Jobs: mgr})

	_, _, root := getState(t, h)
	jobsList, ok := root["jobs"].([]any)
	if !ok {
		t.Fatalf("jobs = %#v, want an array (empty when nothing runs)", root["jobs"])
	}
	if len(jobsList) != 0 {
		t.Fatalf("jobs = %v, want empty", jobsList)
	}

	release := make(chan struct{})
	job, err := mgr.Start("start", "sb-demo", func(*jobs.Job) error {
		<-release
		return nil
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	code, body, root := getState(t, h)
	if code != http.StatusOK {
		t.Fatalf("GET /api/state status = %d, want 200; body %q", code, body)
	}
	jobsList, ok = root["jobs"].([]any)
	if !ok || len(jobsList) != 1 {
		t.Fatalf("jobs = %#v, want exactly one running entry", root["jobs"])
	}
	entry, ok := jobsList[0].(map[string]any)
	if !ok {
		t.Fatalf("jobs[0] = %#v, want an object", jobsList[0])
	}
	if entry["id"] != job.ID || entry["kind"] != "start" || entry["sandboxId"] != "sb-demo" {
		t.Errorf("jobs[0] identity = %v/%v/%v, want %s/start/sb-demo",
			entry["id"], entry["kind"], entry["sandboxId"], job.ID)
	}
	if entry["status"] != jobs.StatusRunning {
		t.Errorf("jobs[0].status = %v, want %s", entry["status"], jobs.StatusRunning)
	}

	close(release)
	for i := 0; i < 200 && mgr.Len() > 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	_, body, root = getState(t, h)
	jobsList, ok = root["jobs"].([]any)
	if !ok {
		t.Fatalf("jobs key vanished after the job finished: %q", body)
	}
	if len(jobsList) != 0 {
		t.Errorf("jobs = %v after completion, want empty", jobsList)
	}
}

func TestWriteErrorShape(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, http.StatusForbidden, "sign_in_required", "Sign in first")
	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("WriteError emitted non-JSON: %v", err)
	}
	errObj := mapAt(t, got, "error")
	if errObj["code"] != "sign_in_required" || errObj["message"] != "Sign in first" {
		t.Errorf("error body = %#v", errObj)
	}
}
