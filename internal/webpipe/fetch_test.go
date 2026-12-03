package webpipe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// TestFetchOffListRefusedNoEgress is the partner rule pinned end-to-end at
// the handler: a model-only box must refuse a never-searched URL with the §6
// sentence and touch NOTHING upstream (zero page, wayback, searxng, reader
// hits — admission runs before any transport).
func TestFetchOffListRefusedNoEgress(t *testing.T) {
	page, pageHits := fakePage(t, 0, "<html><body>secret</body></html>")
	reader, readerHits := fakeReader(t, "text")
	searx, searxHits := fakeSearxng(t)

	var wbHits atomic.Int32
	wayback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wbHits.Add(1)
		http.Error(w, "must not be reached", http.StatusInternalServerError)
	}))
	t.Cleanup(wayback.Close)

	p := testPipe(Config{SearxngURL: searx.URL, ReaderURL: reader.URL, Mode: "model-only"})
	p.waybackBase = wayback.URL

	rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, page.URL+"/secret-page"))
	const sentence = "fetch refused: that URL was not returned by a recent search on this sandbox. Run a web_search first (a site: query works)."
	if got := mustError(t, rec); got != sentence {
		t.Fatalf("refusal = %q, want the §6 sentence verbatim", got)
	}
	if pageHits.Load() != 0 || wbHits.Load() != 0 || searxHits.Load() != 0 || readerHits.Load() != 0 {
		t.Fatalf("off-list fetch egressed: page=%d wayback=%d searx=%d reader=%d, want all 0",
			pageHits.Load(), wbHits.Load(), searxHits.Load(), readerHits.Load())
	}
}

// TestAllModeAdmitsButGuards pins the second half of §6 for all-mode boxes:
// admission passes for any URL, but the direct leg still refuses private,
// loopback and CGNAT targets with "refused private address <host>" — before
// any dial, and without falling through to the wayback leg.
func TestAllModeAdmitsButGuards(t *testing.T) {
	page, pageHits := fakePage(t, 0, "<html><body>loopback</body></html>")
	reader, _ := fakeReader(t, "text")

	var wbHits atomic.Int32
	wayback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wbHits.Add(1)
		http.Error(w, "must not be reached", http.StatusInternalServerError)
	}))
	t.Cleanup(wayback.Close)

	logs := &logBox{}
	p := New(Config{ReaderURL: reader.URL, Mode: "all", Logf: logs.add}) // DEFAULT dialDirect: the guard is live
	p.waybackBase = wayback.URL

	targets := []struct {
		url  string
		want string
	}{
		{page.URL + "/x", "refused private address 127.0.0.1"},
		{"http://10.0.2.2/", "refused private address 10.0.2.2"},
		{"https://100.64.0.1/", "refused private address 100.64.0.1"},
	}
	for _, tc := range targets {
		t.Run(tc.want, func(t *testing.T) {
			rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, tc.url))
			if got := mustError(t, rec); got != tc.want {
				t.Fatalf("guard error = %q, want %q", got, tc.want)
			}
		})
	}
	if pageHits.Load() != 0 || wbHits.Load() != 0 {
		t.Fatalf("guarded fetch touched page=%d wayback=%d, want 0/0", pageHits.Load(), wbHits.Load())
	}
	if !strings.Contains(logs.joined(), "all-mode box") {
		t.Errorf("all-mode box not logged: %s", logs.joined())
	}
}

// TestLadderTorFailFallbackDirect pins retry rule #1: a tor leg that cannot
// even dial must fall through to the direct leg, and the payload labels
// via:"direct".
func TestLadderTorFailFallbackDirect(t *testing.T) {
	page, pageHits := fakePage(t, 0, `<html><head><title>Via Direct</title></head><body><p>text</p></body></html>`)
	reader, _ := fakeReader(t, "direct text")
	logs := &logBox{}

	p := testPipe(Config{
		ReaderURL:   reader.URL,
		TorProxyURL: "socks5h://127.0.0.1:1", // nothing listens: transport-level failure
		Mode:        "all",
		Logf:        logs.add,
	})

	rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, page.URL+"/x"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	m := decodeMap(t, rec)
	if e, ok := m["error"].(string); ok {
		t.Fatalf("tor failure did not fall back: %s", e)
	}
	if m["via"] != "direct" {
		t.Fatalf("via = %v, want \"direct\"", m["via"])
	}
	if pageHits.Load() == 0 {
		t.Fatal("direct leg never reached the upstream")
	}
	if !strings.Contains(logs.joined(), "tor") {
		t.Errorf("the tor fallback was not logged: %s", logs.joined())
	}
}

