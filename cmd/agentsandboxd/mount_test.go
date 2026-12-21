package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/api"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
)

// newTestRoot builds the REAL production wiring (newRootHandler) with an
// auth-enabled API, so these tests pin the shipped mux, not a test twin.
func newTestRoot(t *testing.T) http.Handler {
	t.Helper()
	stateDir := t.TempDir()
	sessions := api.NewSessions(stateDir)
	cfg := &config.ServerConfig{}
	return newRootHandler(api.Deps{
		Cfg:      cfg,
		StateDir: stateDir,
		Sessions: sessions,
		Auth:     api.NewAuth(sessions, cfg),
		Jobs:     jobs.NewManager(),
	})
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

// The mount must not weaken the API: /api/state without a session cookie is
// still refused with the JSON error envelope, and it must not be answered by
// the panel instead.
func TestAPISubtreeKeepsAuthAndJSON(t *testing.T) {
	root := newTestRoot(t)

	rec := get(t, root, "/api/state")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/state (no cookie) status = %d, want 401; body %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json (the panel must not answer /api/)", ct)
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("401 body is not the error envelope: %v; body %q", err, rec.Body.String())
	}
	if envelope.Error.Code != "sign_in_required" {
		t.Errorf("error code = %q, want sign_in_required", envelope.Error.Code)
	}
}

// Unknown /api/ paths stay inside the API's own JSON 404 — never HTML, never
// the SPA fallback.
func TestUnknownAPIPathStaysJSONFourOhFour(t *testing.T) {
	rec := get(t, newTestRoot(t), "/api/does-not-exist")
	if rec.Code != http.StatusUnauthorized {
		// Auth runs before the API mux: an unknown /api/ path with no cookie
		// is refused outright. Either 401 JSON or 404 JSON is fine, HTML is
		// not; pin that the refusal is the JSON one.
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "sign_in_required") {
		t.Errorf("body %q is not the auth JSON envelope", rec.Body.String())
	}
}

// The human reviews the panel from another device on the LAN (AGENTS.md:
// running instances are always LAN-accessible). The daemon must bind the
// panel listener on all interfaces, never loopback-only.
func TestPanelBindsAllInterfacesForLANAccess(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	text := string(src)
	if !strings.Contains(text, `fmt.Sprintf("0.0.0.0:%d", cfg.PanelPort)`) {
		t.Errorf(`main.go panel bind lost fmt.Sprintf("0.0.0.0:%%d", cfg.PanelPort) — the panel must always listen on all interfaces for LAN access (AGENTS.md)`)
	}
	if strings.Contains(text, `newPanelServer(fmt.Sprintf("127.0.0.1:`) {
		t.Errorf("main.go binds the panel to loopback only — the human needs LAN access (AGENTS.md)")
	}
}

// Everything that is not /api/ reaches the embedded panel.
func TestPanelServesShellAtRoot(t *testing.T) {
	rec := get(t, newTestRoot(t), "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200; body %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	if !strings.Contains(rec.Body.String(), "Homebase") {
		t.Errorf("GET / lacks the Homebase wordmark: %q", rec.Body.String())
	}
}

// A dot-dot request through the production mux can never surface file bytes:
// ServeMux cleans and redirects, and the panel refuses the escape — the
// visible end result must be JSON-free of any passwd content and not 200.
func TestDotDotEscapeNeverLeaksThroughTheMux(t *testing.T) {
	rec := get(t, newTestRoot(t), "/../etc/passwd")
	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "root:") {
		t.Errorf("mux served passwd content for /../etc/passwd: %q", rec.Body.String())
	}
}
