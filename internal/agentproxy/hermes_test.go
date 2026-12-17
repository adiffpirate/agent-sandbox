package agentproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Task 1.4 — the Hermes server-side session jar: lazy single login, cookie
// injection, CSRF pass-through, stale-session re-login, logout
// neutralization, and the fail-closed credential gate.
//
// The fake below models the observed pinned-tag surface (spike
// homebase-hermes.md §3–§5), which OVERRIDES the brief's guesses wherever
// they differ (Wave 0 ruling):
//
//   - login sets exactly ONE cookie (hermes_session); hermes_profile is
//     never set at login (§3.3);
//   - the CSRF token is delivered inside the HTML shell, NOT by
//     /api/auth/status (§3.2/§4.1);
//   - expired/invalid sessions produce 401 on /api/* and a 302 to the
//     login page on page GETs (§5); a 403 is a CSRF mismatch, not staleness;
//   - logout answers 200 + cookie clears upstream — the proxy never dials
//     it and answers 204 locally (§1.6).

const (
	hermesPW1           = "hermes-pw-one"
	hermesPW2           = "hermes-pw-two"
	hermesSessionCookie = "hermes_session"
	// hermesFakeRateLimit mirrors §3.1: 5 failed attempts / 60 s per client
	// IP. The proxy's negative cooldown + singleflight can never approach
	// it; the branch exists so a hammering implementation would be caught.
	hermesFakeRateLimit = 5
)

func hermesSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// hermesSessionValue mirrors the pinned tag's cookie format
// (token.signature, 64-hex each) deterministically from the password so
// tests can recompute the exact value the jar must hold.
func hermesSessionValue(pw string) string {
	return hermesSHA([]byte(pw)) + "." + hermesSHA([]byte("sig:"+pw))
}

// hermesCSRFToken mirrors §4.1's session-bound token (64-hex, derived from
// the session cookie value) deterministically, so tests can recompute what
// the shell must deliver to the frame.
func hermesCSRFToken(sessionValue string) string {
	return hermesSHA([]byte("csrf:" + sessionValue))
}

// hermesFakeRequest is one request exactly as the fake saw it.
type hermesFakeRequest struct {
	method string
	path   string
	host   string
	header http.Header
	body   []byte
}

// hermesFake is a fake pinned-tag Hermes webui. All scenario state is
// mutex-protected because tests mutate it while server goroutines read it
// (-race). Counters are atomic; the request log is a clone-safe slice.
type hermesFake struct {
	mu  sync.Mutex
	srv *httptest.Server

	// scenario state (under mu)
	password   string          // currently accepted login password
	sessions   map[string]bool // issued session values still valid
	rejectAll  bool            // /api/info always 401 (second-auth-failure pin)
	loginMode  string          // "" = observed behavior; else a forced failure shape
	loginDelay time.Duration   // artificial latency so concurrency piles up
	failStreak int             // consecutive failed logins (rate limiter)

	// recording
	requests []hermesFakeRequest
	hits     int64 // every dial, login included
	logins   int64 // POST /api/auth/login dials
	echoes   int64 // POST /api/echo dials
}

func newHermesFake(t *testing.T) *hermesFake {
	t.Helper()
	f := &hermesFake{
		password: hermesPW1,
		sessions: map[string]bool{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *hermesFake) url() string { return f.srv.URL }

func (f *hermesFake) setCredential(pw string) {
	f.mu.Lock()
	f.password = pw
	f.mu.Unlock()
}

// expire simulates server-side session death (§5): every issued session
// value stops validating. A fresh login still registers a valid session, so
// re-login + retry succeeds.
func (f *hermesFake) expire() {
	f.mu.Lock()
	f.sessions = map[string]bool{}
	f.mu.Unlock()
}

func (f *hermesFake) setLoginMode(mode string) {
	f.mu.Lock()
	f.loginMode = mode
	f.mu.Unlock()
}

func (f *hermesFake) setRejectAll(b bool) {
	f.mu.Lock()
	f.rejectAll = b
	f.mu.Unlock()
}

func (f *hermesFake) setLoginDelay(d time.Duration) {
	f.mu.Lock()
	f.loginDelay = d
	f.mu.Unlock()
}

func (f *hermesFake) shutdown() { f.srv.Close() }

func (f *hermesFake) handle(w http.ResponseWriter, r *http.Request) {
	atomic.AddInt64(&f.hits, 1)
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, hermesFakeRequest{
		method: r.Method,
		path:   r.URL.Path,
		host:   r.Host,
		header: r.Header.Clone(),
		body:   body,
	})
	f.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/auth/login":
		f.login(w, body)
	case r.URL.Path == "/api/auth/status":
		f.status(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/auth/logout":
		f.logout(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/echo":
		f.echo(w, r, body)
	case r.Method == http.MethodGet && r.URL.Path == "/api/info":
		f.info(w, r)
	case r.Method == http.MethodGet && (r.URL.Path == "/" ||
		strings.HasPrefix(r.URL.Path, "/sessions") || strings.HasPrefix(r.URL.Path, "/session/")):
		f.shell(w, r)
	default:
		_, _ = io.WriteString(w, "hermes-other")
	}
}

// login models §3.1: password-only JSON body; correct password => 200
// {"ok": true} + exactly one hermes_session cookie; wrong password => 401;
// the auth-disabled branch => 200 with NO cookie; 5 failures => 429.
func (f *hermesFake) login(w http.ResponseWriter, body []byte) {
	atomic.AddInt64(&f.logins, 1)
	f.mu.Lock()
	delay := f.loginDelay
	mode := f.loginMode
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	switch mode {
	case "status401":
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "{\n  \"error\": \"Invalid password\"\n}")
		return
	case "badbody":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "not-json")
		return
	case "okfalse":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok": false}`)
		return
	case "nocoookie":
		// The auth-disabled branch: 200 ok:true but NO cookie — the jar's
		// "200 + ok:true + >=1 cookie" rule must still fail it (§3.1).
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok": true, "message": "Auth not enabled"}`)
		return
	case "redirect":
		// A login endpoint that redirects: the jar's client must NOT follow.
		w.Header().Set("Location", "/login")
		w.WriteHeader(http.StatusFound)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error": "Bad Request"}`)
		return
	}
	f.mu.Lock()
	if req.Password != f.password {
		f.failStreak++
		streak := f.failStreak
		f.mu.Unlock()
		if streak >= hermesFakeRateLimit {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error": "Too many attempts. Try again in a minute."}`)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "{\n  \"error\": \"Invalid password\"\n}")
		return
	}
	f.failStreak = 0
	value := hermesSessionValue(f.password)
	f.sessions[value] = true
	f.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     hermesSessionCookie,
		Value:    value,
		HttpOnly: true,
		MaxAge:   2592000,
		Path:     "/",
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"ok": true}`)
}

// status models §3.2's observed payload — and the §4.1 ruling: it carries
// NO CSRF token, only the logged_in flag derived from the presented cookie.
func (f *hermesFake) status(w http.ResponseWriter, r *http.Request) {
	logged := f.sessionValid(r)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = fmt.Fprintf(w,
		`{"auth_enabled":true,"logged_in":%t,"oidc_enabled":false,"password_auth_enabled":true,"passwordless_enabled":false,"passkeys_enabled":false,"passkeys_count":0,"passkey_feature_flag":false,"auth_disabled_acknowledged":false}`,
		logged)
}

// shell models §4.1: the session-bound CSRF token is delivered inside the
// HTML shell (non-empty only with a valid session cookie); unauthenticated
// page GETs bounce 302 to the login form with the observed relative
// Location (§3.4/§5).
func (f *hermesFake) shell(w http.ResponseWriter, r *http.Request) {
	value := f.sessionCookieValue(r)
	if !f.sessionKnown(value) {
		w.Header().Set("Location", "login?next="+r.URL.Path)
		w.WriteHeader(http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; script-src 'self' 'unsafe-inline'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html><head>
<script>window.__HERMES_CONFIG__={authEnabled:true,logged_in:true,csrfToken:"%s",maxUploadBytes:20971520,imgSrcExtra:[]}</script>
</head><body><div id="app"></div></body></html>`, hermesCSRFToken(value))
}

