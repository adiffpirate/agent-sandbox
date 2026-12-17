package agentproxy

import (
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

// Gate-test constants. The agent host/port mirror the production shape:
// the browser reaches http://<host>:<PublicPort>/ and the panel lives on
// http://<host>:<PanelPort>/.
const (
	gateCookie      = "as_session"
	gatePort        = 19090
	gatePanelPort   = 19091
	gateHost        = "127.0.0.1"
	gateHostPort    = "127.0.0.1:19090"
	gateOrigin      = "http://127.0.0.1:19090"
	gatePanelOrigin = "http://127.0.0.1:19091"
	gateSandboxID   = "sb-test-1"
	gateValidTok    = "tok-good"
	gateSecretPW    = "gate-secret-pw"
)

// fakeSessionStore records every token presented to Valid/Check and answers
// from a fixed accept set. "Expired"/"unknown" cookies are simply tokens the
// store does not accept.
type fakeSessionStore struct {
	mu         sync.Mutex
	accept     map[string]bool
	validCalls []string
	checkCalls []string
}

func newFakeSessionStore(accepted ...string) *fakeSessionStore {
	f := &fakeSessionStore{accept: make(map[string]bool)}
	for _, tok := range accepted {
		f.accept[tok] = true
	}
	return f
}

func (f *fakeSessionStore) Check(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkCalls = append(f.checkCalls, token)
	return f.accept[token]
}

func (f *fakeSessionStore) Valid(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.validCalls = append(f.validCalls, token)
	return f.accept[token]
}

func (f *fakeSessionStore) calls() (valid, check []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.validCalls), slices.Clone(f.checkCalls)
}

// recordedUpstreamRequest is the last request the counting upstream saw.
type recordedUpstreamRequest struct {
	method string
	path   string
	query  string
	host   string
}

// countingUpstream is an httptest upstream whose atomic hit counter must stay
// at zero for every rejected request (§1.5: every rejection happens before
// ReverseProxy.ServeHTTP).
type countingUpstream struct {
	mu       sync.Mutex
	srv      *httptest.Server
	hits     int64
	last     recordedUpstreamRequest
	closeOne sync.Once
}

func newCountingUpstream(t *testing.T) *countingUpstream {
	t.Helper()
	u := &countingUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&u.hits, 1)
		u.mu.Lock()
		u.last = recordedUpstreamRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, host: r.Host}
		u.mu.Unlock()
		_, _ = io.WriteString(w, "upstream-ok")
	}))
	t.Cleanup(u.shutdown)
	return u
}

func (u *countingUpstream) url() string { return u.srv.URL }

func (u *countingUpstream) hitCount() int64 { return atomic.LoadInt64(&u.hits) }

func (u *countingUpstream) lastRequest() recordedUpstreamRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.last
}

func (u *countingUpstream) shutdown() { u.closeOne.Do(u.srv.Close) }

func gateCfg(upstreamURL string, store SessionStore) HandlerConfig {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	return HandlerConfig{
		SandboxID:   gateSandboxID,
		Agent:       "opencode",
		PublicPort:  gatePort,
		UpstreamURL: upstreamURL,
		PanelPort:   gatePanelPort,
		CookieName:  gateCookie,
		Sessions:    store,
		Credentials: func() (Credentials, error) {
			return Credentials{Agent: "opencode", OpenCodePassword: gateSecretPW}, nil
		},
		// Test seams (unused by the 1.2 gates; pinned here so the shapes exist).
		Transport: nil,
		Now:       func() time.Time { return now },
	}
}

