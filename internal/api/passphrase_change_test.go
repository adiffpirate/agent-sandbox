package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
)

// changePassphraseRequest POSTs one change-passphrase body with the given
// session cookie (nil cookie = unauthenticated) and returns the recorder.
func changePassphraseRequest(t *testing.T, h http.Handler, cookie *http.Cookie, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/server/change-passphrase", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "fetch")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getStateCode(t *testing.T, h http.Handler, cookie *http.Cookie) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// TestChangePassphraseRoundTrip pins the authenticated passphrase change the
// This-server page's "Household passphrase / Change" card needs: the current
// passphrase is verified before anything is written, the new one is what
// signs in afterwards, the caller's own session survives, and every other
// browser's session dies with the old passphrase.
func TestChangePassphraseRoundTrip(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	if err := SetPassphrase(cfg, stateDir, "old passphrase"); err != nil {
		t.Fatalf("SetPassphrase: %v", err)
	}
	sessions := NewSessions(stateDir)
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir, Sessions: sessions, Auth: NewAuth(sessions, cfg)})

	// The route is authenticated: the first-run bootstrap exemption does not
	// reach it, so there is no unauthenticated way to change a passphrase.
	anon := changePassphraseRequest(t, h, nil, map[string]any{"current": "old passphrase", "next": "new passphrase"})
	responseCode(t, anon, http.StatusUnauthorized)
	if got := responseError(t, anon).Code; got != "sign_in_required" {
		t.Errorf("unauthenticated code = %q, want sign_in_required", got)
	}

	caller := sessionCookie(t, loginRequest(t, h, "old passphrase", true))
	other := sessionCookie(t, loginRequest(t, h, "old passphrase", true))

	// A wrong current passphrase is refused with an honest sentence, and the
	// stored hash is untouched.
	before := cfg.PassHash
	wrong := changePassphraseRequest(t, h, caller, map[string]any{"current": "not it", "next": "new passphrase"})
	responseCode(t, wrong, http.StatusForbidden)
	err := responseError(t, wrong)
	if err.Code != "passphrase_wrong" {
		t.Errorf("wrong-current code = %q, want passphrase_wrong", err.Code)
	}
	if !strings.Contains(err.Message, "not the current passphrase") {
		t.Errorf("wrong-current message = %q, want it to say the current passphrase was wrong", err.Message)
	}
	if cfg.PassHash != before {
		t.Error("a refused change still wrote a new hash")
	}
	if getStateCode(t, h, caller) != http.StatusOK {
		t.Error("the caller's session died on a refused change")
	}

	// Too short is refused before any KDF work, with the fix in the sentence.
	short := changePassphraseRequest(t, h, caller, map[string]any{"current": "old passphrase", "next": "ab"})
	responseCode(t, short, http.StatusBadRequest)
	if got := responseError(t, short).Code; got != "invalid_passphrase" {
		t.Errorf("short-next code = %q, want invalid_passphrase", got)
	}
	if !strings.Contains(responseError(t, short).Message, "4 characters") {
		t.Errorf("short-next message = %q, want it to name the minimum length", responseError(t, short).Message)
	}
	if cfg.PassHash != before {
		t.Error("a refused short passphrase still wrote a new hash")
	}

	empty := changePassphraseRequest(t, h, caller, map[string]any{"current": "old passphrase", "next": ""})
	responseCode(t, empty, http.StatusBadRequest)
	if got := responseError(t, empty).Code; got != "invalid_passphrase" {
		t.Errorf("empty-next code = %q, want invalid_passphrase", got)
	}

	// The real change: 200, the new hash verifies, the old phrase no longer
	// signs in, and the caller stays signed in.
	rec := changePassphraseRequest(t, h, caller, map[string]any{"current": "old passphrase", "next": "new passphrase"})
	responseCode(t, rec, http.StatusOK)
	if !VerifyPassphrase(cfg, "new passphrase") {
		t.Error("the new passphrase does not verify")
	}
	if VerifyPassphrase(cfg, "old passphrase") {
		t.Error("the old passphrase still verifies")
	}
	reloaded, err2 := config.Load(filepath.Join(stateDir, "config.json"))
	if err2 != nil || !VerifyPassphrase(reloaded, "new passphrase") {
		t.Fatalf("new passphrase was not persisted: cfg=%+v err=%v", reloaded, err2)
	}
	if getStateCode(t, h, caller) != http.StatusOK {
		t.Error("the caller's own session should survive a passphrase change")
	}
	if getStateCode(t, h, other) != http.StatusUnauthorized {
		t.Error("another browser's session survived a passphrase change")
	}
	oldLogin := loginRequest(t, h, "old passphrase", true)
	responseCode(t, oldLogin, http.StatusUnauthorized)
	newCookie := sessionCookie(t, loginRequest(t, h, "new passphrase", true))
	if getStateCode(t, h, newCookie) != http.StatusOK {
		t.Error("sign-in with the new passphrase did not produce a usable session")
	}

	// The change route is not the bootstrap: it never answers the "already
	// set" sentence, and it never accepts an empty current.
	noCurrent := changePassphraseRequest(t, h, newCookie, map[string]any{"next": "another"})
	responseCode(t, noCurrent, http.StatusForbidden)
	if got := responseError(t, noCurrent).Code; got != "passphrase_wrong" {
		t.Errorf("missing-current code = %q, want passphrase_wrong", got)
	}
}

// TestSessionsRevokeAllExcept pins the store primitive behind that behavior:
// every token but the kept one is dropped, and a nil store is safe.
func TestSessionsRevokeAllExcept(t *testing.T) {
	stateDir := t.TempDir()
	s := NewSessions(stateDir)
	first, err := s.Issue()
	if err != nil {
		t.Fatal(err)
	}
	kept, err := s.Issue()
	if err != nil {
		t.Fatal(err)
	}
	third, err := s.Issue()
	if err != nil {
		t.Fatal(err)
	}

	revoked, err := s.RevokeAllExcept(kept)
	if err != nil {
		t.Fatalf("RevokeAllExcept: %v", err)
	}
	if revoked != 2 {
		t.Errorf("revoked = %d, want 2", revoked)
	}
	if !s.Valid(kept) {
		t.Error("RevokeAllExcept dropped the session it was told to keep")
	}
	if s.Valid(first) || s.Valid(third) {
		t.Error("RevokeAllExcept left another session alive")
	}
	if got := s.Count(); got != 1 {
		t.Errorf("Count = %d, want 1", got)
	}

	// The revocation is on disk: a reload sees only the kept token.
	reloaded := NewSessions(stateDir)
	if got := reloaded.Count(); got != 1 {
		t.Errorf("reloaded Count = %d, want 1", got)
	}

	var nilStore *Sessions
	if n, err := nilStore.RevokeAllExcept("anything"); n != 0 || err != nil {
		t.Errorf("nil store RevokeAllExcept = %d, %v; want 0, nil", n, err)
	}
}