// TestRedirectOffHostRefused pins the redirect rule: a cross-host 3xx is
// refused with the fixed sentence and the redirect target is NEVER fetched;
// same-host hops ride (up to 3), longer chains are refused too.
func TestRedirectOffHostRefused(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte("<html><body>off-list treasure</body></html>"))
	}))
	t.Cleanup(target.Close)

	var hops atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, target.URL+"/secret", http.StatusFound)
		case "/same1":
			http.Redirect(w, r, "/same2", http.StatusFound)
		case "/same2":
			_, _ = w.Write([]byte("<html><body>same host fine</body></html>"))
		case "/h1", "/h2", "/h3", "/h4":
			next := "/h" + string(rune('2'+(r.URL.Path[2]-'1')))
			http.Redirect(w, r, next, http.StatusFound)
		case "/h5":
			_, _ = w.Write([]byte("<html><body>too far</body></html>"))
		}
	}))
	t.Cleanup(source.Close)

	reader, _ := fakeReader(t, "text")
	p := testPipe(Config{ReaderURL: reader.URL, Mode: "all"})

	t.Run("cross-host refused, target never fetched", func(t *testing.T) {
		rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, source.URL+"/away"))
		if got := mustError(t, rec); got != "redirect refused: off-list target host" {
			t.Fatalf("redirect error = %q", got)
		}
		if n := targetHits.Load(); n != 0 {
			t.Fatalf("redirect target fetched %d times, want 0", n)
		}
	})
	t.Run("same-host hop allowed", func(t *testing.T) {
		rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, source.URL+"/same1"))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
		}
		m := decodeMap(t, rec)
		if _, bad := m["error"]; bad {
			t.Fatalf("same-host redirect failed: %s", rec.Body.String())
		}
		if m["via"] != "direct" {
			t.Fatalf("via = %v", m["via"])
		}
	})
	t.Run("chain longer than 3 refused", func(t *testing.T) {
		rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, source.URL+"/h1"))
		if got := mustError(t, rec); got != "redirect refused: off-list target host" {
			t.Fatalf("redirect-chain error = %q", got)
		}
	})
}

// TestWaybackFallback pins leg #3: a 404 on the direct leg falls through to
// the CDX lookup (exact url param, output=json, limit=-1), the snapshot is
// fetched at /web/<ts>id_/<url>, and the payload carries via:"wayback" plus
// stale:true.
func TestWaybackFallback(t *testing.T) {
	page, _ := fakePage(t, http.StatusNotFound, "<html><body>gone now</body></html>")
	reader, _ := fakeReader(t, "archived text")

	const cdxFixture = `[["urlkey","timestamp","original","mimetype","statuscode","digest","length"],` +
		`["com,example)/pagehtml","20240101120000","http://example.com/page.html","text/html","200","-","321"]]`

	var cdxQuery, snapshotURI string
	var cdxHits, snapHits atomic.Int32
	wayback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/cdx/"):
			cdxHits.Add(1)
			cdxQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(cdxFixture))
		case strings.HasPrefix(r.URL.Path, "/web/"):
			snapHits.Add(1)
			snapshotURI = r.URL.RequestURI()
			_, _ = w.Write([]byte("<html><head><title>Old Page</title></head><body><p>2024 copy</p></body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(wayback.Close)

	p := testPipe(Config{ReaderURL: reader.URL, Mode: "all"})
	p.waybackBase = wayback.URL

	target := page.URL + "/page.html?keep=1"
	rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, target))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	m := decodeMap(t, rec)
	if e, ok := m["error"].(string); ok {
		t.Fatalf("wayback fallback failed: %s", e)
	}
	if m["via"] != "wayback" || m["stale"] != true || m["url"] != target || m["text"] != "archived text" {
		t.Fatalf("wayback payload = %+v", m)
	}

	q, err := url.ParseQuery(cdxQuery)
	if err != nil {
		t.Fatalf("cdx query %q: %v", cdxQuery, err)
	}
	if q.Get("url") != target || q.Get("output") != "json" || q.Get("limit") != "-1" {
		t.Fatalf("cdx query = %q, want exact-url + output=json + limit=-1", cdxQuery)
	}
	if want := "/web/20240101120000id_/" + target; snapshotURI != want {
		t.Fatalf("snapshot request = %q, want %q", snapshotURI, want)
	}
	if cdxHits.Load() != 1 || snapHits.Load() != 1 {
		t.Fatalf("wayback hits cdx=%d snapshot=%d", cdxHits.Load(), snapHits.Load())
	}
}