func gateRequest(method, target, host string, headers map[string]string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Host = host
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func gateCookieHeader(token string) map[string]string {
	return map[string]string{"Cookie": gateCookie + "=" + token}
}

func gateServe(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func gateWantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int, what string) {
	t.Helper()
	if rec.Code != want {
		body := rec.Body.String()
		if len(body) > 300 {
			body = body[:300] + "…"
		}
		t.Fatalf("%s: status = %d, want %d; body: %s", what, rec.Code, want, body)
	}
}

func gateWantNoDial(t *testing.T, up *countingUpstream, before int64, what string) {
	t.Helper()
	if after := up.hitCount(); after != before {
		t.Fatalf("%s: upstream hits %d -> %d, want zero dial on rejection", what, before, after)
	}
}

func gateWantStoreCalls(t *testing.T, f *fakeSessionStore, wantValid, wantCheck []string, what string) {
	t.Helper()
	valid, check := f.calls()
	if !slices.Equal(valid, wantValid) || !slices.Equal(check, wantCheck) {
		t.Fatalf("%s: store calls valid=%q check=%q, want valid=%q check=%q", what, valid, check, wantValid, wantCheck)
	}
}

// TestHandlerGate is the §1.5 fail-closed pipeline gate matrix. Every
// rejection case must leave the upstream hit counter untouched.
func TestHandlerGate(t *testing.T) {
	t.Run("session_gate_401_matrix", func(t *testing.T) {
		// Every method × path × cookie state without a valid session => 401,
		// zero upstream dials. The session gate runs before the CSRF gate, so
		// unsafe methods without a cookie are 401 (not 403).
		methods := []string{
			http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
			http.MethodPatch, http.MethodDelete, http.MethodOptions,
		}
		paths := []string{"/", "/api/info", "/api/auth/login", "/health", "/assets/app.js"}
		states := []struct{ name, header string }{
			{"no_cookie", ""},
			{"empty_cookie", gateCookie + "="},
			{"unknown_cookie", gateCookie + "=tok-unknown"},
			{"expired_cookie", gateCookie + "=tok-expired"},
		}
		for _, state := range states {
			t.Run(state.name, func(t *testing.T) {
				up := newCountingUpstream(t)
				store := newFakeSessionStore(gateValidTok)
				h := NewHandler(gateCfg(up.url(), store))
				for _, method := range methods {
					for _, path := range paths {
						var hdr map[string]string
						if state.header != "" {
							hdr = map[string]string{"Cookie": state.header}
						}
						before := up.hitCount()
						rec := gateServe(h, gateRequest(method, path, gateHostPort, hdr))
						gateWantStatus(t, rec, http.StatusUnauthorized, method+" "+path+" "+state.name)
						gateWantNoDial(t, up, before, method+" "+path+" "+state.name)
						if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
							t.Errorf("%s %s: Content-Type = %q, want text/html", method, path, ct)
						}
					}
				}
				valid, check := store.calls()
				total := len(valid) + len(check)
				switch state.name {
				case "no_cookie", "empty_cookie":
					if total != 0 {
						t.Errorf("%s: store must not be called without a token, got valid=%q check=%q", state.name, valid, check)
					}
				default:
					if total != len(methods)*len(paths) {
						t.Errorf("%s: store calls = %d, want one per request (%d)", state.name, total, len(methods)*len(paths))
					}
				}
			})
		}
	})

	t.Run("valid_cookie_reaches_upstream", func(t *testing.T) {
		up := newCountingUpstream(t)
		store := newFakeSessionStore(gateValidTok)
		h := NewHandler(gateCfg(up.url(), store))

		before := up.hitCount()
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "GET / with valid cookie")
		if up.hitCount() != before+1 {
			t.Fatalf("GET /: upstream hits = %d, want %d", up.hitCount(), before+1)
		}
		if rec.Body.String() != "upstream-ok" {
			t.Errorf("GET /: body = %q, want %q", rec.Body.String(), "upstream-ok")
		}
		last := up.lastRequest()
		if last.host != gateHostPort {
			t.Errorf("GET /: upstream saw Host %q, want %q preserved", last.host, gateHostPort)
		}

		// Query strings survive the gate unchanged.
		before = up.hitCount()
		rec = gateServe(h, gateRequest(http.MethodGet, "/api/info?since=7", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "GET /api/info?since=7")
		if up.hitCount() != before+1 {
			t.Fatalf("GET /api/info?since=7: upstream hits = %d, want %d", up.hitCount(), before+1)
		}
		if last := up.lastRequest(); last.path != "/api/info" || last.query != "since=7" {
			t.Errorf("GET /api/info?since=7: upstream saw path=%q query=%q", last.path, last.query)
		}

		// HEAD and OPTIONS need only the session (§1.5: CSRF applies to unsafe methods).
		for _, method := range []string{http.MethodHead, http.MethodOptions} {
			before = up.hitCount()
			rec = gateServe(h, gateRequest(method, "/", gateHostPort, gateCookieHeader(gateValidTok)))
			gateWantStatus(t, rec, http.StatusOK, method+" / with valid cookie, no proof headers")
			if up.hitCount() != before+1 {
				t.Errorf("%s /: upstream hits = %d, want %d", method, up.hitCount(), before+1)
			}
		}

		// Task 1.3: the OpenCode flow injects Basic auth from the credential
		// cache, so a nil Credentials function now fails closed with a generic
		// 502 before the dial (§1.5 step 6). The 1.2 "gates don't need creds"
		// control is superseded by the fail-closed contract.
		cfg := gateCfg(up.url(), store)
		cfg.Credentials = nil
		h2 := NewHandler(cfg)
		noDialBefore := up.hitCount()
		rec = gateServe(h2, gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusBadGateway, "nil Credentials fails closed")
		if up.hitCount() != noDialBefore {
			t.Errorf("nil Credentials: upstream hits %d -> %d, want no dial", noDialBefore, up.hitCount())
		}
	})

	t.Run("local_error_page_headers_and_copy", func(t *testing.T) {
		up := newCountingUpstream(t)
		store := newFakeSessionStore(gateValidTok)
		h := NewHandler(gateCfg(up.url(), store))

		// 401 page: local HTML, no-store, nosniff, panel link, no secrets.
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, nil))
		gateWantStatus(t, rec, http.StatusUnauthorized, "401 page")
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("401 Content-Type = %q", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("401 Cache-Control = %q, want no-store", cc)
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Errorf("401 X-Content-Type-Options = %q, want nosniff", nosniff)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "Your Homebase session ended. Sign in to open this assistant.") {
			t.Errorf("401 body missing session-ended copy: %q", body)
		}
		if !strings.Contains(body, `target="_top"`) || !strings.Contains(body, "/#/s/"+gateSandboxID) {
			t.Errorf("401 body missing target=_top panel link: %q", body)
		}
		if strings.Contains(body, up.url()) || strings.Contains(body, gateSecretPW) {
			t.Errorf("401 body leaks upstream URL or credential")
		}

		// 403 page: same header discipline, blocked copy.
		rec = gateServe(h, gateRequest(http.MethodPost, "/api/mutate", gateHostPort,
			map[string]string{"Cookie": gateCookie + "=" + gateValidTok, "Origin": "http://evil.example"}))
		gateWantStatus(t, rec, http.StatusForbidden, "403 page")
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("403 Cache-Control = %q, want no-store", cc)
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Errorf("403 X-Content-Type-Options = %q, want nosniff", nosniff)
		}
		body = rec.Body.String()
		if !strings.Contains(body, "This request was blocked for your safety.") {
			t.Errorf("403 body missing blocked copy: %q", body)
		}
	})

	t.Run("csrf_unsafe_methods", func(t *testing.T) {
		// The verified ten-case matrix from spike homebase-browser.md §4 plus
		// the lying-pair strengthening of §1.5 step 4. Valid session throughout:
		// these cases isolate the CSRF gate.
		cases := []struct {
			name    string
			headers map[string]string
			want    int
		}{
			{"case1_same_origin_pair", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": gateOrigin,
			}, http.StatusOK},
			{"case2_sfs_without_origin_fail_closed", map[string]string{
				"Sec-Fetch-Site": "same-origin",
			}, http.StatusForbidden},
			{"case3_origin_only_hostname_shape", map[string]string{
				"Origin": gateOrigin,
			}, http.StatusOK},
			{"case4_lying_pair", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": "http://evil.example",
			}, http.StatusForbidden},
			{"case5_sibling_same_site", map[string]string{
				"Sec-Fetch-Site": "same-site", "Origin": gatePanelOrigin,
			}, http.StatusForbidden},
			{"case6_external_cross_site", map[string]string{
				"Sec-Fetch-Site": "cross-site", "Origin": "http://external.test:9091",
			}, http.StatusForbidden},
			{"case7_sibling_no_sfs", map[string]string{
				"Origin": gatePanelOrigin,
			}, http.StatusForbidden},
			{"case9_form_post", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": gateOrigin, "Sec-Fetch-Dest": "iframe",
			}, http.StatusOK},
			{"weird_sfs_wrong_case", map[string]string{
				"Sec-Fetch-Site": "Same-Origin", "Origin": gateOrigin,
			}, http.StatusForbidden},
			{"sfs_none_with_exact_origin", map[string]string{
				"Sec-Fetch-Site": "none", "Origin": gateOrigin,
			}, http.StatusForbidden},
			{"origin_wrong_port", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": gatePanelOrigin,
			}, http.StatusForbidden},
			{"origin_wrong_scheme", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": "https://127.0.0.1:19090",
			}, http.StatusForbidden},
			{"origin_with_path", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": gateOrigin + "/some/path",
			}, http.StatusForbidden},
			{"origin_without_port", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": "http://127.0.0.1",
			}, http.StatusForbidden},
			{"origin_garbage", map[string]string{
				"Sec-Fetch-Site": "same-origin", "Origin": "not a url",
			}, http.StatusForbidden},
			{"no_proof_at_all", map[string]string{}, http.StatusForbidden},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				up := newCountingUpstream(t)
				store := newFakeSessionStore(gateValidTok)
				h := NewHandler(gateCfg(up.url(), store))
				hdr := map[string]string{"Cookie": gateCookie + "=" + gateValidTok}
				for k, v := range tc.headers {
					hdr[k] = v
				}
				before := up.hitCount()
				rec := gateServe(h, gateRequest(http.MethodPost, "/api/mutate", gateHostPort, hdr))
				gateWantStatus(t, rec, tc.want, tc.name)
				if tc.want == http.StatusForbidden {
					gateWantNoDial(t, up, before, tc.name)
				} else if up.hitCount() != before+1 {
					t.Fatalf("%s: upstream hits = %d, want %d", tc.name, up.hitCount(), before+1)
				}
			})
		}

		// Every unsafe method gets the same treatment (unsafe = anything not
		// GET/HEAD/OPTIONS).
		for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodTrace, "FOO"} {
			t.Run("method_"+method, func(t *testing.T) {
				up := newCountingUpstream(t)
				store := newFakeSessionStore(gateValidTok)
				h := NewHandler(gateCfg(up.url(), store))

				before := up.hitCount()
				rec := gateServe(h, gateRequest(method, "/api/mutate", gateHostPort, gateCookieHeader(gateValidTok)))
				gateWantStatus(t, rec, http.StatusForbidden, method+" without proof")
				gateWantNoDial(t, up, before, method+" without proof")

				before = up.hitCount()
				rec = gateServe(h, gateRequest(method, "/api/mutate", gateHostPort, map[string]string{
					"Cookie":         gateCookie + "=" + gateValidTok,
					"Sec-Fetch-Site": "same-origin",
					"Origin":         gateOrigin,
				}))
				gateWantStatus(t, rec, http.StatusOK, method+" with same-origin proof")
				if up.hitCount() != before+1 {
					t.Fatalf("%s with proof: upstream hits = %d, want %d", method, up.hitCount(), before+1)
				}
			})
		}
	})

	t.Run("csrf_case_insensitive_host", func(t *testing.T) {
		up := newCountingUpstream(t)
		store := newFakeSessionStore(gateValidTok)
		h := NewHandler(gateCfg(up.url(), store))
		// Origin host comparison is case-insensitive; the port must still match
		// PublicPort exactly.
		rec := gateServe(h, gateRequest(http.MethodPost, "/api/mutate", "agent.test:19090", map[string]string{
			"Cookie":         gateCookie + "=" + gateValidTok,
			"Sec-Fetch-Site": "same-origin",
			"Origin":         "http://AGENT.test:19090",
		}))
		gateWantStatus(t, rec, http.StatusOK, "case-insensitive Origin host")
	})

	t.Run("websocket_upgrade", func(t *testing.T) {
		// Spike homebase-browser.md §3 row 9: WS upgrades carry Origin but
		// never Sec-Fetch-*. The WS rule is therefore Origin-match only.
		ws := map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}
		cases := []struct {
			name    string
			headers map[string]string
			want    int
		}{
			{"valid_origin_no_secfetch", map[string]string{"Origin": gateOrigin}, http.StatusOK},
			{"foreign_origin", map[string]string{"Origin": "http://evil.example"}, http.StatusForbidden},
			{"missing_origin", map[string]string{}, http.StatusForbidden},
			{"origin_plus_same_origin_sfs", map[string]string{"Origin": gateOrigin, "Sec-Fetch-Site": "same-origin"}, http.StatusOK},
			{"origin_plus_cross_site_sfs", map[string]string{"Origin": gateOrigin, "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				up := newCountingUpstream(t)
				store := newFakeSessionStore(gateValidTok)
				h := NewHandler(gateCfg(up.url(), store))
				hdr := map[string]string{"Cookie": gateCookie + "=" + gateValidTok}
				for k, v := range ws {
					hdr[k] = v
				}
				for k, v := range tc.headers {
					hdr[k] = v
				}
				before := up.hitCount()
				rec := gateServe(h, gateRequest(http.MethodGet, "/ws", gateHostPort, hdr))
				gateWantStatus(t, rec, tc.want, tc.name)
				if tc.want == http.StatusForbidden {
					gateWantNoDial(t, up, before, tc.name)
				} else if up.hitCount() != before+1 {
					t.Fatalf("%s: upstream hits = %d, want %d", tc.name, up.hitCount(), before+1)
				}
			})
		}

		t.Run("no_cookie_is_401_before_ws_proof", func(t *testing.T) {
			up := newCountingUpstream(t)
			store := newFakeSessionStore(gateValidTok)
			h := NewHandler(gateCfg(up.url(), store))
			hdr := map[string]string{"Origin": gateOrigin}
			for k, v := range ws {
				hdr[k] = v
			}
			before := up.hitCount()
			rec := gateServe(h, gateRequest(http.MethodGet, "/ws", gateHostPort, hdr))
			gateWantStatus(t, rec, http.StatusUnauthorized, "WS without session")
			gateWantNoDial(t, up, before, "WS without session")
		})

		t.Run("multi_token_connection_header", func(t *testing.T) {
			up := newCountingUpstream(t)
			store := newFakeSessionStore(gateValidTok)
			h := NewHandler(gateCfg(up.url(), store))
			rec := gateServe(h, gateRequest(http.MethodGet, "/ws", gateHostPort, map[string]string{
				"Cookie":     gateCookie + "=" + gateValidTok,
				"Connection": "keep-alive, Upgrade",
				"Upgrade":    "websocket",
				"Origin":     gateOrigin,
			}))
			gateWantStatus(t, rec, http.StatusOK, "Connection: keep-alive, Upgrade")
		})

		t.Run("ordinary_get_ignores_ws_rule", func(t *testing.T) {
			// An ordinary GET without upgrade headers is session-only: even
			// foreign Sec-Fetch-Site/Origin headers do not trigger the CSRF
			// or WS gate (§1.5 step 4).
			up := newCountingUpstream(t)
			store := newFakeSessionStore(gateValidTok)
			h := NewHandler(gateCfg(up.url(), store))
			before := up.hitCount()
			rec := gateServe(h, gateRequest(http.MethodGet, "/api/info", gateHostPort, map[string]string{
				"Cookie":         gateCookie + "=" + gateValidTok,
				"Sec-Fetch-Site": "cross-site",
				"Origin":         "http://evil.example",
			}))
			gateWantStatus(t, rec, http.StatusOK, "ordinary GET with foreign headers")
			if up.hitCount() != before+1 {
				t.Fatalf("ordinary GET: upstream hits = %d, want %d", up.hitCount(), before+1)
			}
		})

		t.Run("head_with_upgrade_headers_is_not_ws", func(t *testing.T) {
			// The WS rule is defined for GET upgrades only; HEAD stays a safe
			// method and needs only the session.
			up := newCountingUpstream(t)
			store := newFakeSessionStore(gateValidTok)
			h := NewHandler(gateCfg(up.url(), store))
			hdr := map[string]string{"Cookie": gateCookie + "=" + gateValidTok, "Origin": "http://evil.example"}
			for k, v := range ws {
				hdr[k] = v
			}
			before := up.hitCount()
			rec := gateServe(h, gateRequest(http.MethodHead, "/ws", gateHostPort, hdr))
			gateWantStatus(t, rec, http.StatusOK, "HEAD + upgrade headers")
			if up.hitCount() != before+1 {
				t.Fatalf("HEAD + upgrade headers: upstream hits = %d, want %d", up.hitCount(), before+1)
			}
		})
	})

	t.Run("host_validation", func(t *testing.T) {
		cases := []struct {
			name string
			host string
			want int
		}{
			{"wrong_port", "127.0.0.1:19091", http.StatusBadRequest},
			{"missing_port", "127.0.0.1", http.StatusBadRequest},
			{"empty_host", "", http.StatusBadRequest},
			{"empty_hostname", ":19090", http.StatusBadRequest},
			{"too_many_colons", "agent.test:19090:1", http.StatusBadRequest},
			{"scheme_form_host", "http://127.0.0.1:19090", http.StatusBadRequest},
			{"port_out_of_range", "127.0.0.1:70000", http.StatusBadRequest},
			{"garbage", "::::", http.StatusBadRequest},
			{"hostname_valid", "agent.test:19090", http.StatusOK},
			{"ipv6_valid", "[::1]:19090", http.StatusOK},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				up := newCountingUpstream(t)
				store := newFakeSessionStore(gateValidTok)
				h := NewHandler(gateCfg(up.url(), store))
				before := up.hitCount()
				rec := gateServe(h, gateRequest(http.MethodGet, "/", tc.host, gateCookieHeader(gateValidTok)))
				gateWantStatus(t, rec, tc.want, tc.name)
				if tc.want == http.StatusBadRequest {
					gateWantNoDial(t, up, before, tc.name)
					if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
						t.Errorf("%s: Content-Type = %q, want text/plain (§1.5 step 1)", tc.name, ct)
					}
				} else if up.hitCount() != before+1 {
					t.Fatalf("%s: upstream hits = %d, want %d", tc.name, up.hitCount(), before+1)
				}
				if tc.name == "ipv6_valid" {
					if last := up.lastRequest(); last.host != "[::1]:19090" {
						t.Errorf("ipv6_valid: upstream saw Host %q, want [::1]:19090", last.host)
					}
				}
			})
		}

		t.Run("host_gate_precedes_session_and_csrf", func(t *testing.T) {
			// Wrong port + no cookie + no CSRF proof => 400, not 401/403.
			up := newCountingUpstream(t)
			store := newFakeSessionStore(gateValidTok)
			h := NewHandler(gateCfg(up.url(), store))
			before := up.hitCount()
			rec := gateServe(h, gateRequest(http.MethodPost, "/api/mutate", "127.0.0.1:19091", nil))
			gateWantStatus(t, rec, http.StatusBadRequest, "wrong port, no cookie")
			gateWantNoDial(t, up, before, "wrong port, no cookie")
			if valid, check := store.calls(); len(valid)+len(check) != 0 {
				t.Errorf("host gate must precede the session gate; store called valid=%q check=%q", valid, check)
			}
		})
	})

	t.Run("bookmark_redirect", func(t *testing.T) {
		docNone := map[string]string{"Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "none"}
		cases := []struct {
			name     string
			method   string
			host     string
			sandbox  string
			headers  map[string]string
			cookie   bool
			want     int
			location string
		}{
			{"bookmark_no_session", http.MethodGet, gateHostPort, gateSandboxID, docNone, false,
				http.StatusFound, gatePanelOrigin + "/#/s/" + gateSandboxID + "/assistant"},
			{"bookmark_with_session", http.MethodGet, gateHostPort, gateSandboxID, docNone, true,
				http.StatusFound, gatePanelOrigin + "/#/s/" + gateSandboxID + "/assistant"},
			{"iframe_same_site_goes_to_session_gate", http.MethodGet, gateHostPort, gateSandboxID,
				map[string]string{"Sec-Fetch-Dest": "iframe", "Sec-Fetch-Site": "same-site"}, false,
				http.StatusUnauthorized, ""},
			{"iframe_same_origin_goes_to_session_gate", http.MethodGet, gateHostPort, gateSandboxID,
				map[string]string{"Sec-Fetch-Dest": "iframe", "Sec-Fetch-Site": "same-origin"}, false,
				http.StatusUnauthorized, ""},
			{"none_without_dest", http.MethodGet, gateHostPort, gateSandboxID,
				map[string]string{"Sec-Fetch-Site": "none"}, false,
				http.StatusUnauthorized, ""},
			{"dest_without_none", http.MethodGet, gateHostPort, gateSandboxID,
				map[string]string{"Sec-Fetch-Dest": "document"}, false,
				http.StatusUnauthorized, ""},
			{"post_is_not_redirected", http.MethodPost, gateHostPort, gateSandboxID, docNone, false,
				http.StatusUnauthorized, ""},
			{"ipv6_redirect", http.MethodGet, "[::1]:19090", gateSandboxID, docNone, false,
				http.StatusFound, "http://[::1]:19091/#/s/" + gateSandboxID + "/assistant"},
			{"sandbox_id_escaped", http.MethodGet, gateHostPort, "a b/c#d", docNone, false,
				http.StatusFound, gatePanelOrigin + "/#/s/a%20b%2Fc%23d/assistant"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				up := newCountingUpstream(t)
				store := newFakeSessionStore(gateValidTok)
				cfg := gateCfg(up.url(), store)
				cfg.SandboxID = tc.sandbox
				h := NewHandler(cfg)
				hdr := map[string]string{}
				for k, v := range tc.headers {
					hdr[k] = v
				}
				if tc.cookie {
					hdr["Cookie"] = gateCookie + "=" + gateValidTok
				}
				before := up.hitCount()
				rec := gateServe(h, gateRequest(tc.method, "/", tc.host, hdr))
				gateWantStatus(t, rec, tc.want, tc.name)
				if tc.want == http.StatusFound {
					if got := rec.Header().Get("Location"); got != tc.location {
						t.Errorf("%s: Location = %q, want %q", tc.name, got, tc.location)
					}
					gateWantNoDial(t, up, before, tc.name)
					// The redirect happens before the session check: the store
					// must not be touched at all.
					gateWantStoreCalls(t, store, nil, nil, tc.name+" redirect before session")
				} else {
					gateWantNoDial(t, up, before, tc.name)
				}
			})
		}
	})

	t.Run("session_check_selection", func(t *testing.T) {
		// §1.3/§1.5 step 3: Valid only for qualifying document GETs (or GET /
		// with no Sec-Fetch-Dest), Check everywhere else. The fake store records
		// which method saw the token.
		cases := []struct {
			name      string
			method    string
			path      string
			headers   map[string]string
			cookie    string
			wantValid bool
			wantCheck bool
			want      int
		}{
			{"document_get_uses_valid", http.MethodGet, "/api/info",
				map[string]string{"Sec-Fetch-Dest": "document"}, gateValidTok, true, false, http.StatusOK},
			{"root_get_no_dest_uses_valid", http.MethodGet, "/", nil, gateValidTok, true, false, http.StatusOK},
			{"api_get_no_dest_uses_check", http.MethodGet, "/api/info", nil, gateValidTok, false, true, http.StatusOK},
			{"script_dest_uses_check", http.MethodGet, "/_assets/app.js",
				map[string]string{"Sec-Fetch-Dest": "script"}, gateValidTok, false, true, http.StatusOK},
			{"iframe_dest_uses_check", http.MethodGet, "/",
				map[string]string{"Sec-Fetch-Dest": "iframe", "Sec-Fetch-Site": "same-site"}, gateValidTok, false, true, http.StatusOK},
			{"head_document_uses_check", http.MethodHead, "/",
				map[string]string{"Sec-Fetch-Dest": "document"}, gateValidTok, false, true, http.StatusOK},
			{"post_uses_check", http.MethodPost, "/api/mutate",
				map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": gateOrigin}, gateValidTok, false, true, http.StatusOK},
			{"options_uses_check", http.MethodOptions, "/", nil, gateValidTok, false, true, http.StatusOK},
			{"unknown_token_document_uses_valid", http.MethodGet, "/",
				map[string]string{"Sec-Fetch-Dest": "document"}, "tok-unknown", true, false, http.StatusUnauthorized},
			{"unknown_token_api_uses_check", http.MethodGet, "/api/info", nil, "tok-unknown", false, true, http.StatusUnauthorized},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				up := newCountingUpstream(t)
				store := newFakeSessionStore(gateValidTok)
				h := NewHandler(gateCfg(up.url(), store))
				hdr := map[string]string{}
				for k, v := range tc.headers {
					hdr[k] = v
				}
				if tc.cookie != "" {
					hdr["Cookie"] = gateCookie + "=" + tc.cookie
				}
				rec := gateServe(h, gateRequest(tc.method, tc.path, gateHostPort, hdr))
				gateWantStatus(t, rec, tc.want, tc.name)
				var wantValid, wantCheck []string
				if tc.wantValid {
					wantValid = []string{tc.cookie}
				}
				if tc.wantCheck {
					wantCheck = []string{tc.cookie}
				}
				gateWantStoreCalls(t, store, wantValid, wantCheck, tc.name)
			})
		}

		t.Run("redirect_and_no_cookie_never_touch_store", func(t *testing.T) {
			up := newCountingUpstream(t)
			store := newFakeSessionStore(gateValidTok)
			h := NewHandler(gateCfg(up.url(), store))
			rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort,
				map[string]string{"Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "none"}))
			gateWantStatus(t, rec, http.StatusFound, "redirect")
			rec = gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, nil))
			gateWantStatus(t, rec, http.StatusUnauthorized, "no cookie")
			gateWantStoreCalls(t, store, nil, nil, "store untouched")
		})
	})

	t.Run("absolute_form_rejected", func(t *testing.T) {
		// This is not an open forward proxy (§1.5 step 5): absolute-form
		// request targets are refused with 400 even when the Host is valid.
		up := newCountingUpstream(t)
		store := newFakeSessionStore(gateValidTok)
		h := NewHandler(gateCfg(up.url(), store))
		r := httptest.NewRequest(http.MethodGet, "http://evil.example/api", nil)
		r.Host = gateHostPort
		r.Header.Set("Cookie", gateCookie+"="+gateValidTok)
		before := up.hitCount()
		rec := gateServe(h, r)
		gateWantStatus(t, rec, http.StatusBadRequest, "absolute-form request")
		gateWantNoDial(t, up, before, "absolute-form request")
	})

	t.Run("upstream_down_502", func(t *testing.T) {
		// A stopped sandbox must answer a session-gated 502 without leaking
		// dial errors (Task 1.3 owns the full contract; the shape is pinned).
		up := newCountingUpstream(t)
		store := newFakeSessionStore(gateValidTok)
		h := NewHandler(gateCfg(up.url(), store))
		up.shutdown()
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusBadGateway, "upstream down")
		body := rec.Body.String()
		if !strings.Contains(body, "The assistant did not answer.") {
			t.Errorf("502 body missing generic copy: %q", body)
		}
		if strings.Contains(body, "connection refused") || strings.Contains(body, up.url()) {
			t.Errorf("502 body leaks dial error or upstream URL: %q", body)
		}
	})
}

