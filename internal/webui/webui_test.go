package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func contentTypeHas(t *testing.T, rec *httptest.ResponseRecorder, target, want string) {
	t.Helper()
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, want) {
		t.Errorf("GET %s: Content-Type = %q, want prefix %q", target, ct, want)
	}
}

// The brand is Homebase (Task 3.1 shell redesign): the wordmark, the
// document title, and every shell copy say so. The sign-in screen's
// "This is the home-server panel." sentence is a separate copy contract
// (js/views/signin.js) and is NOT changed by the shell rename.
func hasWordmark(body string) bool {
	return strings.Contains(body, "Homebase")
}

// The embedded shell must arrive in the binary, not on disk at runtime: the
// appliance serves its own UI with zero external assets (air-gap rule).
func TestRootServesEmbeddedShell(t *testing.T) {
	rec := get(t, Handler(), "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200; body %q", rec.Code, rec.Body.String())
	}
	contentTypeHas(t, rec, "/", "text/html")
	body := rec.Body.String()
	if !hasWordmark(body) {
		t.Errorf("GET /: body lacks the Homebase wordmark: %q", body)
	}
	if !strings.Contains(body, "<title>Homebase</title>") {
		t.Errorf("GET /: body lacks the Homebase document title: %q", body)
	}
	if !strings.Contains(body, `<main id="view">`) {
		t.Errorf("GET /: body lacks the <main id=\"view\"> shell: %q", body)
	}
	if !strings.Contains(body, `src="/js/app.js"`) {
		t.Errorf("GET /: body does not load /js/app.js as the module entry: %q", body)
	}
	if !strings.Contains(body, `href="/css/app.css"`) {
		t.Errorf("GET /: body does not link the stylesheet /css/app.css (the token system would be inert): %q", body)
	}
	// Spec §Auth: the plain-HTTP boundary is "documented in the UI footer
	// so it can't be missed". The sentence carries no URL text (the
	// air-gap pins watch request URLs, and the asset grep stays clean).
	if !strings.Contains(body, `<footer class="footer-note">`) {
		t.Errorf("GET /: body lacks the footer element: %q", body)
	}
	const footerSentence = "This page speaks plain HTTP on your local network — HTTPS and remote access are not offered."
	if !strings.Contains(body, footerSentence) {
		t.Errorf("GET /: body lacks the footer honesty sentence: %q", body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("GET /: Cache-Control = %q, want no-cache", cc)
	}
}

func TestAppAssetsServeWithTheirTypes(t *testing.T) {
	h := Handler()
	wants := map[string]string{
		"/css/app.css":               "text/css",
		"/js/app.js":                 "text/javascript",
		"/js/command.js":             "text/javascript",
		"/js/shell.js":               "text/javascript",
		"/js/api.js":                 "text/javascript",
		"/js/ui.js":                  "text/javascript",
		"/js/controls.js":            "text/javascript",
		"/js/views/signin.js":        "text/javascript",
		"/js/views/first-run.js":     "text/javascript",
		"/js/views/dashboard.js":     "text/javascript",
		"/js/views/sandbox.js":       "text/javascript",
		"/js/views/sandboxpage.js":   "text/javascript",
		"/js/views/sandboxpanel.js":  "text/javascript",
		"/js/views/assistant.js":     "text/javascript",
		"/js/views/sandboxmodals.js": "text/javascript",
		"/js/views/files.js":         "text/javascript",
		"/js/views/logs.js":          "text/javascript",
		"/js/views/wizard.js":        "text/javascript",
		"/js/views/server.js":        "text/javascript",
	}
	for target, want := range wants {
		rec := get(t, h, target)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", target, rec.Code)
			continue
		}
		contentTypeHas(t, rec, target, want)
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s: Cache-Control = %q, want no-cache", target, cc)
		}
	}
}

// Fonts are vendored into the binary (air-gap rule: the panel must fetch zero
// third-party assets at runtime). They are content-stable per file name, so
// they get an immutable cache instead of the no-cache applied to app files.
func TestVendoredFontsServeAsImmutableWoff2(t *testing.T) {
	h := Handler()
	for _, weight := range []string{"400", "500", "600", "800"} {
		target := "/fonts/archivo-" + weight + ".woff2"
		rec := get(t, h, target)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", target, rec.Code)
			continue
		}
		body := rec.Body.Bytes()
		if len(body) < 1024 || string(body[:4]) != "wOF2" {
			t.Errorf("GET %s: body is %d bytes, magic %q, want a real woff2 (wOF2)",
				target, len(body), body[:min(4, len(body))])
		}

		contentTypeHas(t, rec, target, "font/")
		cc := rec.Header().Get("Cache-Control")
		if !strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=31536000") {
			t.Errorf("GET %s: Cache-Control = %q, want immutable with a one-year max-age", target, cc)
		}
	}
}

