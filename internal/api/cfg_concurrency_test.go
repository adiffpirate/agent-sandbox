package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
)

// TestConcurrentConfigAccessUnderFirstRun is the race-detector regression
// for the window the first-run exemption opened: the middleware gate read
// (Auth.firstRun), the state DTO's PassHash/PanelPort read and saveModel's
// read-modify-write (+cfg.Save marshaling the whole struct) all touch the
// live *config.ServerConfig while the passphrase bootstrap writes it. Run
// with: go test -race ./internal/api. Pre-fix the detector flags
// firstRun's read against SetPassphrase's write, and saveModel's write
// against both. Every live read and write of the shared config inside this
// package must sit on the same leaf mutex (cfgMu).
func TestConcurrentConfigAccessUnderFirstRun(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	sessions := NewSessions(stateDir)
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir, Sessions: sessions, Auth: NewAuth(sessions, cfg)})

	// Phase A, window open: three bootstrap writes. Each KDF leaves PassHash
	// empty for hundreds of milliseconds while the anonymous model POST loop
	// hammers the gate read AND (while still exempt) saveModel's write.
	writes := make(chan struct{})
	go func() {
		defer close(writes)
		for i := 0; i < 3; i++ {
			if err := SetPassphrase(cfg, stateDir, fmt.Sprintf("household-%d", i)); err != nil {
				t.Errorf("SetPassphrase %d: %v", i, err)
			}
		}
	}()
	for i := 0; i < 400; i++ {
		serverRequest(t, h, http.MethodPost, "/api/server/model",
			map[string]any{"host": "127.0.0.1", "port": 18000 + i%64, "key": ""})
	}
	<-writes

	// Sign in with the final passphrase.
	login := serverRequest(t, h, http.MethodPost, "/api/session",
		map[string]any{"passphrase": "household-2"})
	responseCode(t, login, http.StatusOK)
	cookie := sessionCookie(t, login)

	// Phase B, window shut: more bootstrap-style writes (what Task 7's
	// Change-passphrase flow will do behind a session) while authenticated
	// readers hammer GET /api/state (state.go's PassHash/PanelPort read) and
	// POST /api/server/model (gate read + saveModel's write).
	moreWrites := make(chan struct{})
	go func() {
		defer close(moreWrites)
		for i := 0; i < 3; i++ {
			if err := SetPassphrase(cfg, stateDir, fmt.Sprintf("rotated-%d", i)); err != nil {
				t.Errorf("SetPassphrase rotate %d: %v", i, err)
			}
		}
	}()
	for i := 0; i < 200; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		req.AddCookie(cookie)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("authenticated state = %d: %s", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/server/model",
			strings.NewReader(`{"host":"127.0.0.1","port":18100,"key":""}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "fetch")
		req.AddCookie(cookie)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("authenticated model save = %d: %s", rec.Code, rec.Body.String())
		}
	}
	<-moreWrites
}

// TestSaveModelSelfRefusalWithoutSession pins the route's own TOCTOU
// backstop, independent of the middleware: once a passphrase exists an
// anonymous model write is refused even with the auth middleware absent
// (mirrors setPassphrase's self-refusal — the exempt-then-bootstrapped
// interleaving must not land a write). A live session still writes, which
// is the "The model" change path Task 7 needs.
func TestSaveModelSelfRefusalWithoutSession(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{PanelPort: 7678}
	sessions := NewSessions(stateDir)
	// Deliberately NO Auth middleware: the refusal must come from the route.
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir, Sessions: sessions})
	if err := SetPassphrase(cfg, stateDir, "household"); err != nil {
		t.Fatal(err)
	}

	rec := serverRequest(t, h, http.MethodPost, "/api/server/model",
		map[string]any{"host": "127.0.0.1", "port": 18000, "key": ""})
	responseCode(t, rec, http.StatusUnauthorized)
	if got := responseError(t, rec).Code; got != "sign_in_required" {
		t.Errorf("code = %q, want sign_in_required", got)
	}
	if cfg.ModelPort == 18000 {
		t.Fatalf("refused write still touched cfg: %+v", cfg)
	}

	login := serverRequest(t, h, http.MethodPost, "/api/session",
		map[string]any{"passphrase": "household"})
	responseCode(t, login, http.StatusOK)
	req := httptest.NewRequest(http.MethodPost, "/api/server/model",
		strings.NewReader(`{"host":"127.0.0.1","port":18000,"key":""}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "fetch")
	req.AddCookie(sessionCookie(t, login))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusOK)
	if cfg.ModelHost != "127.0.0.1" || cfg.ModelPort != 18000 {
		t.Errorf("session write did not persist: %+v", cfg)
	}
}