// TestGuardMatrix mirrors internal/net's TestAddrAllowedMatrix for the pipe's
// own Go mirror of addr_allowed: every private/loopback/link-local/
// multicast/reserved/unspecified address plus CGNAT 100.64.0.0/10 is
// refused, public stays allowed; and guardDialContext refuses with the host
// message, dials ONLY the verified public IP (no rebinding window).
func TestGuardMatrix(t *testing.T) {
	ips := []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", false},
		{"10.0.2.2", false}, // the slirp gateway: host-side pivot
		{"192.168.0.220", false},
		{"169.254.1.1", false},
		{"169.254.169.254", false}, // cloud metadata endpoint
		{"100.64.0.1", false},      // CGNAT edges (explicit in the python too)
		{"100.100.100.100", false},
		{"100.127.255.255", false},
		{"100.128.0.0", true},
		{"0.0.0.0", false},
		{"255.255.255.255", false},
		{"240.0.0.1", false}, // python is_reserved class
		{"fc00::1", false},
		{"::1", false},
		{"fe80::1", false},
		{"8.8.8.8", true},
		{"93.184.216.34", true},
		{"2606:2800:220:1::", true},
	}
	for _, tc := range ips {
		t.Run(tc.ip, func(t *testing.T) {
			ip := net.ParseIP(tc.ip)
			if ip == nil {
				t.Fatalf("bad fixture ip %q", tc.ip)
			}
			if got := addrAllowedIP(ip); got != tc.want {
				t.Errorf("addrAllowedIP(%s) = %v, want %v", tc.ip, got, tc.want)
			}
		})
	}

	t.Run("all-refused host message", func(t *testing.T) {
		p := New(Config{Mode: "all"})
		p.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}, {IP: net.ParseIP("10.0.2.2")}}, nil
		}
		_, err := p.guardDialContext(context.Background(), "tcp", "evil.test:443")
		if err == nil || err.Error() != "refused private address evil.test" {
			t.Fatalf("guard error = %v, want \"refused private address evil.test\"", err)
		}
		if !errors.Is(err, errPrivateTarget) {
			t.Errorf("guard refusal must wrap errPrivateTarget, got %v", err)
		}
	})

	t.Run("dials only the verified ip", func(t *testing.T) {
		p := New(Config{Mode: "all"})
		p.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}, {IP: net.ParseIP("93.184.216.34")}}, nil
		}
		var dialed []string
		p.dialIP = func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			return nil, errors.New("no real dial in unit tests")
		}
		_, err := p.guardDialContext(context.Background(), "tcp", "mixed.test:443")
		if err == nil {
			t.Fatal("dialIP failures must surface")
		}
		if len(dialed) != 1 || dialed[0] != "93.184.216.34:443" {
			t.Fatalf("dial attempts = %v, want only 93.184.216.34:443 (no second resolve, no private dial)", dialed)
		}
	})

	t.Run("cannot resolve", func(t *testing.T) {
		p := New(Config{Mode: "all"})
		p.lookupIP = func(context.Context, string) ([]net.IPAddr, error) {
			return nil, errors.New("no such host")
		}
		_, err := p.guardDialContext(context.Background(), "tcp", "gone.test:80")
		if err == nil || !strings.Contains(err.Error(), "cannot resolve gone.test") {
			t.Fatalf("resolve error = %v, want it to name gone.test", err)
		}
	})
}

// TestMaxTextClamp pins the output-text cap: MAX_TEXT 200000 (mirroring the
// guest helper const) with the same "\n[truncated]" tail.
func TestMaxTextClamp(t *testing.T) {
	reader, _ := fakeReader(t, strings.Repeat("é", maxText+50))
	page, _ := fakePage(t, 0, "<html><body><p>big</p></body></html>")

	p := testPipe(Config{ReaderURL: reader.URL, Mode: "all"})
	rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, page.URL+"/big"))
	m := decodeMap(t, rec)
	if _, bad := m["error"]; bad {
		t.Fatalf("fetch failed: %s", rec.Body.String())
	}
	text := m["text"].(string)
	if !strings.HasSuffix(text, "\n[truncated]") {
		t.Fatalf("oversized text must end with the truncation marker, got %d runes", len([]rune(text)))
	}
	if len([]rune(text)) != maxText+len("\n[truncated]") {
		t.Fatalf("clamped length = %d, want MAX_TEXT + marker", len([]rune(text)))
	}

	if got := clampText("short"); got != "short" {
		t.Errorf("clampText must leave short text alone, got %q", got)
	}
}