// Path escapes must be refused outright: Go's own FileServer redirects
// dot-dot paths through path cleaning, but a panel handler must never hand
// out bytes outside the embedded tree, whatever the status dance looked like.
func TestPathEscapesRefusedWithFourOhFour(t *testing.T) {
	h := Handler()
	for _, target := range []string{
		"/../etc/passwd",
		"/css/../../etc/passwd",
		"/fonts/../../../etc/passwd",
		"/..",
		"/%2e%2e/etc/passwd",
	} {
		rec := get(t, h, target)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", target, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "root:") {
			t.Errorf("GET %s leaked passwd-looking content: %q", target, rec.Body.String())
		}
	}
}

// Unknown extension-less paths fall back to the shell so a deep link or
// reload never dead-ends, even though this panel routes by hash.
func TestUnknownPathWithoutExtensionFallsBackToShell(t *testing.T) {
	h := Handler()
	for _, target := range []string{"/nope", "/deep/link"} {
		rec := get(t, h, target)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200 (shell fallback)", target, rec.Code)
			continue
		}
		contentTypeHas(t, rec, target, "text/html")
		if !hasWordmark(rec.Body.String()) {
			t.Errorf("GET %s: fallback body lacks the wordmark: %q", target, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s: Cache-Control = %q, want no-cache", target, cc)
		}
	}
}

// Extension-bearing paths and asset directories never fall back: a typo in a
// script or style URL must surface as a 404, not a silently-HTML "JS file".
func TestUnknownAssetPathsFourOhFourWithoutFallback(t *testing.T) {
	h := Handler()
	for _, target := range []string{"/js/", "/js/typo.js", "/fonts/missing.woff2", "/nope.png"} {
		rec := get(t, h, target)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", target, rec.Code)
		}
		if hasWordmark(rec.Body.String()) {
			t.Errorf("GET %s fell back to the shell: %q", target, rec.Body.String())
		}
	}
}

// Mount only ever registers the root subtree; the API keeps its own "/api/"
// patterns on the shared mux (proven end to end in the cmd package).
func TestMountRegistersRootSubtree(t *testing.T) {
	mux := http.NewServeMux()
	Mount(mux)
	rec := get(t, mux, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("mounted GET / status = %d, want 200", rec.Code)
	}
	if !hasWordmark(rec.Body.String()) {
		t.Errorf("mounted GET / lacks the wordmark: %q", rec.Body.String())
	}
}

// TestPanelSecurityHeaders pins §1.7: EVERY response the panel handler
// serves — shell HTML, CSS/JS assets, fonts, the shell-fallback deep link,
// and the 404/405 error paths — carries the anti-framing policy. The panel
// itself must never be framed (clickjacking: an attacker page embedding the
// panel could drive the operator's household session), so frame-ancestors
// is 'none' here; the agent proxy is the opposite case — it replaces the
// upstream's framing with the exact "frame-ancestors <panelOrigin>" so only
// Homebase may frame the agent UI (internal/agentproxy/response.go).
func TestPanelSecurityHeaders(t *testing.T) {
	h := Handler()
	cases := []struct {
		method string
		target string
		what   string
	}{
		{http.MethodGet, "/", "shell HTML"},
		{http.MethodGet, "/css/app.css", "stylesheet"},
		{http.MethodGet, "/js/app.js", "module entry"},
		{http.MethodGet, "/fonts/archivo-400.woff2", "font asset"},
		{http.MethodGet, "/deep/link", "shell fallback deep link"},
		{http.MethodGet, "/js/typo.js", "404 asset path"},
		{http.MethodPost, "/", "405 method path"},
	}
	want := [][2]string{
		{"X-Frame-Options", "DENY"},
		{"Content-Security-Policy", "frame-ancestors 'none'"},
		{"X-Content-Type-Options", "nosniff"},
		{"Referrer-Policy", "same-origin"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.target, nil))
		for _, kv := range want {
			if got := rec.Header().Get(kv[0]); got != kv[1] {
				t.Errorf("%s %s (%s): %s = %q, want %q", tc.method, tc.target, tc.what, kv[0], got, kv[1])
			}
		}
	}
}
