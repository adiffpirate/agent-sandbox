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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
)

func authTestHandler(t *testing.T, cfg *config.ServerConfig, sessions *Sessions) http.Handler {
	t.Helper()
	return NewHandler(Deps{
		Cfg:      cfg,
		StateDir: t.TempDir(),
		Sessions: sessions,
		Auth:     NewAuth(sessions, cfg),
	})
}

func loginRequest(t *testing.T, h http.Handler, passphrase string, withHeader bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/session", strings.NewReader(`{"passphrase":"`+passphrase+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if withHeader {
		req.Header.Set("X-Requested-With", "fetch")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func responseCode(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body %q", rec.Code, want, rec.Body.String())
	}
}

func responseError(t *testing.T, rec *httptest.ResponseRecorder) APIError {
	t.Helper()
	var payload struct {
		Error APIError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not JSON: %v; body %q", err, rec.Body.String())
	}
	return payload.Error
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == "as_session" {
			return c
		}
	}
	t.Fatalf("no as_session cookie in response headers: %#v", rec.Header())
	return nil
}

func TestPassphraseRoundTrip(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	if err := SetPassphrase(cfg, stateDir, "correct horse battery staple"); err != nil {
		t.Fatalf("SetPassphrase: %v", err)
	}
	if !strings.HasPrefix(cfg.PassHash, "pbkdf2$") {
		t.Fatalf("hash = %q, want pbkdf2$ prefix", cfg.PassHash)
	}
	if parts := strings.Split(cfg.PassHash, "$"); len(parts) != 4 || parts[1] != "200000" {
		t.Fatalf("hash = %q, want pbkdf2$200000$<salt>$<hash>", cfg.PassHash)
	}
	if !VerifyPassphrase(cfg, "correct horse battery staple") {
		t.Error("VerifyPassphrase rejected the right passphrase")
	}
	if VerifyPassphrase(cfg, "wrong") {
		t.Error("VerifyPassphrase accepted a wrong passphrase")
	}

	configPath := filepath.Join(stateDir, "config.json")
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("config mode = %04o, want 0600", got)
	}
	reloaded, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}
	if !VerifyPassphrase(reloaded, "correct horse battery staple") {
		t.Error("hash did not survive config reload")
	}
	if VerifyPassphrase(&config.ServerConfig{}, "correct horse battery staple") {
		t.Error("unset passhash verified as correct")
	}
}

func TestRequireCookie(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	if err := SetPassphrase(cfg, stateDir, "household"); err != nil {
		t.Fatalf("SetPassphrase: %v", err)
	}
	sessions := NewSessions(stateDir)
	h := authTestHandler(t, cfg, sessions)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	responseCode(t, rec, http.StatusUnauthorized)
	if got := responseError(t, rec).Code; got != "sign_in_required" {
		t.Errorf("error code = %q, want sign_in_required", got)
	}

	rec = loginRequest(t, h, "household", true)
	responseCode(t, rec, http.StatusOK)
	cookie := sessionCookie(t, rec)
	if !cookie.HttpOnly {
		t.Error("session cookie is not HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("cookie Path = %q, want /", cookie.Path)
	}
	if cookie.MaxAge != int((30 * 24 * time.Hour).Seconds()) {
		t.Errorf("cookie Max-Age = %d, want 30 days", cookie.MaxAge)
	}
	if len(cookie.Value) < 32 {
		t.Errorf("session token = %q, want at least 256 bits of entropy", cookie.Value)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusOK)
}

func TestMutatingWithoutHeader403(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	if err := SetPassphrase(cfg, stateDir, "household"); err != nil {
		t.Fatalf("SetPassphrase: %v", err)
	}
	sessions := NewSessions(stateDir)
	h := authTestHandler(t, cfg, sessions)

	rec := loginRequest(t, h, "household", false)
	responseCode(t, rec, http.StatusForbidden)
	if got := responseError(t, rec).Code; got != "bad_request_origin" {
		t.Errorf("error code = %q, want bad_request_origin", got)
	}

	loggedIn := loginRequest(t, h, "household", true)
	responseCode(t, loggedIn, http.StatusOK)
	cookie := sessionCookie(t, loggedIn)

	req := httptest.NewRequest(http.MethodDelete, "/api/session", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusForbidden)
	if got := responseError(t, rec).Code; got != "bad_request_origin" {
		t.Errorf("error code = %q, want bad_request_origin", got)
	}

	// The token is still usable: the CSRF rejection happened before logout.
	req = httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusOK)

	req = httptest.NewRequest(http.MethodDelete, "/api/session", nil)
	req.Header.Set("X-Requested-With", "fetch")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusOK)

	req = httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusUnauthorized)
}

func TestLoginRateLimit(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	if err := SetPassphrase(cfg, stateDir, "household"); err != nil {
		t.Fatalf("SetPassphrase: %v", err)
	}
	sessions := NewSessions(stateDir)
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	sessions.now = func() time.Time { return now }
	h := authTestHandler(t, cfg, sessions)

	for i := 0; i < 5; i++ {
		rec := loginRequest(t, h, "wrong", true)
		responseCode(t, rec, http.StatusUnauthorized)
	}
	rec := loginRequest(t, h, "wrong", true)
	responseCode(t, rec, http.StatusTooManyRequests)
	errBody := responseError(t, rec)
	if errBody.Code != "rate_limited" || errBody.Message != "Too many attempts. Wait a minute." {
		t.Errorf("error = %#v, want rate_limited with verbatim message", errBody)
	}

	// The correct passphrase is also refused while the window is active.
	responseCode(t, loginRequest(t, h, "household", true), http.StatusTooManyRequests)

	now = now.Add(time.Minute + time.Second)
	responseCode(t, loginRequest(t, h, "household", true), http.StatusOK)
}

// TestLoginRateLimitConcurrent covers the check-then-act gap: all requests
// arrive with the same clock, so only the first loginLimit may pass the
// atomic reservation. The remaining ones must be refused before PBKDF2 runs.
func TestLoginRateLimitConcurrent(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	if err := SetPassphrase(cfg, stateDir, "household"); err != nil {
		t.Fatalf("SetPassphrase: %v", err)
	}
	sessions := NewSessions(stateDir)
	now := time.Date(2026, 11, 27, 13, 0, 0, 0, time.UTC)
	sessions.now = func() time.Time { return now }
	h := authTestHandler(t, cfg, sessions)
	srv := httptest.NewServer(h)
	defer srv.Close()

	const attempts = 20
	results := make(chan int, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/session",
				strings.NewReader(`{"passphrase":"wrong"}`))
			if err != nil {
				results <- -1
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Requested-With", "fetch")
			resp, err := srv.Client().Do(req)
			if err != nil {
				results <- -2
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			results <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(results)

	allowed, limited, unexpected := 0, 0, 0
	for code := range results {
		switch code {
		case http.StatusUnauthorized:
			allowed++
		case http.StatusTooManyRequests:
			limited++
		default:
			unexpected++
		}
	}
	if allowed != loginLimit || limited != attempts-loginLimit || unexpected != 0 {
		t.Fatalf("concurrent statuses: 401=%d 429=%d other=%d; want 401=%d 429=%d",
			allowed, limited, unexpected, loginLimit, attempts-loginLimit)
	}

	sessions.limiter.mu.Lock()
	reserved := 0
	for _, at := range sessions.limiter.attempts {
		reserved += len(at)
	}
	sessions.limiter.mu.Unlock()
	if reserved != loginLimit {
		t.Errorf("reserved attempts = %d, want %d", reserved, loginLimit)
	}

	// One-minute window arithmetic: a new window admits another attempt.
	now = now.Add(time.Minute + time.Second)
	responseCode(t, loginRequest(t, h, "wrong", true), http.StatusUnauthorized)
}

func TestSessionsPersistAcrossRestart(t *testing.T) {
	stateDir := t.TempDir()
	first := NewSessions(stateDir)
	token, err := first.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !first.Valid(token) {
		t.Fatal("issued token is not valid")
	}
	path := filepath.Join(stateDir, "sessions.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat sessions.json: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("sessions.json mode = %04o, want 0600", got)
	}

	restarted := NewSessions(stateDir)
	if !restarted.Valid(token) {
		t.Error("token invalid after sessions reloaded from disk")
	}
	tampered := []byte(token)
	if tampered[0] == 'A' {
		tampered[0] = 'B'
	} else {
		tampered[0] = 'A'
	}
	if restarted.Valid(string(tampered)) {
		t.Error("a token differing in one character was accepted")
	}

	future := time.Now().Add(31 * 24 * time.Hour)
	restarted.now = func() time.Time { return future }
	if restarted.Valid(token) {
		t.Error("token older than 30 days was accepted")
	}
	afterExpiry := NewSessions(stateDir)
	afterExpiry.now = func() time.Time { return future }
	if afterExpiry.Valid(token) {
		t.Error("expired token survived another reload")
	}
	if len(afterExpiry.tokens) != 0 {
		t.Errorf("expired tokens were not pruned on load: %#v", afterExpiry.tokens)
	}
}

func TestHealthOpen(t *testing.T) {
	sessions := NewSessions(t.TempDir())
	h := NewHandler(Deps{Sessions: sessions, Auth: NewAuth(sessions, nil)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	responseCode(t, rec, http.StatusOK)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("health response is not JSON: %v; body %q", err, rec.Body.String())
	}
	if body["status"] != "ok" || len(body) != 1 {
		t.Errorf("health body = %#v, want {\"status\":\"ok\"}", body)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Errorf("health response set cookies: %#v", rec.Result().Cookies())
	}
}

// TestFirstRunModelExemption pins the wizard bootstrap window: while no
// passphrase exists there is no way to obtain a cookie, so the first-run
// setup screen must be able to save and test the model endpoint without one
// (still with the CSRF header). The moment the passphrase is set, both
// routes fall back behind the cookie check.
func TestFirstRunModelExemption(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	sessions := NewSessions(stateDir)
	h := NewHandler(Deps{
		Cfg: cfg, StateDir: stateDir, Sessions: sessions,
		Auth: NewAuth(sessions, cfg),
	})

	// First run: save without a cookie is honored (stub LLM on a closed port
	// is fine for saving; only test probes).
	rec := serverRequest(t, h, http.MethodPost, "/api/server/model",
		map[string]any{"host": "127.0.0.1", "port": 18000, "key": "k-1"})
	responseCode(t, rec, http.StatusOK)
	if cfg.ModelHost != "127.0.0.1" || cfg.ModelPort != 18000 || cfg.ModelKey != "k-1" {
		t.Fatalf("first-run model save did not persist: %+v", cfg)
	}

	// CSRF still guards the exempt mutation.
	noCSRF := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/server/model",
		strings.NewReader(`{"host":"127.0.0.1","port":18000,"key":""}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(noCSRF, req)
	responseCode(t, noCSRF, http.StatusForbidden)

	// testModel answers as the route (it probes the closed port and answers
	// 502 model_unreachable), proving the exemption reaches the handler.
	rec = serverRequest(t, h, http.MethodPost, "/api/server/model/test", nil)
	responseCode(t, rec, http.StatusBadGateway)
	if responseError(t, rec).Code != "model_unreachable" {
		t.Errorf("test error = %q, want model_unreachable", responseError(t, rec).Code)
	}

	// GET /api/state is never exempt, even at first run: the wizard never
	// learns server state unauthenticated.
	anonState := httptest.NewRecorder()
	h.ServeHTTP(anonState, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	responseCode(t, anonState, http.StatusUnauthorized)

	// The passphrase route is exempt at first run (that is what flips the
	// window shut).
	rec = serverRequest(t, h, http.MethodPost, "/api/server/passphrase",
		map[string]any{"passphrase": "household"})
	responseCode(t, rec, http.StatusOK)

	// After the passphrase exists, both model routes demand a cookie again,
	// and so does model/list (never exempt at any stage).
	for _, path := range []string{"/api/server/model", "/api/server/model/test"} {
		rec = serverRequest(t, h, http.MethodPost, path, map[string]any{"host": "127.0.0.1", "port": 18000, "key": ""})
		responseCode(t, rec, http.StatusUnauthorized)
	}
	rec = serverRequest(t, h, http.MethodPost, "/api/server/model/test", nil)
	responseCode(t, rec, http.StatusUnauthorized)
	anonList := httptest.NewRecorder()
	h.ServeHTTP(anonList, httptest.NewRequest(http.MethodGet, "/api/server/model/list", nil))
	responseCode(t, anonList, http.StatusUnauthorized)

	// An authenticated session gets the first-run-free normal behavior back.
	login := serverRequest(t, h, http.MethodPost, "/api/session",
		map[string]any{"passphrase": "household"})
	responseCode(t, login, http.StatusOK)
	cookie := sessionCookie(t, login)
	authReq := httptest.NewRequest(http.MethodPost, "/api/server/model",
		strings.NewReader(`{"host":"127.0.0.1","port":18001,"key":""}`))
	authReq.Header.Set("Content-Type", "application/json")
	authReq.Header.Set("X-Requested-With", "fetch")
	authReq.AddCookie(cookie)
	authRec := httptest.NewRecorder()
	h.ServeHTTP(authRec, authReq)
	responseCode(t, authRec, http.StatusOK)
	if cfg.ModelPort != 18001 {
		t.Errorf("authenticated model save did not persist: %+v", cfg)
	}
}

// TestSessionsCookieNameContract pins the exported session cookie name and
// the internal alias: agentproxy and the browser helpers must agree on
// "as_session" with auth.go, and cookieName must stay an alias so existing
// references cannot drift to a different literal.
func TestSessionsCookieNameContract(t *testing.T) {
	if SessionCookieName != "as_session" {
		t.Errorf("SessionCookieName = %q, want %q", SessionCookieName, "as_session")
	}
	if cookieName != SessionCookieName {
		t.Errorf("cookieName = %q, want it to alias SessionCookieName %q", cookieName, SessionCookieName)
	}
}

// TestCheckLiveAndRejectedTokens covers the Check truth table: live tokens
// pass; empty, unknown, malformed, and expired tokens fail; a nil store
// fails closed instead of panicking.
func TestCheckLiveAndRejectedTokens(t *testing.T) {
	sessions := NewSessions(t.TempDir())
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	sessions.now = func() time.Time { return now }
	token, err := sessions.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !sessions.Check(token) {
		t.Error("Check rejected a live token")
	}

	if sessions.Check("") {
		t.Error("Check accepted an empty token")
	}

	malformed := []string{
		"not-a-session-token",
		token[:len(token)-1],
		token + "x",
		"\x00\xff\xfe binary garbage",
		strings.Repeat("A", sessionTokenSize*2),
	}
	for _, bad := range malformed {
		if sessions.Check(bad) {
			t.Errorf("Check accepted malformed token %q", bad)
		}
	}

	// Past the 30-day TTL the token is expired, even though Check itself
	// never prunes or rewrites anything.
	now = now.Add(sessionTTL + time.Hour)
	if sessions.Check(token) {
		t.Error("Check accepted an expired token")
	}

	var nilSessions *Sessions
	if nilSessions.Check(token) {
		t.Error("nil Sessions accepted a token")
	}
}

// TestCheckReadOnlyNoWrite pins the read-only contract the agentproxy gate
// depends on: Check must never create or rewrite sessions.json, no matter
// how often it is called or what it finds.
func TestCheckReadOnlyNoWrite(t *testing.T) {
	// A store that has never been saved: Check against in-memory tokens
	// must not create sessions.json or leave temp files behind.
	stateDir := t.TempDir()
	path := filepath.Join(stateDir, "sessions.json")
	sessions := NewSessions(stateDir)
	sessions.mu.Lock()
	sessions.tokens["in-memory-token"] = time.Now().Add(sessionTTL)
	sessions.mu.Unlock()
	for i := 0; i < 5; i++ {
		if !sessions.Check("in-memory-token") {
			t.Fatalf("Check rejected in-memory live token on call %d", i)
		}
		if sessions.Check("nope") {
			t.Fatalf("Check accepted unknown token on call %d", i)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Check created %s (stat err = %v)", path, err)
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("Check left files in the state dir: %v", names)
	}

	// An existing sessions.json keeps its exact bytes, mtime, and directory
	// contents across repeated Check calls, including calls against an
	// expired clock and a wrong token.
	stateDir = t.TempDir()
	path = filepath.Join(stateDir, "sessions.json")
	sessions = NewSessions(stateDir)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	sessions.now = func() time.Time { return now }
	token, err := sessions.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	infoBefore, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	dirBefore, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	for i := 0; i < 10; i++ {
		if !sessions.Check(token) {
			t.Fatalf("Check rejected a live token on call %d", i)
		}
		if sessions.Check("wrong") {
			t.Fatalf("Check accepted a wrong token on call %d", i)
		}
	}
	now = now.Add(sessionTTL + time.Hour)
	if sessions.Check(token) {
		t.Fatal("Check accepted an expired token")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile after: %v", err)
	}
	infoAfter, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("Check rewrote sessions.json:\nbefore %q\nafter  %q", before, after)
	}
	if !infoBefore.ModTime().Equal(infoAfter.ModTime()) {
		t.Errorf("Check touched sessions.json mtime: %v -> %v", infoBefore.ModTime(), infoAfter.ModTime())
	}
	dirAfter, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("ReadDir after: %v", err)
	}
	if len(dirBefore) != len(dirAfter) {
		t.Errorf("Check changed the state dir contents: %d -> %d entries", len(dirBefore), len(dirAfter))
	}
}