// echo models the §4.2 matrix endpoint: the auth gate precedes the CSRF
// gate (invalid cookie => 401 even with a CSRF header), a valid cookie with
// a matching X-Hermes-CSRF-Token succeeds, a mismatch is 403 (NOT staleness).
// A profile cookie rides along so the browser-side Set-Cookie strip is
// pinned on a real mutation (§3.3: hermes_profile is set by profile routes,
// never by login).
func (f *hermesFake) echo(w http.ResponseWriter, r *http.Request, body []byte) {
	atomic.AddInt64(&f.echoes, 1)
	value := f.sessionCookieValue(r)
	if !f.sessionKnown(value) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"Authentication required"}`)
		return
	}
	if r.Header.Get("X-Hermes-CSRF-Token") != hermesCSRFToken(value) {
		w.Header().Set("Connection", "close")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error": "Session expired - reload the page"}`)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "hermes_profile", Value: "default", Path: "/"})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// info models the observed /api/* shape: valid cookie => 200 JSON;
// invalid/expired => 401 JSON (§5 matrix).
func (f *hermesFake) info(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	reject := f.rejectAll
	f.mu.Unlock()
	if reject || !f.sessionKnown(f.sessionCookieValue(r)) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"Authentication required"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"data":"info-ok"}`)
}

// logout models the real upstream semantics (§3.3): 200 (NOT 204) + two
// cookie clears, session invalidated server-side immediately. The proxy
// must never let this reach the browser — it answers 204 locally instead.
func (f *hermesFake) logout(w http.ResponseWriter, r *http.Request) {
	value := f.sessionCookieValue(r)
	f.mu.Lock()
	valid := value != "" && f.sessions[value]
	if valid {
		delete(f.sessions, value)
	}
	f.mu.Unlock()
	if !valid {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"Authentication required"}`)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: hermesSessionCookie, Value: "", HttpOnly: true, MaxAge: -1, Path: "/"})
	http.SetCookie(w, &http.Cookie{Name: "hermes_profile", Value: "", HttpOnly: true, MaxAge: -1, Path: "/"})
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok": true}`)
}

func (f *hermesFake) sessionCookieValue(r *http.Request) string {
	ck, err := r.Cookie(hermesSessionCookie)
	if err != nil {
		return ""
	}
	return ck.Value
}

func (f *hermesFake) sessionValid(r *http.Request) bool {
	return f.sessionKnown(f.sessionCookieValue(r))
}

func (f *hermesFake) sessionKnown(value string) bool {
	if value == "" {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[value]
}

func (f *hermesFake) hitCount() int64   { return atomic.LoadInt64(&f.hits) }
func (f *hermesFake) loginCount() int64 { return atomic.LoadInt64(&f.logins) }
func (f *hermesFake) echoCount() int64  { return atomic.LoadInt64(&f.echoes) }

func (f *hermesFake) allRequests() []hermesFakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *hermesFake) loginRequests() []hermesFakeRequest {
	return f.requestsFor(http.MethodPost, "/api/auth/login")
}

func (f *hermesFake) echoRequests() []hermesFakeRequest {
	return f.requestsFor(http.MethodPost, "/api/echo")
}

func (f *hermesFake) requestsFor(method, path string) []hermesFakeRequest {
	var out []hermesFakeRequest
	for _, rq := range f.allRequests() {
		if rq.method == method && rq.path == path {
			out = append(out, rq)
		}
	}
	return out
}

func (f *hermesFake) countPath(method, path string) int {
	return len(f.requestsFor(method, path))
}

func (f *hermesFake) lastNonLoginRequest(t *testing.T) hermesFakeRequest {
	t.Helper()
	reqs := f.allRequests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if reqs[i].path != "/api/auth/login" {
			return reqs[i]
		}
	}
	t.Fatal("upstream received no non-login request")
	return hermesFakeRequest{}
}

// hermesClock is the injectable Now seam for deterministic cooldown pins.
type hermesClock struct {
	mu sync.Mutex
	t  time.Time
}

func newHermesClock() *hermesClock {
	return &hermesClock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}

