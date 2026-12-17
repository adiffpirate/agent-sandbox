package agentproxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Proxy-mechanics tests (Task 1.3): fixed upstream, request sanitization,
// OpenCode credential injection, the never-forwarded auth challenge, the
// response sanitizer, streaming, and log hygiene. The gate matrix itself
// lives in handler_test.go.

// expectedBasic builds the exact Authorization value the proxy must inject.
func expectedBasic(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// recordedProxyRequest is one request exactly as the upstream saw it.
type recordedProxyRequest struct {
	method string
	target string // raw request target (path?query) as it arrived on the wire
	host   string
	header http.Header
	body   []byte
}

// recordingUpstream is an httptest upstream that records every request it
// receives (headers, raw target, body) and answers with a test-supplied
// responder. All mutable state is fixed before the server starts, so the
// responder reads are race-free under -race.
type recordingUpstream struct {
	mu          sync.Mutex
	srv         *httptest.Server
	hits        int64
	requests    []recordedProxyRequest
	captureBody bool
	responder   http.HandlerFunc
	closeOnce   sync.Once
}

// newRecordingUpstream starts a recording upstream on a random loopback port.
func newRecordingUpstream(t *testing.T, responder http.HandlerFunc) *recordingUpstream {
	t.Helper()
	ln, _ := listenLoopback(t)
	return newRecordingUpstreamOn(t, ln, responder)
}

// newRecordingUpstreamOn starts a recording upstream on a pre-made listener.
// Tests that need to know the upstream host:port before building the
// responder reserve the port first with listenLoopback.
func newRecordingUpstreamOn(t *testing.T, ln net.Listener, responder http.HandlerFunc) *recordingUpstream {
	t.Helper()
	if responder == nil {
		responder = func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "upstream-ok")
		}
	}
	u := &recordingUpstream{responder: responder, captureBody: true}
	u.srv = &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(u.handle)}}
	u.srv.Start()
	t.Cleanup(u.shutdown)
	return u
}

func (u *recordingUpstream) handle(w http.ResponseWriter, r *http.Request) {
	atomic.AddInt64(&u.hits, 1)
	var body []byte
	if u.captureBody {
		body, _ = io.ReadAll(r.Body)
	}
	u.mu.Lock()
	u.requests = append(u.requests, recordedProxyRequest{
		method: r.Method,
		target: r.RequestURI,
		host:   r.Host,
		header: r.Header.Clone(),
		body:   body,
	})
	u.mu.Unlock()
	u.responder(w, r)
}

func (u *recordingUpstream) url() string { return u.srv.URL }

func (u *recordingUpstream) hitCount() int64 { return atomic.LoadInt64(&u.hits) }

func (u *recordingUpstream) allRequests() []recordedProxyRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.requests)
}

func (u *recordingUpstream) lastRequest(t *testing.T) recordedProxyRequest {
	t.Helper()
	reqs := u.allRequests()
	if len(reqs) == 0 {
		t.Fatal("upstream received no requests")
	}
	return reqs[len(reqs)-1]
}

func (u *recordingUpstream) shutdown() { u.closeOnce.Do(u.srv.Close) }

// logCapture collects HandlerConfig.Logf lines for leak assertions.
type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (l *logCapture) Logf(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
}

func (l *logCapture) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// assertNoLeaks fails if any captured line contains a forbidden substring.
func (l *logCapture) assertNoLeaks(t *testing.T, forbidden ...string) {
	t.Helper()
	for _, line := range l.all() {
		for _, f := range forbidden {
			if f != "" && strings.Contains(line, f) {
				t.Errorf("log line leaks %q: %q", f, line)
			}
		}
	}
}

// listenLoopback reserves a fresh 127.0.0.1 port. Handler and upstream
// configs need ports before their servers exist, so tests listen first.
func listenLoopback(t *testing.T) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln, ln.Addr().(*net.TCPAddr).Port
}

// startLoopbackServer serves h on the pre-made listener and returns it.
func startLoopbackServer(t *testing.T, ln net.Listener, h http.Handler) *httptest.Server {
	t.Helper()
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: h}}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// dummyRoundTripper is a distinct RoundTripper value for the Transport seam.
type dummyRoundTripper struct{}

func (dummyRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dummyRoundTripper must not be used")
}