// TestCheckDoesNotSlideExpiry pins that Check treats the stored expiry as
// immutable: repeated checks near the deadline do not extend it, the token
// dies exactly at the original deadline, and Check never prunes the map.
func TestCheckDoesNotSlideExpiry(t *testing.T) {
	sessions := NewSessions(t.TempDir())
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	sessions.now = func() time.Time { return now }
	token, err := sessions.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	expiry := now.Add(sessionTTL)

	// Checks just before the deadline pass...
	now = expiry.Add(-time.Hour)
	if !sessions.Check(token) {
		t.Fatal("Check rejected a token one hour before expiry")
	}
	now = expiry.Add(-time.Minute)
	if !sessions.Check(token) {
		t.Fatal("Check rejected a token one minute before expiry")
	}

	// ...and one hour past it the token is dead. If any Check had slid the
	// expiry, the token would still be live here.
	now = expiry.Add(time.Hour)
	if sessions.Check(token) {
		t.Error("Check accepted a token past its original expiry (expiry was slid)")
	}

	// The stored deadline is untouched and the expired entry was not pruned.
	sessions.mu.Lock()
	got, ok := sessions.tokens[token]
	sessions.mu.Unlock()
	if !ok {
		t.Fatal("Check pruned the stored token")
	}
	if !got.Equal(expiry) {
		t.Errorf("stored expiry = %v, want %v (Check must not slide)", got, expiry)
	}
}

// TestSessionsValidSlidesAndSaves pins that Valid keeps its sliding-session
// semantics after Check lands: a check near expiry moves the stored deadline
// forward by 30 days and persists the new deadline to sessions.json.
func TestSessionsValidSlidesAndSaves(t *testing.T) {
	stateDir := t.TempDir()
	path := filepath.Join(stateDir, "sessions.json")
	sessions := NewSessions(stateDir)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	sessions.now = func() time.Time { return now }
	token, err := sessions.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	now = now.Add(sessionTTL - time.Hour)
	if !sessions.Valid(token) {
		t.Fatal("Valid rejected a live token")
	}
	wantExpiry := now.Add(sessionTTL)
	sessions.mu.Lock()
	got, ok := sessions.tokens[token]
	sessions.mu.Unlock()
	if !ok {
		t.Fatal("Valid dropped the token")
	}
	if !got.Equal(wantExpiry) {
		t.Errorf("stored expiry after slide = %v, want %v", got, wantExpiry)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile after: %v", err)
	}
	if bytes.Equal(before, after) {
		t.Error("Valid did not persist the slid expiry to sessions.json")
	}
	if !strings.Contains(string(after), token) {
		t.Error("sessions.json lost the slid token")
	}
}
