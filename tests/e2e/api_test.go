package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAPIBasics proves the live daemon's first-run bootstrap, auth boundary,
// CSRF check and input validation before any VM is touched.
func TestAPIBasics(t *testing.T) {
	code, body := request(context.Background(), anonClient, http.MethodGet, "/api/health", nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("health = %d: %s", code, body)
	}

	code, body = request(context.Background(), anonClient, http.MethodGet, "/api/state", nil)
	if code != http.StatusUnauthorized || !strings.Contains(string(body), "sign_in_required") {
		t.Fatalf("anonymous state = %d: %s", code, body)
	}

	// A forged cookie is no better than no cookie.
	forged := newClient(false)
	forgedReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/state", nil)
	forgedReq.AddCookie(&http.Cookie{Name: "as_session", Value: "not-a-real-token"})
	resp, err := forged.Do(forgedReq)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged cookie state = %d: %s", resp.StatusCode, raw)
	}

	st := fetchState(t)
	if st.FirstRun {
		t.Fatal("firstRun is still true after bootstrap")
	}
	if st.Server.PanelPort != panelPort {
		t.Errorf("panel port = %d, want %d", st.Server.PanelPort, panelPort)
	}
	if st.Server.MemAvailableMB < 5900 || st.Server.MemAvailableMB > 6100 {
		t.Errorf("memAvailableMB = %d, want the harness fixture ~6000", st.Server.MemAvailableMB)
	}

	// Mutations require the CSRF header even for an authenticated client.
	noCSRF, _ := http.NewRequest(http.MethodPost, baseURL+"/api/sandboxes",
		strings.NewReader(`{"name":"No CSRF"}`))
	noCSRF.Header.Set("Content-Type", "application/json")
	noCSRFResp, err := authClient.Do(noCSRF)
	if err != nil {
		t.Fatal(err)
	}
	noCSRFBody, _ := io.ReadAll(noCSRFResp.Body)
	noCSRFResp.Body.Close()
	if noCSRFResp.StatusCode != http.StatusForbidden ||
		!strings.Contains(string(noCSRFBody), "bad_request_origin") {
		t.Fatalf("mutation without CSRF header = %d: %s", noCSRFResp.StatusCode, noCSRFBody)
	}

	code, body = request(context.Background(), authClient, http.MethodPost, "/api/sandboxes",
		map[string]any{"name": "bad/name!", "agent": "opencode"})
	if code != http.StatusBadRequest || !strings.Contains(string(body), "bad_name") {
		t.Fatalf("bad name = %d: %s", code, body)
	}

	code, body = request(context.Background(), anonClient, http.MethodPost,
		"/api/server/passphrase", map[string]any{"passphrase": "another"})
	if code != http.StatusForbidden || !strings.Contains(string(body), "already set") {
		t.Fatalf("second passphrase = %d: %s", code, body)
	}

	// The configured stub LLM must be reachable through /api/server/model/list.
	code, body = request(context.Background(), authClient, http.MethodGet,
		"/api/server/model/list", nil)
	var models struct {
		Models []string `json:"models"`
		Manual bool     `json:"manual"`
	}
	decodeOK(t, code, body, &models)
	if models.Manual || len(models.Models) == 0 || models.Models[0] != "stub-model" {
		t.Fatalf("model list = %s, want stub-model", body)
	}

	assertNoStrayProcesses(t)
}

// TestPortsStableAcrossTwoSandboxes checks registry-assigned port families:
// slot 0 and slot 1 never overlap, and a restart preserves a sandbox's ports.
func TestPortsStableAcrossTwoSandboxes(t *testing.T) {
	a, aJob := createSandboxWithJob(t, sandboxOptions{Name: "Ports A", Agent: "hermes"})
	waitJob(t, aJob.ID, vmJobTimeout)
	b, _ := createSandboxWithJob(t, sandboxOptions{Name: "Ports B", Agent: "opencode"})

	fields := []struct {
		name string
		get  func(portFamily) int
	}{
		{"ssh", func(p portFamily) int { return p.SSH }},
		{"llm", func(p portFamily) int { return p.LLMProxy }},
		{"agentWeb", func(p portFamily) int { return p.AgentWeb }},
		{"agentVM", func(p portFamily) int { return p.AgentVM }},
		{"registry", func(p portFamily) int { return p.Registry }},
		{"hostProxy", func(p portFamily) int { return p.HostProxy }},
	}
	for _, f := range fields {
		if f.get(a.Ports) == f.get(b.Ports) {
			t.Errorf("%s port collision: %d", f.name, f.get(a.Ports))
		}
	}

	before := a.Ports
	j := postJob(t, "/api/sandboxes/"+a.ID+"/restart", nil)
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status == "error" &&
		!strings.Contains(done.Error, "Build the system image first.") {
		t.Fatalf("restart A = %+v", done)
	}
	// /api/state is a display DTO without the port family; read the registry
	// the daemon persists on disk to prove slot fields survive the bounce.
	rawRegistry, err := os.ReadFile(filepath.Join(stateDir, "sandboxes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var registry map[string]liveSandbox
	if err := json.Unmarshal(rawRegistry, &registry); err != nil {
		t.Fatal(err)
	}
	after, ok := registry[a.ID]
	if !ok {
		t.Fatalf("sandbox A vanished from the registry: %s", rawRegistry)
	}
	got, _ := json.Marshal(after.Ports)
	want, _ := json.Marshal(before)
	if string(got) != string(want) {
		t.Fatalf("ports changed across restart: %s -> %s", want, got)
	}
}