// TestHandlerInvalidConfig pins the closed-handler contract: an invalid
// HandlerConfig yields a handler that answers 503 to everything and never
// dials upstream or touches the session store.
func TestHandlerInvalidConfig(t *testing.T) {
	invalidCases := []struct {
		name   string
		mutate func(*HandlerConfig)
	}{
		{"nil_sessions", func(c *HandlerConfig) { c.Sessions = nil }},
		{"empty_cookie_name", func(c *HandlerConfig) { c.CookieName = "" }},
		{"public_port_zero", func(c *HandlerConfig) { c.PublicPort = 0 }},
		{"public_port_negative", func(c *HandlerConfig) { c.PublicPort = -1 }},
		{"public_port_too_large", func(c *HandlerConfig) { c.PublicPort = 70000 }},
		{"panel_port_zero", func(c *HandlerConfig) { c.PanelPort = 0 }},
		{"panel_port_too_large", func(c *HandlerConfig) { c.PanelPort = 65536 }},
		{"agent_empty", func(c *HandlerConfig) { c.Agent = "" }},
		{"agent_unknown", func(c *HandlerConfig) { c.Agent = "claude" }},
		{"agent_wrong_case", func(c *HandlerConfig) { c.Agent = "OpenCode" }},
		{"upstream_empty", func(c *HandlerConfig) { c.UpstreamURL = "" }},
		{"upstream_garbage", func(c *HandlerConfig) { c.UpstreamURL = "://bad" }},
		{"upstream_wrong_scheme", func(c *HandlerConfig) { c.UpstreamURL = "ftp://127.0.0.1:9090" }},
		{"upstream_non_loopback", func(c *HandlerConfig) { c.UpstreamURL = "http://10.1.2.3:9090" }},
		{"upstream_host_not_ip", func(c *HandlerConfig) { c.UpstreamURL = "http://localhost:9090" }},
		{"upstream_no_port", func(c *HandlerConfig) { c.UpstreamURL = "http://127.0.0.1" }},
		{"upstream_port_out_of_range", func(c *HandlerConfig) { c.UpstreamURL = "http://127.0.0.1:99999" }},
		{"upstream_userinfo", func(c *HandlerConfig) { c.UpstreamURL = "http://u:p@127.0.0.1:9090" }},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			up := newCountingUpstream(t)
			store := newFakeSessionStore(gateValidTok)
			cfg := gateCfg(up.url(), store)
			tc.mutate(&cfg)
			var logs []string
			cfg.Logf = func(s string) { logs = append(logs, s) }

			h := NewHandler(cfg)
			requests := []*http.Request{
				gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)),
				gateRequest(http.MethodPost, "/api/mutate", gateHostPort, map[string]string{
					"Cookie":         gateCookie + "=" + gateValidTok,
					"Sec-Fetch-Site": "same-origin",
					"Origin":         gateOrigin,
				}),
				gateRequest(http.MethodOptions, "/", "example.com", nil),
				gateRequest(http.MethodGet, "/", "", nil),
			}
			for i, r := range requests {
				before := up.hitCount()
				rec := gateServe(h, r)
				gateWantStatus(t, rec, http.StatusServiceUnavailable, tc.name+" request "+string(rune('A'+i)))
				gateWantNoDial(t, up, before, tc.name)
				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Errorf("%s: Cache-Control = %q, want no-store", tc.name, cc)
				}
				if strings.Contains(rec.Body.String(), up.url()) {
					t.Errorf("%s: 503 body leaks the upstream URL", tc.name)
				}
			}
			if valid, check := store.calls(); len(valid)+len(check) != 0 {
				t.Errorf("%s: closed handler touched the store: valid=%q check=%q", tc.name, valid, check)
			}
			if len(logs) == 0 {
				t.Errorf("%s: invalid config must be logged once at construction", tc.name)
			}
			for _, l := range logs {
				if strings.Contains(l, up.url()) || strings.Contains(l, gateValidTok) || strings.Contains(l, gateSecretPW) {
					t.Errorf("%s: construction log leaks secrets: %q", tc.name, l)
				}
			}
		})
	}

	t.Run("boundary_ports_are_valid", func(t *testing.T) {
		up := newCountingUpstream(t)
		store := newFakeSessionStore(gateValidTok)
		cfg := gateCfg(up.url(), store)
		cfg.PublicPort, cfg.PanelPort = 65535, 1
		h := NewHandler(cfg)
		rec := gateServe(h, gateRequest(http.MethodGet, "/", "127.0.0.1:65535", gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "PublicPort 65535 / PanelPort 1")

		cfg2 := gateCfg(up.url(), store)
		cfg2.PublicPort, cfg2.PanelPort = 1, 65535
		h2 := NewHandler(cfg2)
		rec = gateServe(h2, gateRequest(http.MethodGet, "/", "127.0.0.1:1", gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "PublicPort 1 / PanelPort 65535")
	})

	t.Run("hermes_agent_is_valid", func(t *testing.T) {
		// Task 1.4: "hermes" remains a valid agent identity, but a hermes
		// handler now needs hermes credentials and a working session jar —
		// the counting upstream cannot answer the login, so the happy path
		// is pinned through the hermes fake (hermes_test.go).
		f := newHermesFake(t)
		h := NewHandler(hermesCfg(t, f, nil))
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusOK, "agent hermes")
		if got := f.loginCount(); got != 1 {
			t.Errorf("logins = %d, want 1 (lazy login on the first request)", got)
		}
	})
}