// TestProxyRequestSanitization pins §1.5 step 5: hostile or ambient request
// headers never reach the upstream, while everything legitimate does — and
// the injected OpenCode credential is the only Authorization.
func TestProxyRequestSanitization(t *testing.T) {
	up := newRecordingUpstream(t, nil)
	store := newFakeSessionStore(gateValidTok)
	h := NewHandler(gateCfg(up.url(), store))

	target := "/api/session?title=a%20b&x=1&x=2&empty=&plus=a%2Bb&enc=%2F%3D&tild=%7E"
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Host = gateHostPort
	r.Header.Add("Cookie", gateCookie+"="+gateValidTok)
	r.Header.Add("Cookie", "hermes=junk")
	r.Header.Add("Authorization", "Bearer evil-1")
	r.Header.Add("Authorization", "Bearer evil-2")
	r.Header.Set("Proxy-Authorization", "Basic evil")
	r.Header.Add("X-Forwarded-For", "1.2.3.4")
	r.Header.Add("X-Forwarded-For", "5.6.7.8")
	r.Header.Set("X-Forwarded-Host", "evil.example")
	r.Header.Set("X-Forwarded-Proto", "https")
	// The wildcard gap the review caught: variants beyond For/Host/Proto must
	// be stripped too, not just the three ReverseProxy removes on its own.
	r.Header.Set("X-Forwarded-Port", "444")
	r.Header.Set("X-Forwarded-By", "evil.example")
	r.Header.Set("X-Forwarded-Ssl", "on")
	r.Header.Set("Forwarded", "for=1.2.3.4;host=evil.example;proto=https")
	r.Header.Set("Connection", "keep-alive")
	r.Header.Set("Keep-Alive", "timeout=5")
	r.Header.Set("Proxy-Connection", "keep-alive")
	r.Header.Set("TE", "chunked")
	r.Header.Set("Trailer", "X-Foo")
	r.Header.Set("User-Agent", "test-agent/1.0")
	r.Header.Set("Origin", gateOrigin)
	r.Header.Set("Referer", gateOrigin+"/api/info")
	r.Header.Set("X-Keep-Me", "custom")

	rec := gateServe(h, r)
	gateWantStatus(t, rec, http.StatusOK, "sanitized GET")
	if up.hitCount() != 1 {
		t.Fatalf("upstream hits = %d, want 1", up.hitCount())
	}
	got := up.lastRequest(t)

	// Everything the browser must not smuggle is gone.
	for _, name := range []string{
		"Cookie", "Proxy-Authorization", "X-Forwarded-For", "X-Forwarded-Host",
		"X-Forwarded-Proto", "X-Forwarded-Port", "X-Forwarded-By",
		"X-Forwarded-Ssl", "Forwarded", "Connection", "Keep-Alive",
		"Proxy-Connection", "Te", "Trailer",
	} {
		if vals := got.header.Values(name); len(vals) != 0 {
			t.Errorf("upstream saw %s = %q, want stripped", name, vals)
		}
	}
	// Belt-and-braces: no X-Forwarded-* claim of any kind reached upstream,
	// so a future variant (X-Forwarded-ProtoBandwidth, -Via, ...) cannot slip
	// through a fixed list.
	for name := range got.header {
		if strings.HasPrefix(name, "X-Forwarded-") {
			t.Errorf("upstream saw %s = %q, want every X-Forwarded-* stripped", name, got.header.Values(name))
		}
	}
	// The injected credential is the only Authorization, even though the
	// client sent two Bearer values.
	auths := got.header.Values("Authorization")
	if len(auths) != 1 || auths[0] != expectedBasic(agentOpenCode, gateSecretPW) {
		t.Errorf("Authorization = %q, want exactly [%q]", auths, expectedBasic(agentOpenCode, gateSecretPW))
	}
	// The tuned transport adds no Accept-Encoding (DisableCompression).
	if vals := got.header.Values("Accept-Encoding"); len(vals) != 0 {
		t.Errorf("upstream saw Accept-Encoding = %q, want absent (DisableCompression)", vals)
	}
	// Legitimate headers and the request line survive.
	if v := got.header.Get("User-Agent"); v != "test-agent/1.0" {
		t.Errorf("User-Agent = %q, want test-agent/1.0", v)
	}
	if v := got.header.Get("Origin"); v != gateOrigin {
		t.Errorf("Origin = %q, want %q preserved", v, gateOrigin)
	}
	if v := got.header.Get("Referer"); v != gateOrigin+"/api/info" {
		t.Errorf("Referer = %q, want preserved", v)
	}
	if v := got.header.Get("X-Keep-Me"); v != "custom" {
		t.Errorf("X-Keep-Me = %q, want custom (unrelated headers pass through)", v)
	}
	if got.host != gateHostPort {
		t.Errorf("upstream Host = %q, want %q (r.Host preserved)", got.host, gateHostPort)
	}
	if got.method != http.MethodGet {
		t.Errorf("method = %q, want GET", got.method)
	}
	if got.target != target {
		t.Errorf("request target = %q, want byte-for-byte %q", got.target, target)
	}
}

// TestProxyRequestSanitizationPostBody pins method and body preservation
// through the same sanitization path (unsafe method, CSRF proof attached).
func TestProxyRequestSanitizationPostBody(t *testing.T) {
	up := newRecordingUpstream(t, nil)
	store := newFakeSessionStore(gateValidTok)
	h := NewHandler(gateCfg(up.url(), store))

	body := `{"title":"hello","nested":{"a":[1,2,3]},"unicode":"héllo ✓"}`
	r := httptest.NewRequest(http.MethodPost, "/api/session", strings.NewReader(body))
	r.Host = gateHostPort
	r.Header.Set("Cookie", gateCookie+"="+gateValidTok)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Origin", gateOrigin)
	r.Header.Set("Authorization", "Bearer evil")

	rec := gateServe(h, r)
	gateWantStatus(t, rec, http.StatusOK, "POST with proof")
	got := up.lastRequest(t)
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	if string(got.body) != body {
		t.Errorf("body = %q, want byte-for-byte %q", string(got.body), body)
	}
	if auths := got.header.Values("Authorization"); len(auths) != 1 || auths[0] != expectedBasic(agentOpenCode, gateSecretPW) {
		t.Errorf("Authorization = %q, want exactly the injected Basic", auths)
	}
	if vals := got.header.Values("Cookie"); len(vals) != 0 {
		t.Errorf("upstream saw Cookie = %q, want stripped", vals)
	}
}