func (c *hermesClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *hermesClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// hermesCfg builds the HandlerConfig for the hermes tests: the fake
// upstream, hermes credentials, and the injectable clock.
func hermesCfg(t *testing.T, f *hermesFake, clock *hermesClock) HandlerConfig {
	t.Helper()
	cfg := gateCfg(f.url(), newFakeSessionStore(gateValidTok))
	cfg.Agent = "hermes"
	cfg.Credentials = func() (Credentials, error) {
		return Credentials{Agent: "hermes", HermesPassword: hermesPW1}, nil
	}
	if clock != nil {
		cfg.Now = clock.Now
	}
	return cfg
}

func hermesGet(path string) *http.Request {
	return gateRequest(http.MethodGet, path, gateHostPort, gateCookieHeader(gateValidTok))
}

// hermesSameOrigin returns the §1.5 step-4 same-origin proof headers.
func hermesSameOrigin() map[string]string {
	return map[string]string{
		"Cookie":         gateCookie + "=" + gateValidTok,
		"Sec-Fetch-Site": "same-origin",
		"Origin":         gateOrigin,
	}
}

// TestHermesFirstRequestLogsInOnce pins the lazy jar login: the first
// browser GET triggers exactly one upstream login with the observed shape
// (POST /api/auth/login, JSON body, Content-Type, no cookie, no CSRF
// header), injects exactly the jar's cookie pair, strips the browser's own
// cookies, injects no Basic auth for hermes, and the browser receives no
// Set-Cookie.
func TestHermesFirstRequestLogsInOnce(t *testing.T) {
	f := newHermesFake(t)
	lc := &logCapture{}
	cfg := hermesCfg(t, f, nil)
	cfg.Logf = lc.Logf
	h := NewHandler(cfg)

	// The browser's own cookies must never ride along (§1.6).
	r := gateRequest(http.MethodGet, "/", gateHostPort, map[string]string{
		"Cookie": gateCookie + "=" + gateValidTok + "; hermes_profile=browser-junk",
	})
	rec := gateServe(h, r)
	gateWantStatus(t, rec, http.StatusOK, "first GET /")

	logins := f.loginRequests()
	if len(logins) != 1 {
		t.Fatalf("login dials = %d, want exactly 1", len(logins))
	}
	lr := logins[0]
	if lr.method != http.MethodPost || lr.path != "/api/auth/login" {
		t.Errorf("login request = %s %s, want POST /api/auth/login", lr.method, lr.path)
	}
	if ct := lr.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("login Content-Type = %q, want application/json", ct)
	}
	if string(lr.body) != `{"password":"`+hermesPW1+`"}` {
		t.Errorf("login body = %q, want the password-only JSON", string(lr.body))
	}
	if vals := lr.header.Values("Cookie"); len(vals) != 0 {
		t.Errorf("login sent Cookie = %q, want none", vals)
	}
	if vals := lr.header.Values("X-Hermes-CSRF-Token"); len(vals) != 0 {
		t.Errorf("login sent X-Hermes-CSRF-Token = %q, want none", vals)
	}

	// The app request carries exactly the jar's cookie pair — the browser's
	// Cookie header is gone, and hermes never injects Basic auth.
	app := f.lastNonLoginRequest(t)
	wantCookie := hermesSessionCookie + "=" + hermesSessionValue(hermesPW1)
	if got := app.header.Get("Cookie"); got != wantCookie {
		t.Errorf("app Cookie = %q, want exactly %q", got, wantCookie)
	}
	if vals := app.header.Values("Authorization"); len(vals) != 0 {
		t.Errorf("hermes injected Authorization = %q, want none", vals)
	}
	if app.host != gateHostPort {
		t.Errorf("app Host = %q, want the agent origin %q", app.host, gateHostPort)
	}

	// The browser receives the shell but NO Set-Cookie: the proxy owns the
	// session cookies (§3.3/§7).
	if vals := rec.Header().Values("Set-Cookie"); len(vals) != 0 {
		t.Errorf("browser saw Set-Cookie = %q, want none", vals)
	}
	if !strings.Contains(rec.Body.String(), "csrfToken:") {
		t.Errorf("shell missing the CSRF config: %q", rec.Body.String())
	}

	// Log hygiene: no password, cookie value, upstream URL, or header
	// material in any line.
	lc.assertNoLeaks(t, hermesPW1, hermesSessionValue(hermesPW1), f.url(),
		"Set-Cookie", "Authorization", hermesSessionCookie+"=")
}

