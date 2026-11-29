package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// TestSandboxDetailView pins GET /api/sandboxes/{id}: the full non-secret
// view — id, name, live status, agent, the complete sandbox.Settings (reusing
// its exact JSON tag style: context_size, network_mode, workdir_ro) and the
// published agent web port. Folder, host paths and every .env value are never
// in the body; the agent password is served only by the explicit
// GET /api/sandboxes/{id}/password reveal route.
func TestSandboxDetailView(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	settings := sandbox.Settings{
		Agent: "hermes", Model: "llama", ContextSize: 124000, Memory: "8G",
		NetworkMode: "sites", Domains: []string{"example.com"}, WorkdirRO: true,
		Addons: map[string]sandbox.Addon{"docker": {Enabled: true, Images: []string{"alpine:3.19"}}},
	}
	sb, err := svc.reg.Create("Detail Demo", "", settings)
	if err != nil {
		t.Fatal(err)
	}
	sb.Folder = filepath.Join(dir, "projects", sb.ID)
	if err := svc.reg.Update(sb); err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(dir, sb.ID)
	if err := sandbox.WriteEnv(p.EnvFile, &sandbox.Env{
		LLMAPIKey: "key-marker-5150", OpenCodePassword: "pw-marker-1234", HermesPassword: "hm-marker-9999",
	}); err != nil {
		t.Fatal(err)
	}

	// Live instance: status rides the same liveness probe the routes use.
	ops.runningDirs[p.Dir] = true
	code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID, nil)
	if code != http.StatusOK {
		t.Fatalf("GET detail = %d; %s", code, body)
	}
	var view struct {
		ID           string           `json:"id"`
		Name         string           `json:"name"`
		Status       string           `json:"status"`
		Agent        string           `json:"agent"`
		AgentWebPort int              `json:"agentWebPort"`
		Settings     sandbox.Settings `json:"settings"`
	}
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("detail body %q is not JSON: %v", body, err)
	}
	if view.ID != sb.ID || view.Name != "Detail Demo" || view.Status != "on" || view.Agent != "hermes" {
		t.Errorf("header fields = %+v", view)
	}
	if view.AgentWebPort != sb.Ports.AgentWeb {
		t.Errorf("agentWebPort = %d, want %d", view.AgentWebPort, sb.Ports.AgentWeb)
	}
	if view.Settings.Agent != "hermes" || view.Settings.Model != "llama" ||
		view.Settings.ContextSize != 124000 || view.Settings.Memory != "8G" ||
		view.Settings.NetworkMode != "sites" || !view.Settings.WorkdirRO ||
		len(view.Settings.Domains) != 1 || view.Settings.Domains[0] != "example.com" {
		t.Errorf("settings = %+v", view.Settings)
	}
	addon := view.Settings.Addons["docker"]
	if !addon.Enabled || len(addon.Images) != 1 || addon.Images[0] != "alpine:3.19" {
		t.Errorf("docker addon = %+v", addon)
	}

	// The wire shape reuses sandbox.Settings' exact tag style.
	raw := string(body)
	for _, key := range []string{`"context_size"`, `"network_mode"`, `"workdir_ro"`, `"domains"`, `"addons"`} {
		if !strings.Contains(raw, key) {
			t.Errorf("detail body %s missing %s", raw, key)
		}
	}
	// Secrets and host paths never enter the view.
	for _, bad := range []string{"key-marker-5150", "pw-marker-1234", "hm-marker-9999", sb.Folder, dir, `"folder"`, `"ports"`} {
		if strings.Contains(raw, bad) {
			t.Errorf("detail view leaks %q in %s", bad, raw)
		}
	}

	// Stopped instance: hollow status.
	ops.runningDirs[p.Dir] = false
	code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID, nil)
	if code != http.StatusOK {
		t.Fatalf("GET detail (stopped) = %d; %s", code, body)
	}
	if !strings.Contains(string(body), `"status":"off"`) {
		t.Errorf("stopped detail body = %s", body)
	}

	// Unknown id: the registry 404 every other sandbox route already gives.
	if code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/nope-abc123", nil); code != http.StatusNotFound || errorCode(t, body) != "not_found" {
		t.Errorf("unknown id: code=%d body=%s", code, body)
	}
}