// TestProxyCredentialInjection pins §1.5 step 6 / §1.6: the injected value
// is exactly Basic base64("opencode:"+password) — even for passwords with
// header-unfriendly characters — and every credential problem fails closed
// with a generic 502 before the dial.
func TestProxyCredentialInjection(t *testing.T) {
	t.Run("exact_basic_with_hostile_password", func(t *testing.T) {
		// Control characters, quotes, colons, slashes, and non-ASCII: base64
		// must make header injection impossible.
		pw := "p@ss:w/rd+uml\"'%&=? \n\tüml"
		up := newRecordingUpstream(t, nil)
		cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
		cfg.Credentials = func() (Credentials, error) {
			return Credentials{Agent: "opencode", OpenCodePassword: pw}, nil
		}
		h := NewHandler(cfg)
		rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "hostile password")
		got := up.lastRequest(t)
		auths := got.header.Values("Authorization")
		if len(auths) != 1 {
			t.Fatalf("Authorization values = %q, want exactly one", auths)
		}
		want := expectedBasic(agentOpenCode, pw)
		if auths[0] != want {
			t.Errorf("Authorization = %q, want %q", auths[0], want)
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(auths[0], "Basic "))
		if err != nil || string(decoded) != "opencode:"+pw {
			t.Errorf("decoded credential = %q, %v; want %q", string(decoded), err, "opencode:"+pw)
		}
	})

	t.Run("fail_closed_before_dial", func(t *testing.T) {
		cases := []struct {
			name string
			mut  func(*HandlerConfig)
		}{
			{"nil_credentials_func", func(c *HandlerConfig) { c.Credentials = nil }},
			{"credentials_error", func(c *HandlerConfig) {
				c.Credentials = func() (Credentials, error) {
					return Credentials{}, errors.New("env cache miss secret=SUPER-SECRET-VALUE at 127.0.0.1:1")
				}
			}},
			{"empty_password", func(c *HandlerConfig) {
				c.Credentials = func() (Credentials, error) {
					return Credentials{Agent: "opencode"}, nil
				}
			}},
			{"unknown_credentials_agent", func(c *HandlerConfig) {
				c.Credentials = func() (Credentials, error) {
					return Credentials{Agent: "banana", OpenCodePassword: "x"}, nil
				}
			}},
			{"empty_credentials_agent", func(c *HandlerConfig) {
				c.Credentials = func() (Credentials, error) {
					return Credentials{OpenCodePassword: "x"}, nil
				}
			}},
			{"wrong_case_credentials_agent", func(c *HandlerConfig) {
				c.Credentials = func() (Credentials, error) {
					return Credentials{Agent: "OpenCode", OpenCodePassword: "x"}, nil
				}
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				up := newRecordingUpstream(t, nil)
				lc := &logCapture{}
				cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
				tc.mut(&cfg)
				cfg.Logf = lc.Logf
				h := NewHandler(cfg)

				before := up.hitCount()
				rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
				gateWantStatus(t, rec, http.StatusBadGateway, tc.name)
				if up.hitCount() != before {
					t.Errorf("%s: upstream hits %d -> %d, want no dial", tc.name, before, up.hitCount())
				}
				body := rec.Body.String()
				if !strings.Contains(body, "The assistant did not answer.") {
					t.Errorf("%s: 502 body missing generic copy: %q", tc.name, body)
				}
				for _, leak := range []string{"SUPER-SECRET-VALUE", "env cache miss", up.url(), gateSecretPW} {
					if strings.Contains(body, leak) {
						t.Errorf("%s: 502 body leaks %q", tc.name, leak)
					}
				}
				lc.assertNoLeaks(t, "SUPER-SECRET-VALUE", "env cache miss", up.url(), gateSecretPW, gateValidTok)
			})
		}
	})

	t.Run("hermes_passes_through_without_injection_in_1.3", func(t *testing.T) {
		// The Hermes session jar owns hermes credential injection (Task
		// 1.4); until then a hermes handler proxies without injecting and
		// without requiring any credential field.
		up := newRecordingUpstream(t, nil)
		cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
		cfg.Agent = "hermes"
		cfg.Credentials = nil
		h := NewHandler(cfg)
		rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "hermes passthrough")
		got := up.lastRequest(t)
		if vals := got.header.Values("Authorization"); len(vals) != 0 {
			t.Errorf("hermes: upstream saw Authorization = %q, want no injection in 1.3", vals)
		}
		if vals := got.header.Values("Cookie"); len(vals) != 0 {
			t.Errorf("hermes: upstream saw Cookie = %q, want stripped", vals)
		}
	})
}