// TestHermesConcurrentFirstRequestsCoalesce is the singleflight pin: 20
// concurrent first requests cause exactly ONE login attempt; every waiter
// shares the result. The fake's login delay makes the pile-up window
// unmissable for a non-coalescing implementation. Run under -race.
func TestHermesConcurrentFirstRequestsCoalesce(t *testing.T) {
	f := newHermesFake(t)
	f.setLoginDelay(60 * time.Millisecond)
	ln, port := listenLoopback(t)
	cfg := hermesCfg(t, f, nil)
	cfg.PublicPort = port
	h := NewHandler(cfg)
	srv := startLoopbackServer(t, ln, h)

	const n = 20
	client := &http.Client{Timeout: 15 * time.Second}
	start := make(chan struct{})
	type outcome struct {
		code int
		body string
		err  error
	}
	results := make(chan outcome, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			req, err := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
			if err != nil {
				results <- outcome{err: err}
				return
			}
			req.Header.Set("Cookie", gateCookie+"="+gateValidTok)
			resp, err := client.Do(req)
			if err != nil {
				results <- outcome{err: err}
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			results <- outcome{code: resp.StatusCode, body: string(body)}
		}()
	}
	close(start)

	for i := 0; i < n; i++ {
		select {
		case out := <-results:
			if out.err != nil {
				t.Fatalf("concurrent request %d: %v", i, out.err)
			}
			if out.code != http.StatusOK {
				t.Errorf("concurrent request %d: status = %d, want 200", i, out.code)
			}
			if !strings.Contains(out.body, "csrfToken:") {
				t.Errorf("concurrent request %d: shell missing: %q", i, out.body)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("concurrent request timed out")
		}
	}

	if got := f.loginCount(); got != 1 {
		t.Errorf("login dials = %d, want exactly 1 (20 concurrent waiters must coalesce)", got)
	}
	if got, want := f.hitCount(), int64(1+n); got != want {
		t.Errorf("total dials = %d, want %d (1 login + %d app)", got, want, n)
	}
}

// TestHermesCSRFTokenPassThrough pins the §4.1/§4.2 pass-through reality:
// the CSRF token reaches the frame inside the HTML shell (NOT via
// /api/auth/status, which carries no token), the browser's
// X-Hermes-CSRF-Token reaches upstream unchanged, the mutation succeeds,
// Origin/Referer/Sec-Fetch-* survive byte-for-byte, Host stays the agent
// origin, and the proxy does NOT require X-Requested-With.
func TestHermesCSRFTokenPassThrough(t *testing.T) {
	f := newHermesFake(t)
	h := NewHandler(hermesCfg(t, f, nil))

	// 1. The frame loads the shell; the token inside it is derived from the
	//    jar cookie the proxy injected (§4.1).
	rec := gateServe(h, hermesGet("/"))
	gateWantStatus(t, rec, http.StatusOK, "shell GET")
	shellReq := f.lastNonLoginRequest(t)
	cookieVal := strings.TrimPrefix(shellReq.header.Get("Cookie"), hermesSessionCookie+"=")
	wantToken := hermesCSRFToken(cookieVal)
	if !strings.Contains(rec.Body.String(), `csrfToken:"`+wantToken+`"`) {
		t.Errorf("CSRF token did not reach the frame: %q", rec.Body.String())
	}

	// The status route returns the observed logged_in JSON and NO token.
	recStatus := gateServe(h, hermesGet("/api/auth/status"))
	gateWantStatus(t, recStatus, http.StatusOK, "status GET")
	if !strings.Contains(recStatus.Body.String(), `"logged_in":true`) {
		t.Errorf("status body missing logged_in:true: %q", recStatus.Body.String())
	}
	if strings.Contains(strings.ToLower(recStatus.Body.String()), "csrf") {
		t.Errorf("status route must not carry a CSRF token: %q", recStatus.Body.String())
	}
	statusReq := f.lastNonLoginRequest(t)
	if got := statusReq.header.Get("Cookie"); got != hermesSessionCookie+"="+cookieVal {
		t.Errorf("status Cookie = %q, want the jar pair", got)
	}

	// 2. The browser mutation carries the token; no X-Requested-With is
	//    present or invented by the proxy.
	body := `{"title":"frame mutation"}`
	r := httptest.NewRequest(http.MethodPost, "/api/echo", strings.NewReader(body))
	r.Host = gateHostPort
	for k, v := range hermesSameOrigin() {
		r.Header.Set(k, v)
	}
	r.Header.Set("Referer", gateOrigin+"/")
	r.Header.Set("X-Hermes-CSRF-Token", wantToken)
	rec2 := gateServe(h, r)
	gateWantStatus(t, rec2, http.StatusOK, "echo POST with token")
	if rec2.Body.String() != body {
		t.Errorf("echo body = %q, want %q", rec2.Body.String(), body)
	}
	echoReq := f.lastNonLoginRequest(t)
	if got := echoReq.header.Get("X-Hermes-CSRF-Token"); got != wantToken {
		t.Errorf("upstream X-Hermes-CSRF-Token = %q, want %q unchanged", got, wantToken)
	}
	if got := echoReq.header.Get("Origin"); got != gateOrigin {
		t.Errorf("Origin = %q, want %q preserved", got, gateOrigin)
	}
	if got := echoReq.header.Get("Referer"); got != gateOrigin+"/" {
		t.Errorf("Referer = %q, want preserved", got)
	}
	if got := echoReq.header.Get("Sec-Fetch-Site"); got != "same-origin" {
		t.Errorf("Sec-Fetch-Site = %q, want preserved", got)
	}
	if echoReq.host != gateHostPort {
		t.Errorf("upstream Host = %q, want the agent origin", echoReq.host)
	}
	if vals := echoReq.header.Values("X-Requested-With"); len(vals) != 0 {
		t.Errorf("proxy invented X-Requested-With: %q", vals)
	}
	// The mutation's Set-Cookie (hermes_profile) never reaches the browser.
	if vals := rec2.Header().Values("Set-Cookie"); len(vals) != 0 {
		t.Errorf("browser saw Set-Cookie = %q, want none", vals)
	}
	// No extra login: the mutation reused the jar session.
	if got := f.loginCount(); got != 1 {
		t.Errorf("logins = %d, want 1 (mutation must not re-login)", got)
	}
}

// TestHermesStaleGetReLoginAndRetry pins §1.6/§5: an upstream 401 on /api/*
// or a 302-to-login on a page GET means the jar session is stale — never
// forwarded to the iframe. Safe methods get exactly one re-login + retry; a
// second auth failure fails closed with the generic 502.
func TestHermesStaleGetReLoginAndRetry(t *testing.T) {
	t.Run("api_401_shape", func(t *testing.T) {
		f := newHermesFake(t)
		lc := &logCapture{}
		cfg := hermesCfg(t, f, nil)
		cfg.Logf = lc.Logf
		h := NewHandler(cfg)

		rec := gateServe(h, hermesGet("/api/info"))
		gateWantStatus(t, rec, http.StatusOK, "prime")
		if got := f.loginCount(); got != 1 {
			t.Fatalf("logins = %d, want 1", got)
		}

		f.expire() // server-side session death (§5)
		rec = gateServe(h, hermesGet("/api/info"))
		gateWantStatus(t, rec, http.StatusOK, "stale GET after re-login")
		if rec.Body.String() != `{"data":"info-ok"}` {
			t.Errorf("retried body = %q, want info-ok", rec.Body.String())
		}
		if got := f.loginCount(); got != 2 {
			t.Errorf("logins = %d, want 2 (initial + one re-login)", got)
		}
		// prime: login + app; stale: app(401) + login + retry app.
		if got := f.hitCount(); got != 5 {
			t.Errorf("total dials = %d, want 5", got)
		}
		if strings.Contains(rec.Body.String(), "Authentication required") {
			t.Errorf("upstream 401 body reached the browser: %q", rec.Body.String())
		}
		lc.assertNoLeaks(t, hermesPW1, hermesSessionValue(hermesPW1), f.url(), "Authentication required")
	})

	t.Run("page_302_to_login_shape", func(t *testing.T) {
		f := newHermesFake(t)
		h := NewHandler(hermesCfg(t, f, nil))

		rec := gateServe(h, hermesGet("/"))
		gateWantStatus(t, rec, http.StatusOK, "prime shell")
		f.expire()
		rec = gateServe(h, hermesGet("/"))
		// The 302 login?next=/ must NEVER reach the iframe (§5/§6): the
		// proxy re-logs in, retries, and the frame sees the shell.
		gateWantStatus(t, rec, http.StatusOK, "stale page GET")
		if loc := rec.Header().Get("Location"); loc != "" {
			t.Errorf("login redirect reached the frame: %q", loc)
		}
		if !strings.Contains(rec.Body.String(), "csrfToken:") {
			t.Errorf("retried page missing the shell: %q", rec.Body.String())
		}
		if got := f.loginCount(); got != 2 {
			t.Errorf("logins = %d, want 2", got)
		}
	})

	t.Run("second_auth_failure_is_502", func(t *testing.T) {
		f := newHermesFake(t)
		f.setRejectAll(true) // the upstream never accepts any session
		h := NewHandler(hermesCfg(t, f, nil))

		rec := gateServe(h, hermesGet("/api/info"))
		gateWantStatus(t, rec, http.StatusBadGateway, "always-rejecting upstream")
		if !strings.Contains(rec.Body.String(), "The assistant did not answer.") {
			t.Errorf("502 body missing generic copy: %q", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "Authentication required") {
			t.Errorf("upstream 401 body forwarded: %q", rec.Body.String())
		}
		// login + app(401) + login + retry app(401): exactly one retry, no loop.
		if got := f.hitCount(); got != 4 {
			t.Errorf("total dials = %d, want 4 (attempt + one retry, no loop)", got)
		}
		if got := f.loginCount(); got != 2 {
			t.Errorf("logins = %d, want 2", got)
		}
	})
}

// TestHermesStaleGetConcurrentNoStampede pins that concurrent expired GETs
// do not stampede logins: one coalesced re-login serves all 20 waiters.
// Run under -race.
func TestHermesStaleGetConcurrentNoStampede(t *testing.T) {
	f := newHermesFake(t)
	ln, port := listenLoopback(t)
	cfg := hermesCfg(t, f, nil)
	cfg.PublicPort = port
	h := NewHandler(cfg)
	srv := startLoopbackServer(t, ln, h)
	client := &http.Client{Timeout: 15 * time.Second}

	get := func() (int, string, error) {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/info", nil)
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Cookie", gateCookie+"="+gateValidTok)
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), nil
	}

	code, _, err := get()
	if err != nil {
		t.Fatalf("prime: %v", err)
	}
	if code != http.StatusOK {
		t.Fatalf("prime status = %d, want 200", code)
	}
	f.expire()

	const n = 20
	start := make(chan struct{})
	type outcome struct {
		code int
		body string
		err  error
	}
	results := make(chan outcome, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			code, body, err := get()
			results <- outcome{code: code, body: body, err: err}
		}()
	}
	close(start)

	for i := 0; i < n; i++ {
		select {
		case out := <-results:
			if out.err != nil {
				t.Fatalf("concurrent stale GET %d: %v", i, out.err)
			}
			if out.code != http.StatusOK {
				t.Errorf("concurrent stale GET %d: status = %d, want 200", i, out.code)
			}
			if out.body != `{"data":"info-ok"}` {
				t.Errorf("concurrent stale GET %d: body = %q", i, out.body)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("concurrent stale GET timed out")
		}
	}

	if got := f.loginCount(); got != 2 {
		t.Errorf("logins = %d, want exactly 2 (initial + ONE coalesced re-login)", got)
	}
}

// TestHermesStaleUnsafeNoReplay pins §1.6 for unsafe methods: a stale
// session on a POST is NEVER replayed — the body goes upstream exactly once
// (the original dispatch), the answer is a local retryable 503 with a small
// plain message, a fresh login already happened, and the client's retry
// succeeds on the new session.
func TestHermesStaleUnsafeNoReplay(t *testing.T) {
	f := newHermesFake(t)
	h := NewHandler(hermesCfg(t, f, nil))

	rec := gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusOK, "prime")
	token := hermesCSRFToken(hermesSessionValue(hermesPW1))

	body := `{"title":"must not be replayed"}`
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/echo", strings.NewReader(body))
		r.Host = gateHostPort
		for k, v := range hermesSameOrigin() {
			r.Header.Set(k, v)
		}
		r.Header.Set("X-Hermes-CSRF-Token", token)
		return gateServe(h, r)
	}

	f.expire()
	rec1 := post()
	gateWantStatus(t, rec1, http.StatusServiceUnavailable, "stale POST")
	if rec1.Body.String() != "Retry" {
		t.Errorf("503 body = %q, want the small retryable message", rec1.Body.String())
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("503 Cache-Control = %q, want no-store", cc)
	}
	if nosniff := rec1.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Errorf("503 X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	if ct := rec1.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("503 Content-Type = %q, want text/plain", ct)
	}
	if strings.Contains(rec1.Body.String(), "Authentication required") {
		t.Errorf("upstream 401 body leaked into the 503: %q", rec1.Body.String())
	}
	// The body went upstream exactly once — the original dispatch. The
	// proxy never replayed it, and the fresh login already happened.
	if got := f.echoCount(); got != 1 {
		t.Errorf("echo dials = %d, want 1 (no internal replay)", got)
	}
	if got := f.loginCount(); got != 2 {
		t.Errorf("logins = %d, want 2 (stale path logged in fresh)", got)
	}

	// The client's retry succeeds on the fresh session.
	rec2 := post()
	gateWantStatus(t, rec2, http.StatusOK, "client retry after re-login")
	if rec2.Body.String() != body {
		t.Errorf("retry body = %q, want %q", rec2.Body.String(), body)
	}
	if got := f.echoCount(); got != 2 {
		t.Errorf("echo dials = %d, want 2 (one per client dispatch — no proxy replay)", got)
	}
	if got := f.loginCount(); got != 2 {
		t.Errorf("logins = %d, want 2 (retry reused the fresh session)", got)
	}
	for _, er := range f.echoRequests() {
		if string(er.body) != body {
			t.Errorf("echo dial body = %q, want the client body byte-for-byte", string(er.body))
		}
	}
}