// TestErrorPageRendering pins the local error renderer: html/template
// escaping, header discipline, and the XSS fixture from the repo's browser
// suite.
func TestErrorPageRendering(t *testing.T) {
	t.Run("hostile_template_data_is_escaped", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeErrorPage(rec, HandlerConfig{SandboxID: gateSandboxID}, http.StatusForbidden, errorPageData{
			Title:     "<script>alert(1)</script>",
			Message:   `"><img src=x onerror=alert(1)>`,
			LinkURL:   "javascript:alert(1)",
			LinkLabel: "<b onclick=alert(2)>click</b>",
		})
		body := rec.Body.String()
		if strings.Contains(body, "<script>") || strings.Contains(body, "<img") || strings.Contains(body, "<b ") {
			t.Errorf("hostile data not escaped: %q", body)
		}
		if !strings.Contains(body, "&lt;script&gt;") {
			t.Errorf("escaped title missing: %q", body)
		}
		if strings.Contains(body, "javascript:") {
			t.Errorf("javascript: URL survived href filtering: %q", body)
		}
	})

	t.Run("sandbox_id_xss_fixture", func(t *testing.T) {
		up := newCountingUpstream(t)
		store := newFakeSessionStore(gateValidTok)
		cfg := gateCfg(up.url(), store)
		cfg.SandboxID = "<img src=x onerror=alert(1)>"
		h := NewHandler(cfg)
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, nil))
		gateWantStatus(t, rec, http.StatusUnauthorized, "xss fixture sandbox id")
		body := rec.Body.String()
		if strings.Contains(body, "<img") {
			t.Errorf("sandbox ID reached the page unescaped: %q", body)
		}
		if !strings.Contains(body, "%3Cimg") {
			t.Errorf("escaped sandbox ID missing from page: %q", body)
		}
	})

	// Task 1.5: the hostile-ID fixture extended to every quoting character
	// the sandbox ID could carry (<>&"' — even though production IDs are
	// generated hex, the page must prove no XSS for any of them). The ID is
	// url.PathEscape-d before it reaches the link, and html/template escapes
	// the attribute context on top of that.
	t.Run("hostile_sandbox_id_quote_chars", func(t *testing.T) {
		up := newCountingUpstream(t)
		cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
		cfg.SandboxID = `<>&"'`
		h := NewHandler(cfg)
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, nil))
		gateWantStatus(t, rec, http.StatusUnauthorized, "quote-char sandbox id")
		body := rec.Body.String()
		if strings.Contains(body, `<>&"'`) {
			t.Errorf("hostile sandbox id reached the page verbatim: %q", body)
		}
		for _, bad := range []string{"<img", "<script", "onerror", "<b "} {
			if strings.Contains(body, bad) {
				t.Errorf("sandbox ID produced executable markup %q: %q", bad, body)
			}
		}
		if !strings.Contains(body, "%3C%3E") {
			t.Errorf("path-escaped sandbox id missing from page: %q", body)
		}
		if !strings.Contains(body, `target="_top"`) || !strings.Contains(body, "/#/s/") {
			t.Errorf("401 page missing the target=_top panel link: %q", body)
		}
	})

	// Task 1.5: the 502 page carries the exact §1.6 copy plus the link back
	// to the sandbox page, and the local-page header discipline.
	t.Run("error_page_502_links_back_to_sandbox", func(t *testing.T) {
		up := newCountingUpstream(t)
		cfg := gateCfg(up.url(), newFakeSessionStore(gateValidTok))
		cfg.Credentials = nil // fail closed before any dial
		h := NewHandler(cfg)
		before := up.hitCount()
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusBadGateway, "502 page")
		gateWantNoDial(t, up, before, "502 page")
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("502 Cache-Control = %q, want no-store", cc)
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Errorf("502 X-Content-Type-Options = %q, want nosniff", nosniff)
		}
		body := rec.Body.String()
		for _, want := range []string{
			"The assistant did not answer. Make sure the sandbox is running, then try again.",
			`target="_top"`,
			gatePanelOrigin + "/#/s/" + gateSandboxID,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("502 body missing %q: %q", want, body)
			}
		}
	})

	// Task 1.5: the error template is the proxy's only HTML surface and must
	// stay script-free (AGENTS.md: no scripts in anything the appliance
	// serves; the web-UI hygiene test pins the panel JS, this pins the proxy
	// template).
	t.Run("error_template_is_script_free", func(t *testing.T) {
		lower := strings.ToLower(errorPageHTML)
		if strings.Contains(lower, "<script") {
			t.Error("error template contains a <script tag")
		}
		if strings.Contains(lower, "innerhtml") {
			t.Error("error template contains innerHTML")
		}
		if strings.Contains(lower, "javascript:") {
			t.Error("error template contains a javascript: URL")
		}
	})

	// Task 1.5: a local error page is purely local — the upstream response
	// (status, body, headers) must never leak into it, even on the
	// auth-challenge path where ReverseProxy discards the upstream answer.
	t.Run("local_pages_never_echo_upstream_headers", func(t *testing.T) {
		const marker = "LEAK-MARKER-9"
		up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="`+marker+`"`)
			w.Header().Set("X-Upstream-Marker", marker)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "UPSTREAM-401-BODY")
		})
		h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
		rec := gateServe(h, gateRequest(http.MethodGet, "/", gateHostPort, gateCookieHeader(gateValidTok)))
		gateWantStatus(t, rec, http.StatusBadGateway, "challenge 502")
		body := rec.Body.String()
		if strings.Contains(body, marker) || strings.Contains(body, "UPSTREAM-401-BODY") {
			t.Errorf("upstream marker/body echoed into the local 502 page: %q", body)
		}
		if wa := rec.Header().Get("WWW-Authenticate"); wa != "" {
			t.Errorf("upstream WWW-Authenticate forwarded: %q", wa)
		}
		if um := rec.Header().Get("X-Upstream-Marker"); um != "" {
			t.Errorf("upstream marker header forwarded: %q", um)
		}
	})
}