// TestProxyAuthChallenge pins §1.6: an upstream 401/403 challenge (with
// WWW-Authenticate) never reaches the browser. Safe methods get exactly one
// credential-cache reload + retry; unsafe methods are never replayed.
func TestProxyAuthChallenge(t *testing.T) {
	t.Run("safe_get_reloads_credentials_and_retries_once", func(t *testing.T) {
		// Simulated rotation: the password rotates server-side the moment
		// the first request arrives, so the proxy's cached credential is
		// stale. A single reload + retry must then land on 200.
		var currentPW atomic.Value
		currentPW.Store("pw-rotated-old")
		var firstHit atomic.Bool
		challenge := func(w http.ResponseWriter) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Secure Area"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"_tag":"UnauthorizedError","message":"Authentication required"}`)
		}
		up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			if firstHit.CompareAndSwap(false, true) {
				currentPW.Store("pw-rotated-new")
				challenge(w)
				return
			}
			want := expectedBasic(agentOpenCode, currentPW.Load().(string))
			if r.Header.Get("Authorization") != want {
				challenge(w)
				return
			}
			_, _ = io.WriteString(w, "authenticated-ok")
		})
		cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
		cfg.Credentials = func() (Credentials, error) {
			return Credentials{Agent: "opencode", OpenCodePassword: currentPW.Load().(string)}, nil
		}
		h := NewHandler(cfg)

		rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "GET after credential reload")
		if rec.Body.String() != "authenticated-ok" {
			t.Errorf("body = %q, want authenticated-ok", rec.Body.String())
		}
		if up.hitCount() != 2 {
			t.Errorf("upstream hits = %d, want exactly 2 (attempt + one retry)", up.hitCount())
		}
		if wa := rec.Header().Get("WWW-Authenticate"); wa != "" {
			t.Errorf("challenge header forwarded to browser: %q", wa)
		}
		if strings.Contains(rec.Body.String(), "UnauthorizedError") {
			t.Errorf("upstream 401 body forwarded: %q", rec.Body.String())
		}
		reqs := up.allRequests()
		if len(reqs) != 2 {
			t.Fatalf("recorded %d requests, want 2", len(reqs))
		}
		if got := reqs[0].header.Get("Authorization"); got != expectedBasic(agentOpenCode, "pw-rotated-old") {
			t.Errorf("attempt 1 Authorization = %q, want the pre-rotation credential", got)
		}
		if got := reqs[1].header.Get("Authorization"); got != expectedBasic(agentOpenCode, "pw-rotated-new") {
			t.Errorf("attempt 2 Authorization = %q, want the reloaded credential", got)
		}
	})

	t.Run("always_challenging_upstream_stops_after_one_retry", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method, func(t *testing.T) {
				up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("WWW-Authenticate", `Basic realm="Secure Area"`)
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"_tag":"UnauthorizedError","message":"Authentication required"}`)
				})
				h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
				rec := gateServe(h, gateRequest(method, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
				gateWantStatus(t, rec, http.StatusBadGateway, method+" after failed retry")
				if up.hitCount() != 2 {
					t.Errorf("upstream hits = %d, want exactly 2 (no retry loop)", up.hitCount())
				}
				body := rec.Body.String()
				if !strings.Contains(body, "The assistant did not answer.") {
					t.Errorf("body missing generic 502 copy: %q", body)
				}
				if strings.Contains(body, "UnauthorizedError") {
					t.Errorf("upstream challenge body forwarded: %q", body)
				}
				if wa := rec.Header().Get("WWW-Authenticate"); wa != "" {
					t.Errorf("challenge header forwarded: %q", wa)
				}
			})
		}
	})

	t.Run("forbidden_same_treatment_as_unauthorized", func(t *testing.T) {
		up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Secure Area"`)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "session rejected")
		})
		h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
		rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusBadGateway, "403 after failed retry")
		if up.hitCount() != 2 {
			t.Errorf("upstream hits = %d, want exactly 2", up.hitCount())
		}
		if strings.Contains(rec.Body.String(), "session rejected") {
			t.Errorf("403 body forwarded: %q", rec.Body.String())
		}
	})

	t.Run("unsafe_method_is_never_replayed", func(t *testing.T) {
		up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Secure Area"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"_tag":"UnauthorizedError"}`)
		})
		h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))

		body := `{"title":"must not be replayed"}`
		r := httptest.NewRequest(http.MethodPost, "/api/session", strings.NewReader(body))
		r.Host = gateHostPort
		r.Header.Set("Cookie", gateCookie+"="+gateValidTok)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Origin", gateOrigin)
		rec := gateServe(h, r)
		gateWantStatus(t, rec, http.StatusBadGateway, "POST challenge")
		if up.hitCount() != 1 {
			t.Errorf("upstream hits = %d, want exactly 1 (unsafe body must not be replayed)", up.hitCount())
		}
		reqs := up.allRequests()
		if len(reqs) != 1 || string(reqs[0].body) != body {
			t.Errorf("request/body accounting wrong: %+v", reqs)
		}
		if strings.Contains(rec.Body.String(), "UnauthorizedError") {
			t.Errorf("challenge body forwarded: %q", rec.Body.String())
		}
	})

	t.Run("upstream_500_passes_through_unchanged", func(t *testing.T) {
		// Only 401/403 are replaced; a real upstream error keeps its status
		// and body (the generic 502 is for dial failures and auth challenges).
		up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"boom"}`)
		})
		h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
		rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusInternalServerError, "upstream 500")
		if rec.Body.String() != `{"_tag":"InternalError","message":"boom"}` {
			t.Errorf("500 body replaced: %q", rec.Body.String())
		}
	})
}

// TestProxyErrorHandling pins the generic-502 contract and the log hygiene
// rule: logs carry sandbox ID, method, and error class only.
func TestProxyErrorHandling(t *testing.T) {
	t.Run("transport_failure_generic_502_and_clean_log", func(t *testing.T) {
		lc := &logCapture{}
		up := newRecordingUpstream(t, nil)
		cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
		cfg.Logf = lc.Logf
		h := NewHandler(cfg)
		up.shutdown()

		rec := gateServe(h, gateRequest(http.MethodGet, "/api/info?secret=q", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusBadGateway, "upstream down")
		body := rec.Body.String()
		if !strings.Contains(body, "The assistant did not answer.") {
			t.Errorf("502 body missing generic copy: %q", body)
		}
		for _, leak := range []string{"connection refused", up.url(), gateSecretPW, gateValidTok, "secret=q"} {
			if strings.Contains(body, leak) {
				t.Errorf("502 body leaks %q", leak)
			}
		}
		lines := lc.all()
		if len(lines) == 0 {
			t.Fatal("transport failure was not logged")
		}
		joined := strings.Join(lines, "\n")
		if !strings.Contains(joined, gateSandboxID) || !strings.Contains(joined, "GET") {
			t.Errorf("log missing sandbox/method context: %q", joined)
		}
		// The dial error string carries the upstream address; the log must
		// carry only the error class.
		lc.assertNoLeaks(t, up.url(), "connection refused", gateSecretPW, gateValidTok, "secret=q", "Authorization", "Basic ")
	})

	t.Run("auth_challenge_logs_carry_no_secrets", func(t *testing.T) {
		lc := &logCapture{}
		// A distinctive body so a leak is unambiguous: the word "challenge"
		// is legitimate log prose, but the body content must never appear.
		const body = "UPSTREAM-401-SECRET-BODY"
		up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Secure Area"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, body)
		})
		cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
		cfg.Logf = lc.Logf
		h := NewHandler(cfg)
		rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusBadGateway, "challenge")
		if up.hitCount() != 2 {
			t.Errorf("upstream hits = %d, want 2", up.hitCount())
		}
		if strings.Contains(rec.Body.String(), body) {
			t.Errorf("upstream 401 body forwarded to browser: %q", rec.Body.String())
		}
		joined := strings.Join(lc.all(), "\n")
		if !strings.Contains(joined, gateSandboxID) {
			t.Errorf("auth failure not logged with sandbox context: %q", joined)
		}
		// Logs carry sandbox ID + method + error class only: never the
		// password, session token, upstream URL, auth headers, or body.
		lc.assertNoLeaks(t, gateSecretPW, gateValidTok, up.url(), "Authorization", "Basic ", "WWW-Authenticate", body)
	})
}

// TestProxyTransportTuning pins §1.5 step 7: FlushInterval -1, no Director,
// and the tuned default transport (the production seam).
func TestProxyTransportTuning(t *testing.T) {
	up := newRecordingUpstream(t, nil)
	store := newFakeSessionStore(gateValidTok)

	h := NewHandler(gateCfg(up.url(), store)).(*handler)
	if h.proxy.Director != nil {
		t.Error("Director must not be set alongside Rewrite (Go rejects both)")
	}
	if h.proxy.Rewrite == nil {
		t.Error("Rewrite must be set")
	}
	if h.proxy.FlushInterval != -1 {
		t.Errorf("FlushInterval = %v, want -1 (flush every chunk for SSE)", h.proxy.FlushInterval)
	}
	tr, ok := h.proxy.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("default proxy transport = %T, want *http.Transport", h.proxy.Transport)
	}
	if !tr.DisableCompression {
		t.Error("DisableCompression must be true (no auto-decompress between upstream and browser)")
	}
	if tr.Proxy != nil {
		t.Error("Proxy must be nil (no proxy-from-environment)")
	}
	if tr.ResponseHeaderTimeout != 0 {
		t.Errorf("ResponseHeaderTimeout = %v, want 0 (agent turns can take long)", tr.ResponseHeaderTimeout)
	}
	if tr.IdleConnTimeout != 90*time.Second {
		t.Errorf("IdleConnTimeout = %v, want 90s", tr.IdleConnTimeout)
	}
	if tr.MaxIdleConnsPerHost != 32 {
		t.Errorf("MaxIdleConnsPerHost = %d, want 32", tr.MaxIdleConnsPerHost)
	}
	if tr.DialContext == nil {
		t.Error("DialContext must be set (2s dial timeout)")
	}
	if d := agentDialer(); d.Timeout != 2*time.Second {
		t.Errorf("agentDialer().Timeout = %v, want 2s", d.Timeout)
	}

	t.Run("config_transport_seam_respected", func(t *testing.T) {
		cfg := gateCfg(up.url(), store)
		cfg.Transport = dummyRoundTripper{}
		h2 := NewHandler(cfg).(*handler)
		if _, ok := h2.proxy.Transport.(dummyRoundTripper); !ok {
			t.Errorf("config Transport ignored: proxy transport = %T", h2.proxy.Transport)
		}
	})
}

// TestProxyBodyPassthrough pins §1.5 step 9: HTML/JS/JSON bodies pass
// byte-for-byte. The OpenCode UI's inline script is pinned by a CSP sha256
// hash (spike homebase-opencode.md §3), so any content mutation kills the UI.
func TestProxyBodyPassthrough(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{"html_with_pinned_script", "text/html", `<!DOCTYPE html>
<html><head>
<script>/* theme preload — the CSP sha256 pin dies on any mutation */</script>
</head><body onload="init()">hello &amp; bye &lt;world&gt;</body></html>`},
		{"javascript", "text/javascript", "const origin=location.origin;export async function t(){const r=await fetch('/api/event');return r.text()}\n//# sourceMappingURL=t.js.map"},
		{"json", "application/json", "{\"_tag\":\"Session\",\"data\":{\"id\":\"ses_01\",\"title\":\"héllo ✓\",\"nested\":null}}"},
		{"invalid_utf8", "application/octet-stream", string([]byte{0x00, 0x41, 0xff, 0xfe, 0x80, 0x0a, 0x1b, 0xc3, 0x28})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.body)
			})
			h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
			rec := gateServe(h, gateRequest(http.MethodGet, "/asset", gateHostPort, gateCookieHeader(gateValidTok)))
			gateWantStatus(t, rec, http.StatusOK, tc.name)
			if rec.Body.String() != tc.body {
				t.Errorf("body rewritten:\n got %q\nwant %q", rec.Body.String(), tc.body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != tc.contentType {
				t.Errorf("Content-Type = %q, want %q (passthrough)", ct, tc.contentType)
			}
		})
	}
}

// TestStreamingSSE is the spike-0.1 §6 pin: the first event must reach the
// client while the upstream is still blocked, then the second after release.
// Rationale note (spike caveat 2): Go also auto-flushes text/event-stream
// and unknown-length responses, so this tests the observable behavior, not
// merely the FlushInterval knob.
func TestStreamingSSE(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "data: one\n\n")
		flusher.Flush()
		<-release
		_, _ = io.WriteString(w, "data: two\n\n")
		flusher.Flush()
	}))
	t.Cleanup(up.Close)

	ln, port := listenLoopback(t)
	cfg := gateCfg(up.URL, newFakeSessionStore(gateValidTok))
	cfg.PublicPort = port
	h := NewHandler(cfg)
	srv := startLoopbackServer(t, ln, h)

	// Registered after the servers so cleanup runs releaseNow first (LIFO),
	// unblocking the upstream handler before any Close waits on it.
	t.Cleanup(releaseNow)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/event", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", gateCookie+"="+gateValidTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("SSE Content-Type = %q, want text/event-stream", ct)
	}

	// Event 1 must arrive while the upstream is still blocked.
	const firstLen = len("data: one\n\n")
	first := make(chan string, 1)
	go func() {
		buf := make([]byte, firstLen)
		n, err := io.ReadFull(resp.Body, buf)
		if err != nil {
			first <- fmt.Sprintf("ERR:%v", err)
			return
		}
		first <- string(buf[:n])
	}()
	select {
	case got := <-first:
		if got != "data: one\n\n" {
			t.Fatalf("first SSE event = %q, want %q", got, "data: one\n\n")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SSE event 1 did not arrive while the upstream was still blocked: the proxy buffered the stream")
	}

	releaseNow()
	rest := make(chan string, 1)
	go func() {
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			rest <- fmt.Sprintf("ERR:%v", err)
			return
		}
		rest <- string(b)
	}()
	select {
	case got := <-rest:
		if got != "data: two\n\n" {
			t.Fatalf("SSE after release = %q, want %q", got, "data: two\n\n")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SSE event 2 did not arrive after release")
	}
}

// TestStreamingPostBody pins request-body streaming through the proxy: each
// chunk the client writes must echo back before the next chunk is written,
// and a large response must survive byte-for-byte.
func TestStreamingPostBody(t *testing.T) {
	t.Run("request_body_streams_incrementally", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Full duplex: echo chunks while the request body is still
			// streaming. Without it net/http drains the unread request body
			// before the response headers go out (Issue 15527), which would
			// deadlock this test.
			if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
				http.Error(w, "full duplex unsupported", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			// Send the response headers now: the client's Do must return
			// while the request body is still being piped in.
			flusher.Flush()
			buf := make([]byte, 8192)
			for {
				n, err := r.Body.Read(buf)
				if n > 0 {
					if _, werr := w.Write(buf[:n]); werr != nil {
						return
					}
					flusher.Flush()
				}
				if err != nil {
					return
				}
			}
		}))
		t.Cleanup(up.Close)

		ln, port := listenLoopback(t)
		cfg := gateCfg(up.URL, newFakeSessionStore(gateValidTok))
		cfg.PublicPort = port
		h := NewHandler(cfg)
		// The handler server needs full duplex too: when the proxy writes
		// the echoed response headers, the server must not drain the still
		// streaming request body before doing so.
		srv := startLoopbackServer(t, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
				t.Errorf("enable full duplex on handler server: %v", err)
			}
			h.ServeHTTP(w, r)
		}))

		pr, pw := io.Pipe()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/echo", pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", gateCookie+"="+gateValidTok)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Origin", "http://127.0.0.1:"+strconv.Itoa(port))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("echo POST: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("echo status = %d, want 200", resp.StatusCode)
		}

		readN := func(n int, what string) []byte {
			t.Helper()
			type result struct {
				b   []byte
				err error
			}
			ch := make(chan result, 1)
			go func() {
				b := make([]byte, n)
				_, err := io.ReadFull(resp.Body, b)
				ch <- result{b, err}
			}()
			select {
			case r := <-ch:
				if r.err != nil {
					t.Fatalf("read %s: %v", what, r.err)
				}
				return r.b
			case <-time.After(5 * time.Second):
				t.Fatalf("%s did not arrive within 5s — the proxy buffered the stream", what)
				return nil
			}
		}

		// Writing chunk 1 and reading its echo BEFORE chunk 2 exists: a
		// buffering proxy deadlocks (times out) this test.
		if _, err := pw.Write([]byte("chunk-one")); err != nil {
			t.Fatalf("write chunk 1: %v", err)
		}
		if got := string(readN(9, "echo of chunk 1")); got != "chunk-one" {
			t.Fatalf("echo 1 = %q, want %q", got, "chunk-one")
		}
		if _, err := pw.Write([]byte("chunk-two")); err != nil {
			t.Fatalf("write chunk 2: %v", err)
		}
		if got := string(readN(9, "echo of chunk 2")); got != "chunk-two" {
			t.Fatalf("echo 2 = %q, want %q", got, "chunk-two")
		}
		if err := pw.Close(); err != nil {
			t.Fatalf("close pipe: %v", err)
		}
		rest, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read rest: %v", err)
		}
		if len(rest) != 0 {
			t.Errorf("expected EOF after pipe close, got %q", rest)
		}
	})

	t.Run("large_response_byte_for_byte", func(t *testing.T) {
		size := 4 << 20 // 4 MiB
		want := make([]byte, size)
		for i := range want {
			want[i] = byte(i*31 + 7)
		}
		up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(want)
		})
		h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
		rec := gateServe(h, gateRequest(http.MethodGet, "/big", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "large response")
		if rec.Body.Len() != size {
			t.Fatalf("large response length = %d, want %d", rec.Body.Len(), size)
		}
		got := rec.Body.Bytes()
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("large response differs at byte %d: %d != %d", i, got[i], want[i])
			}
		}
	})
}

// TestProxyWebSocketUpgrade pins the §1.5 WebSocket branch at the unit
// level: a valid same-origin upgrade is proxied to the fixed upstream as a
// 101 with bidirectional bytes, and the OpenCode credential is injected into
// the handshake. The cross-origin/missing-Origin 403 rejections are pinned by
// the 1.2 gate matrix; the live terminal-WS-through-the-framed-UI pin is
// Task 4.4's carry-over (spike homebase-opencode.md §5/§9 caveat 3).
func TestProxyWebSocketUpgrade(t *testing.T) {
	// Upstream: hijack the handshake and echo bytes back forever.
	up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				if _, werr := conn.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	})

	ln, port := listenLoopback(t)
	cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
	cfg.PublicPort = port
	h := NewHandler(cfg)
	srv := startLoopbackServer(t, ln, h)
	agentHost := srv.Listener.Addr().String()

	// Raw client: perform a real websocket-ish handshake over the connection.
	conn, err := net.Dial("tcp", agentHost)
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	handshake := "GET /api/pty HTTP/1.1\r\n" +
		"Host: " + agentHost + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Origin: http://" + agentHost + "\r\n" +
		"Cookie: " + gateCookie + "=" + gateValidTok + "\r\n" +
		"\r\n"
	if _, err := io.WriteString(conn, handshake); err != nil {
		t.Fatalf("write handshake: %v", err)
	}

	// Read the 101 status line + headers manually: http.ReadResponse is for
	// ordinary responses, and after a 101 the connection is in raw mode.
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.Contains(statusLine, "101") {
		t.Fatalf("status line = %q, want 101 Switching Protocols", statusLine)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	// Bidirectional bytes: send a frame, expect it echoed.
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(br, echo); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(echo) != "ping" {
		t.Errorf("echo = %q, want ping", echo)
	}

	// The handshake reached the upstream with the credential injected, the WS
	// headers intact, and the session cookie stripped.
	got := up.lastRequest(t)
	if auths := got.header.Values("Authorization"); len(auths) != 1 || auths[0] != expectedBasic(agentOpenCode, gateSecretPW) {
		t.Errorf("handshake Authorization = %q, want the injected Basic", auths)
	}
	if v := got.header.Get("Upgrade"); !strings.EqualFold(v, "websocket") {
		t.Errorf("handshake Upgrade = %q, want websocket", v)
	}
	if connVals := got.header.Values("Connection"); !slices.Contains(connVals, "Upgrade") {
		t.Errorf("handshake Connection = %q, want it to contain Upgrade", connVals)
	}
	if vals := got.header.Values("Cookie"); len(vals) != 0 {
		t.Errorf("handshake leaked Cookie = %q, want stripped", vals)
	}
}

// TestHeadersResponseSanitization pins §1.5 step 8: the response framing
// and security headers the browser must see, and the Location rewrite.
func TestHeadersResponseSanitization(t *testing.T) {
	t.Run("full_matrix", func(t *testing.T) {
		// Reserve the upstream port first so the responder can build the
		// hostile Location header before the server exists.
		ln, upPort := listenLoopback(t)
		upHost := net.JoinHostPort("127.0.0.1", strconv.Itoa(upPort))
		up := newRecordingUpstreamOn(t, ln, func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Add("X-Frame-Options", "DENY")
			h.Add("X-Frame-Options", "SAMEORIGIN")
			h.Add("Content-Security-Policy", "default-src 'self'; script-src 'self' 'sha256-DvjbVLSCqgtwL7bnRLffODAPpW63X4inV+gVnQBZwBw='; frame-ancestors 'self' https://evil.example")
			h.Add("Content-Security-Policy", "frame-ancestors 'none'")
			h.Set("Content-Security-Policy-Report-Only", "default-src 'none'; frame-ancestors 'none'; report-uri https://reports.example")
			h.Add("Set-Cookie", "as_session=hijack-attempt; Path=/")
			h.Add("Set-Cookie", "oc_locale=en")
			h.Set("X-Content-Type-Options", "something-else")
			h.Set("Referrer-Policy", "unsafe-url")
			h.Set("Location", "http://"+upHost+"/moved?x=1#frag")
			_, _ = io.WriteString(w, "body")
		})

		h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "sanitized response")
		hh := rec.Header()

		if vals := hh.Values("X-Frame-Options"); len(vals) != 0 {
			t.Errorf("X-Frame-Options forwarded: %q", vals)
		}
		// Upstream directives preserved (minus frame-ancestors), empty policy
		// dropped, and exactly one added panel policy — via Add, never Set.
		wantCSP := []string{
			"default-src 'self'; script-src 'self' 'sha256-DvjbVLSCqgtwL7bnRLffODAPpW63X4inV+gVnQBZwBw='",
			"frame-ancestors " + gatePanelOrigin,
		}
		if got := hh.Values("Content-Security-Policy"); !slices.Equal(got, wantCSP) {
			t.Errorf("Content-Security-Policy = %q, want %q", got, wantCSP)
		}
		if got := hh.Get("Content-Security-Policy-Report-Only"); got != "default-src 'none'; frame-ancestors 'none'; report-uri https://reports.example" {
			t.Errorf("Report-Only policy altered: %q", got)
		}
		if vals := hh.Values("Set-Cookie"); len(vals) != 0 {
			t.Errorf("Set-Cookie forwarded: %q", vals)
		}
		if got := hh.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := hh.Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("Referrer-Policy = %q, want same-origin", got)
		}
		if got := hh.Get("Location"); got != "http://"+gateHostPort+"/moved?x=1#frag" {
			t.Errorf("Location = %q, want the agent-origin rewrite", got)
		}
		if rec.Body.String() != "body" {
			t.Errorf("body = %q, want passthrough", rec.Body.String())
		}
	})

	t.Run("location_rewriting", func(t *testing.T) {
		cases := []struct {
			name     string
			host     string // browser-visible Host (agent origin)
			location string // upstream Location template, {UP} = upstream host:port
			want     string
		}{
			{"loopback_rewritten", gateHostPort, "http://{UP}/x?y=1#f", "http://" + gateHostPort + "/x?y=1#f"},
			{"relative_kept", gateHostPort, "/login?next=1", "/login?next=1"},
			{"protocol_relative_kept", gateHostPort, "//external.example:9999/x", "//external.example:9999/x"},
			{"external_kept", gateHostPort, "http://external.example:9999/x", "http://external.example:9999/x"},
			{"agent_origin_kept", gateHostPort, "http://" + gateHostPort + "/x", "http://" + gateHostPort + "/x"},
			{"empty_path", gateHostPort, "http://{UP}", "http://" + gateHostPort},
			{"userinfo_dropped", gateHostPort, "http://u:p@{UP}/x", "http://" + gateHostPort + "/x"},
			{"ipv6_agent", "[::1]:19090", "http://{UP}/x?y=1", "http://[::1]:19090/x?y=1"},
			{"unparseable_kept", gateHostPort, "http://[::1/x", "http://[::1/x"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ln, upPort := listenLoopback(t)
				upHost := net.JoinHostPort("127.0.0.1", strconv.Itoa(upPort))
				up := newRecordingUpstreamOn(t, ln, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", strings.ReplaceAll(tc.location, "{UP}", upHost))
					w.WriteHeader(http.StatusFound)
				})
				h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
				rec := gateServe(h, gateRequest(http.MethodGet, "/", tc.host, gateCookieHeader(gateValidTok)))
				gateWantStatus(t, rec, http.StatusFound, tc.name)
				if got := rec.Header().Get("Location"); got != tc.want {
					t.Errorf("Location = %q, want %q", got, tc.want)
				}
			})
		}
	})
}

// TestHeadersCSPDirectiveParsing pins the small CSP parser directly (the
// brief requires a tested parser, not a regex over the whole header). The
// frame-ancestors directive is matched by its first whitespace-delimited
// token, case-insensitively; every other directive survives byte-for-byte.
func TestHeadersCSPDirectiveParsing(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"whitespace_only", "   ", ""},
		{"only_frame_ancestors", "frame-ancestors 'self'", ""},
		{"only_frame_ancestors_padded", "  frame-ancestors   'none'  ", ""},
		{"ancestors_first", "frame-ancestors 'none'; default-src 'self'", " default-src 'self'"},
		{"ancestors_last", "default-src 'self'; frame-ancestors 'none'", "default-src 'self'"},
		{"ancestors_middle", "default-src 'self'; frame-ancestors 'self' https://evil; script-src 'x'", "default-src 'self'; script-src 'x'"},
		{"case_insensitive", "default-src 'self'; FRAME-ANCESTORS 'none'; Script-Src 'y'", "default-src 'self'; Script-Src 'y'"},
		{"mixed_case", "default-src 'self'; Frame-Ancestors 'none'", "default-src 'self'"},
		{"prefix_lookalikes_kept", "frame-src 'self'; x-frame-options 'DENY'; framed-ancestors-x 'y'", "frame-src 'self'; x-frame-options 'DENY'; framed-ancestors-x 'y'"},
		{"value_mentions_frame_ancestors", "require-trusted-types-for 'frame-ancestors'; default-src 'self'", "require-trusted-types-for 'frame-ancestors'; default-src 'self'"},
		{"no_space_separator", "default-src 'self';frame-ancestors 'none'", "default-src 'self'"},
		{"tab_separator", "default-src 'self';\tframe-ancestors 'none'", "default-src 'self'"},
		{"trailing_semicolon", "default-src 'self';", "default-src 'self'"},
		{"double_semicolon", "a;;b", "a;b"},
		{"all_dropped", "frame-ancestors 'none'; frame-ancestors 'self'", ""},
		{"unrelated_untouched", "default-src 'self'; script-src 'self' 'sha256-abc='", "default-src 'self'; script-src 'self' 'sha256-abc='"},
		{"frame_ancestors_no_value", "default-src 'self'; frame-ancestors", "default-src 'self'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripFrameAncestors(tc.in); got != tc.want {
				t.Errorf("stripFrameAncestors(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestHeadersSanitizeResponseUnit pins sanitizeUpstreamResponse directly with
// a hand-built response, so the header surgery is covered precisely (and the
// nil-header defensive branch cannot panic).
func TestHeadersSanitizeResponseUnit(t *testing.T) {
	t.Run("nil_header_is_defensive", func(t *testing.T) {
		sanitizeUpstreamResponse(&http.Response{}, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
	})

	t.Run("full_surgery", func(t *testing.T) {
		res := &http.Response{
			Header: http.Header{
				"X-Frame-Options":                     {"DENY", "SAMEORIGIN"},
				"Content-Security-Policy":             {"default-src 'self'; frame-ancestors 'none'", "frame-ancestors 'self'"},
				"Content-Security-Policy-Report-Only": {"default-src 'none'; frame-ancestors 'none'"},
				"Set-Cookie":                          {"a=1", "b=2"},
				"X-Content-Type-Options":              {"sniff"},
				"Referrer-Policy":                     {"unsafe-url"},
				"Location":                            {"http://127.0.0.1:9999/x?y=1#f"},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		h := res.Header

		if v := h.Values("X-Frame-Options"); len(v) != 0 {
			t.Errorf("X-Frame-Options = %q, want deleted", v)
		}
		wantCSP := []string{
			"default-src 'self'",
			"frame-ancestors http://panel.test:19091",
		}
		if got := h.Values("Content-Security-Policy"); !slices.Equal(got, wantCSP) {
			t.Errorf("Content-Security-Policy = %q, want %q", got, wantCSP)
		}
		if got := h.Get("Content-Security-Policy-Report-Only"); got != "default-src 'none'; frame-ancestors 'none'" {
			t.Errorf("Report-Only altered: %q", got)
		}
		if v := h.Values("Set-Cookie"); len(v) != 0 {
			t.Errorf("Set-Cookie = %q, want deleted", v)
		}
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := h.Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("Referrer-Policy = %q, want same-origin", got)
		}
		if got := h.Get("Location"); got != "http://agent.test:19090/x?y=1#f" {
			t.Errorf("Location = %q, want the agent-origin rewrite", got)
		}
	})

	t.Run("foreign_and_relative_locations_untouched", func(t *testing.T) {
		res := &http.Response{
			Header: http.Header{
				"Location": {"http://external.example:9/x"},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		if got := res.Header.Get("Location"); got != "http://external.example:9/x" {
			t.Errorf("foreign Location = %q, want untouched", got)
		}
	})
}