// TestHermesLogoutInterceptedLocally pins §1.6: an authenticated,
// CSRF-passing POST /api/auth/logout is answered 204 locally — no upstream
// dial, no Set-Cookie clears, jar unchanged — and the session keeps working.
func TestHermesLogoutInterceptedLocally(t *testing.T) {
	f := newHermesFake(t)
	cfg := hermesCfg(t, f, nil)
	h := NewHandler(cfg)

	rec := gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusOK, "prime")

	logout := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
		r.Host = gateHostPort
		for k, v := range hermesSameOrigin() {
			r.Header.Set(k, v)
		}
		r.Header.Set("X-Hermes-CSRF-Token", hermesCSRFToken(hermesSessionValue(hermesPW1)))
		return gateServe(h, r)
	}

	rec = logout()
	gateWantStatus(t, rec, http.StatusNoContent, "logout intercepted")
	if rec.Body.Len() != 0 {
		t.Errorf("204 has body: %q", rec.Body.String())
	}
	if vals := rec.Header().Values("Set-Cookie"); len(vals) != 0 {
		t.Errorf("logout forwarded Set-Cookie clears: %q", vals)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("logout Cache-Control = %q, want no-store", cc)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Errorf("logout X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	// No upstream dial for logout: the jar is untouched (§1.6).
	if n := f.countPath(http.MethodPost, "/api/auth/logout"); n != 0 {
		t.Errorf("logout dials = %d, want 0 (local 204)", n)
	}
	if got := f.loginCount(); got != 1 {
		t.Errorf("logins = %d, want 1", got)
	}

	// The session keeps working afterwards.
	rec = gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusOK, "session continues")
	if got := f.loginCount(); got != 1 {
		t.Errorf("logins = %d, want 1 (jar unchanged by logout)", got)
	}

	// Without the household session the gate still fires first.
	rec = gateServe(h, gateRequest(http.MethodPost, "/api/auth/logout", gateHostPort, nil))
	gateWantStatus(t, rec, http.StatusUnauthorized, "logout without session")

	t.Run("local_even_without_credentials", func(t *testing.T) {
		// The 204 is a purely local answer: the household sign-in governs
		// sign-out, so it never depends on the sandbox credentials.
		f2 := newHermesFake(t)
		cfg2 := hermesCfg(t, f2, nil)
		cfg2.Credentials = nil
		h2 := NewHandler(cfg2)
		rec := logout2(h2)
		gateWantStatus(t, rec, http.StatusNoContent, "logout without credentials")
		if f2.hitCount() != 0 {
			t.Errorf("dials = %d, want 0", f2.hitCount())
		}
	})
}

func logout2(h http.Handler) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	r.Host = gateHostPort
	for k, v := range hermesSameOrigin() {
		r.Header.Set(k, v)
	}
	return gateServe(h, r)
}

// TestHermesLoginFailureCooldown pins the negative cooldown: a failed login
// answers the generic 502 without ever dialing the app, repeated requests
// inside the 2s cooldown do not dial login again, and after Now advances
// past the cooldown a later request may retry. The fake's 5-attempt rate
// limiter (§3.1) stays untouched throughout.
func TestHermesLoginFailureCooldown(t *testing.T) {
	clock := newHermesClock()
	f := newHermesFake(t)
	f.setLoginMode("status401")
	lc := &logCapture{}
	cfg := hermesCfg(t, f, clock)
	cfg.Logf = lc.Logf
	h := NewHandler(cfg)

	rec := gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusBadGateway, "failed login")
	body := rec.Body.String()
	if !strings.Contains(body, "The assistant did not answer.") {
		t.Errorf("502 body missing generic copy: %q", body)
	}
	for _, leak := range []string{"Invalid password", hermesPW1, f.url()} {
		if strings.Contains(body, leak) {
			t.Errorf("502 body leaks %q", leak)
		}
	}
	if got := f.hitCount(); got != 1 {
		t.Errorf("dials = %d, want 1 (login only — no app dial)", got)
	}
	if got := f.loginCount(); got != 1 {
		t.Errorf("logins = %d, want 1", got)
	}

	// Inside the cooldown: 502 without dialing login again.
	for i := 0; i < 5; i++ {
		rec = gateServe(h, hermesGet("/api/info"))
		gateWantStatus(t, rec, http.StatusBadGateway, fmt.Sprintf("cooldown request %d", i))
	}
	if got := f.loginCount(); got != 1 {
		t.Errorf("logins = %d, want 1 (cooldown must suppress re-dials)", got)
	}
	if got := f.hitCount(); got != 1 {
		t.Errorf("dials = %d, want 1 (cooldown must not dial)", got)
	}

	// After Now advances past the 2s cooldown, a later request may retry.
	clock.Advance(2 * time.Second)
	rec = gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusBadGateway, "after cooldown")
	if got := f.loginCount(); got != 2 {
		t.Errorf("logins = %d, want 2 (retry allowed after cooldown)", got)
	}
	if got := f.hitCount(); got != 2 {
		t.Errorf("dials = %d, want 2", got)
	}

	lc.assertNoLeaks(t, hermesPW1, f.url(), "Invalid password", hermesSessionCookie, "Set-Cookie", "Authorization")
}

// TestHermesLoginBadShapes pins that every rejected login shape fails closed
// with the generic 502 and exactly one dial: non-JSON body, ok:false, the
// auth-disabled branch (200 with NO cookie), a redirect (the jar's client
// must not follow it), and a dead upstream.
func TestHermesLoginBadShapes(t *testing.T) {
	t.Run("rejected_shapes", func(t *testing.T) {
		for _, mode := range []string{"badbody", "okfalse", "nocoookie", "redirect"} {
			t.Run(mode, func(t *testing.T) {
				f := newHermesFake(t)
				f.setLoginMode(mode)
				h := NewHandler(hermesCfg(t, f, nil))
				rec := gateServe(h, hermesGet("/api/info"))
				gateWantStatus(t, rec, http.StatusBadGateway, mode)
				if got := f.loginCount(); got != 1 {
					t.Errorf("logins = %d, want 1", got)
				}
				if got := f.hitCount(); got != 1 {
					t.Errorf("dials = %d, want 1 (no app dial, no redirect follow)", got)
				}
			})
		}
	})

	t.Run("upstream_down", func(t *testing.T) {
		f := newHermesFake(t)
		lc := &logCapture{}
		cfg := hermesCfg(t, f, nil)
		cfg.Logf = lc.Logf
		h := NewHandler(cfg)
		f.shutdown()
		rec := gateServe(h, hermesGet("/api/info"))
		gateWantStatus(t, rec, http.StatusBadGateway, "upstream down")
		body := rec.Body.String()
		if !strings.Contains(body, "The assistant did not answer.") {
			t.Errorf("502 body missing generic copy: %q", body)
		}
		for _, leak := range []string{"connection refused", f.url()} {
			if strings.Contains(body, leak) {
				t.Errorf("502 body leaks %q", leak)
			}
		}
		lc.assertNoLeaks(t, "connection refused", f.url(), hermesPW1)
	})
}

// TestHermesConcurrentLoginFailureCooldown pins the coalescing + cooldown
// combination under failure: 20 concurrent requests with a failing login
// produce exactly ONE login attempt and 20 generic 502s. Run under -race.
func TestHermesConcurrentLoginFailureCooldown(t *testing.T) {
	f := newHermesFake(t)
	f.setLoginMode("status401")
	f.setLoginDelay(60 * time.Millisecond)
	ln, port := listenLoopback(t)
	cfg := hermesCfg(t, f, nil)
	cfg.PublicPort = port
	h := NewHandler(cfg)
	srv := startLoopbackServer(t, ln, h)

	const n = 20
	client := &http.Client{Timeout: 15 * time.Second}
	start := make(chan struct{})
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/info", nil)
			if err != nil {
				codes <- 0
				return
			}
			req.Header.Set("Cookie", gateCookie+"="+gateValidTok)
			resp, err := client.Do(req)
			if err != nil {
				codes <- 0
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	close(start)
	for i := 0; i < n; i++ {
		select {
		case code := <-codes:
			if code != http.StatusBadGateway {
				t.Errorf("concurrent failed-login request %d: status = %d, want 502", i, code)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("concurrent failed-login request timed out")
		}
	}
	if got := f.loginCount(); got != 1 {
		t.Errorf("logins = %d, want exactly 1 (singleflight + cooldown)", got)
	}
	if got := f.hitCount(); got != 1 {
		t.Errorf("dials = %d, want 1", got)
	}
}

// TestHermesCredentialRotation pins §1.6: when the credential cache now
// resolves a different Hermes password, the jar is invalidated and the next
// request logs in with the new password; the old cookie must NOT be sent
// upstream again.
func TestHermesCredentialRotation(t *testing.T) {
	f := newHermesFake(t)
	// The test drives the credential callback synchronously (ResponseRecorder
	// runs the handler on this goroutine), so the plain variable is safe;
	// the fake's own state is mutex-protected.
	pw := hermesPW1
	cfg := gateCfg(f.url(), newFakeSessionStore(gateValidTok))
	cfg.Agent = "hermes"
	cfg.Credentials = func() (Credentials, error) {
		return Credentials{Agent: "hermes", HermesPassword: pw}, nil
	}
	h := NewHandler(cfg)

	rec := gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusOK, "prime with pw1")
	oldVal := hermesSessionValue(hermesPW1)

	// Credential revision change: the cache now resolves a different
	// password. The old session stays valid server-side on purpose, so a
	// stale-cookie leak would still answer 200 — the pin is the Cookie the
	// proxy actually sends.
	flipIndex := len(f.allRequests())
	f.setCredential(hermesPW2)
	pw = hermesPW2

	rec = gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusOK, "after rotation")
	newVal := hermesSessionValue(hermesPW2)
	app := f.lastNonLoginRequest(t)
	if got := app.header.Get("Cookie"); got != hermesSessionCookie+"="+newVal {
		t.Errorf("post-rotation Cookie = %q, want the new session only", got)
	}
	if got := f.loginCount(); got != 2 {
		t.Errorf("logins = %d, want 2 (rotation forces a fresh login)", got)
	}
	logins := f.loginRequests()
	if len(logins) != 2 || string(logins[1].body) != `{"password":"`+hermesPW2+`"}` {
		t.Errorf("second login body = %q, want the new password's JSON",
			func() string {
				if len(logins) >= 2 {
					return string(logins[1].body)
				}
				return "<none>"
			}())
	}
	// The old cookie never rides along after the revision change.
	for _, rq := range f.allRequests()[flipIndex:] {
		if c := rq.header.Get("Cookie"); strings.Contains(c, oldVal) {
			t.Errorf("stale cookie sent upstream after rotation: %q", c)
		}
	}
}

// TestHermesPreDialCredentialGate pins §1.5 step 6 for hermes: an error or
// an empty HermesPassword fails closed with the generic 502 BEFORE any
// upstream dial — the login dial included.
func TestHermesPreDialCredentialGate(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*HandlerConfig)
	}{
		{"nil_credentials", func(c *HandlerConfig) { c.Credentials = nil }},
		{"credentials_error", func(c *HandlerConfig) {
			c.Credentials = func() (Credentials, error) {
				return Credentials{}, errors.New("env cache miss secret=SUPER-SECRET-VALUE")
			}
		}},
		{"empty_hermes_password", func(c *HandlerConfig) {
			c.Credentials = func() (Credentials, error) {
				return Credentials{Agent: "hermes"}, nil
			}
		}},
		{"wrong_credentials_agent", func(c *HandlerConfig) {
			c.Credentials = func() (Credentials, error) {
				return Credentials{Agent: "opencode", OpenCodePassword: "x"}, nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newHermesFake(t)
			lc := &logCapture{}
			cfg := hermesCfg(t, f, nil)
			tc.mut(&cfg)
			cfg.Logf = lc.Logf
			h := NewHandler(cfg)

			before := f.hitCount()
			rec := gateServe(h, hermesGet("/api/info"))
			gateWantStatus(t, rec, http.StatusBadGateway, tc.name)
			if f.hitCount() != before {
				t.Errorf("dials %d -> %d, want zero (login included)", before, f.hitCount())
			}
			body := rec.Body.String()
			if !strings.Contains(body, "The assistant did not answer.") {
				t.Errorf("502 body missing generic copy: %q", body)
			}
			for _, leak := range []string{"SUPER-SECRET-VALUE", "env cache miss", f.url(), hermesPW1} {
				if strings.Contains(body, leak) {
					t.Errorf("502 body leaks %q", leak)
				}
			}
			lc.assertNoLeaks(t, "SUPER-SECRET-VALUE", "env cache miss", f.url(), hermesPW1, gateValidTok)
		})
	}
}

// TestHermesJarClientShape pins the jar's HTTP client contract: 10s timeout,
// no redirects (ErrUseLastResponse), no environment proxy, and the login URL
// = LoginBaseURL (default UpstreamURL) + /api/auth/login.
func TestHermesJarClientShape(t *testing.T) {
	f := newHermesFake(t)
	h := NewHandler(hermesCfg(t, f, nil)).(*handler)
	j := h.jar
	if j == nil {
		t.Fatal("hermes handler has no session jar")
	}
	if j.client.Timeout != 10*time.Second {
		t.Errorf("login client Timeout = %v, want 10s", j.client.Timeout)
	}
	if j.client.CheckRedirect == nil {
		t.Fatal("login client must not follow redirects")
	}
	if err := j.client.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Errorf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
	tr, ok := j.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("login transport = %T, want *http.Transport", j.client.Transport)
	}
	if tr.Proxy != nil {
		t.Error("login transport must not use proxy-from-environment")
	}
	wantLogin := f.url() + "/api/auth/login"
	if j.loginURL == nil || j.loginURL.String() != wantLogin {
		t.Errorf("login URL = %v, want %q", j.loginURL, wantLogin)
	}

	t.Run("login_base_url_seam_redirects_only_the_login", func(t *testing.T) {
		// LoginBaseURL moves ONLY the login dial; app traffic stays at
		// UpstreamURL. The app fake never sees the session, so the flow
		// ends in the generic 502 — but the dial locations are pinned.
		fLogin := newHermesFake(t)
		fApp := newHermesFake(t)
		cfg := hermesCfg(t, fApp, nil)
		cfg.LoginBaseURL = fLogin.url()
		h := NewHandler(cfg)

		rec := gateServe(h, hermesGet("/api/info"))
		gateWantStatus(t, rec, http.StatusBadGateway, "mismatched login/app fakes")
		if got := fLogin.loginCount(); got != 2 {
			t.Errorf("login-fake logins = %d, want 2 (initial + stale re-login)", got)
		}
		if n := fLogin.countPath(http.MethodPost, "/api/auth/login"); n != 2 {
			t.Errorf("login-fake login dials = %d, want 2", n)
		}
		if n := fApp.countPath(http.MethodGet, "/api/info"); n != 2 {
			t.Errorf("app-fake info dials = %d, want 2 (attempt + retry)", n)
		}
		if n := fApp.countPath(http.MethodPost, "/api/auth/login"); n != 0 {
			t.Errorf("app-fake saw %d login dials, want 0", n)
		}
	})

	t.Run("garbage_login_base_url_fails_closed", func(t *testing.T) {
		for _, bad := range []string{"://bad", "ftp://127.0.0.1:21", "http://10.1.2.3:9090", "http://127.0.0.1"} {
			f := newHermesFake(t)
			cfg := hermesCfg(t, f, nil)
			cfg.LoginBaseURL = bad
			h := NewHandler(cfg)
			rec := gateServe(h, hermesGet("/api/info"))
			gateWantStatus(t, rec, http.StatusBadGateway, "bad LoginBaseURL "+bad)
			if f.hitCount() != 0 {
				t.Errorf("LoginBaseURL %q: dials = %d, want zero", bad, f.hitCount())
			}
		}
	})
}

// TestHermes403CSRFMismatchPassesThrough pins the Wave-0 ruling: an upstream
// 403 (Hermes CSRF mismatch) is NOT a stale-session trigger — it passes
// through sanitized, with no re-login and no retry. (OpenCode's 1.3
// 401/403 lumping stays untouched; it is pinned in proxy_test.go.)
func TestHermes403CSRFMismatchPassesThrough(t *testing.T) {
	f := newHermesFake(t)
	h := NewHandler(hermesCfg(t, f, nil))

	rec := gateServe(h, hermesGet("/api/info"))
	gateWantStatus(t, rec, http.StatusOK, "prime")

	r := httptest.NewRequest(http.MethodPost, "/api/echo", strings.NewReader(`{"x":1}`))
	r.Host = gateHostPort
	for k, v := range hermesSameOrigin() {
		r.Header.Set(k, v)
	}
	r.Header.Set("X-Hermes-CSRF-Token", strings.Repeat("0", 64))
	rec = gateServe(h, r)
	gateWantStatus(t, rec, http.StatusForbidden, "CSRF mismatch")
	if !strings.Contains(rec.Body.String(), "Session expired") {
		t.Errorf("403 body not passed through: %q", rec.Body.String())
	}
	if got := f.loginCount(); got != 1 {
		t.Errorf("logins = %d, want 1 (403 must not trigger re-login)", got)
	}
	if got := f.echoCount(); got != 1 {
		t.Errorf("echo dials = %d, want 1 (403 must not be retried)", got)
	}
	// Sanitized as usual: the upstream framing headers never leak.
	if vals := rec.Header().Values("X-Frame-Options"); len(vals) != 0 {
		t.Errorf("X-Frame-Options forwarded: %q", vals)
	}
}
