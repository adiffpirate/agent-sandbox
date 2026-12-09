package webpipe

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// logBox captures Config.Logf lines for assertions.
type logBox struct {
	mu    sync.Mutex
	lines []string
}

func (b *logBox) add(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, line)
}

func (b *logBox) joined() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.lines, "\n")
}

// freePort returns a loopback port nothing listens on (guestfw_test pattern).
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// testPipe builds a Pipe whose direct-leg dial seam is a plain dialer: the
// httptest fakes all live on 127.0.0.1, which the production guard refuses by
// design. Guard behaviour itself is pinned with the DEFAULT seams (see
// TestAllModeAdmitsButGuards and TestGuardMatrix).
func testPipe(cfg Config) *Pipe {
	p := New(cfg)
	p.dialDirect = (&net.Dialer{}).DialContext
	return p
}

// serve drives the pipe mux in-process (no real listener needed except in the
// lifecycle tests).
func serve(t *testing.T, p *Pipe, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	p.Handler().ServeHTTP(rec, req)
	return rec
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", rec.Body.String(), err)
	}
	return m
}

func mustError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	m := decodeMap(t, rec)
	e, ok := m["error"].(string)
	if !ok || e == "" {
		t.Fatalf("body %q has no string \"error\" field", rec.Body.String())
	}
	return e
}

// fakeSearxng serves canned /search results and counts hits.
func fakeSearxng(t *testing.T, results ...searchResult) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// fakePage serves the same body for every GET and counts hits; status 0 means
// 200.
func fakePage(t *testing.T, status int, html string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = w.Write([]byte(html))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// fakeReader stands in for the trafilatura sidecar: POST -> canned text, GET /
// -> "ok" (the proven reader contract).
func fakeReader(t *testing.T, text string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// TestSearchRecordsLedgerThenFetchAllowed is the §6 acceptance pair mirrored
// in-process: a never-searched URL is refused with the pinned sentence and
// ZERO upstream hits; after /search records it, /fetch serves the page.
func TestSearchRecordsLedgerThenFetchAllowed(t *testing.T) {
	logs := &logBox{}
	page, pageHits := fakePage(t, 0, `<html><head><title>Doc Page</title></head><body><p>Hello ledger</p></body></html>`)
	reader, readerHits := fakeReader(t, "reader-extracted text")
	searx, _ := fakeSearxng(t, searchResult{
		Title:   "Doc Page",
		URL:     page.URL + "/page.html",
		Content: "a snippet",
	})

	p := testPipe(Config{
		SearxngURL: searx.URL,
		ReaderURL:  reader.URL,
		Mode:       "model-only",
		Logf:       logs.add,
	})

	target := page.URL + "/page.html"
	const sentence = "fetch refused: that URL was not returned by a recent search on this sandbox. Search first with the web tool (a site: query works), then read one of the URLs it returns."

	rec := serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, target))
	if got := mustError(t, rec); got != sentence {
		t.Fatalf("pre-search refusal = %q, want the §6 sentence verbatim", got)
	}
	if n := pageHits.Load(); n != 0 {
		t.Fatalf("off-list fetch hit the fake upstream %d times, want 0", n)
	}

	rec = serve(t, p, http.MethodGet, "/search?q=doc", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("search status = %d body %s", rec.Code, rec.Body.String())
	}
	var search struct {
		Results []searchResult `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &search); err != nil || len(search.Results) != 1 || search.Results[0].URL != target {
		t.Fatalf("search reply = %s (err %v)", rec.Body.String(), err)
	}

	rec = serve(t, p, http.MethodPost, "/fetch", fmt.Sprintf(`{"url":%q}`, target))
	if rec.Code != http.StatusOK {
		t.Fatalf("post-search fetch status = %d body %s", rec.Code, rec.Body.String())
	}
	m := decodeMap(t, rec)
	if e, ok := m["error"].(string); ok {
		t.Fatalf("post-search fetch failed: %s", e)
	}
	if m["url"] != target || m["text"] != "reader-extracted text" || m["via"] != "direct" || m["title"] != "Doc Page" {
		t.Fatalf("fetch payload = %+v", m)
	}
	if _, present := m["stale"]; present {
		t.Fatalf("stale must be absent on a live fetch: %+v", m)
	}
	if pageHits.Load() != 1 || readerHits.Load() == 0 {
		t.Fatalf("hits: page=%d reader=%d", pageHits.Load(), readerHits.Load())
	}
	if key, ok := normalize(target); !ok || !p.ledger.Has(key) {
		t.Fatal("a successful search did not record the ledger key")
	}
}

// TestSearchMapsFirstTen pins the guest-visible search shape: at most the
// first 10 results with exactly the title/url/content keys, while the ledger
// records ALL result urls even in all-mode (audit trail).
func TestSearchMapsFirstTen(t *testing.T) {
	var results []searchResult
	for i := 1; i <= 12; i++ {
		results = append(results, searchResult{
			Title:   fmt.Sprintf("R%d", i),
			URL:     fmt.Sprintf("https://results.test/r%02d?n=%d", i, i),
			Content: fmt.Sprintf("snippet %d", i),
		})
	}
	searx, _ := fakeSearxng(t, results...)

	p := testPipe(Config{SearxngURL: searx.URL, Mode: "all"})
	rec := serve(t, p, http.MethodGet, "/search?q=home+server", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("search status = %d body %s", rec.Code, rec.Body.String())
	}
	var wire struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
		t.Fatalf("wire: %v (%s)", err, rec.Body.String())
	}
	if len(wire.Results) != 10 {
		t.Fatalf("results = %d, want the first 10 of 12", len(wire.Results))
	}
	for i, res := range wire.Results {
		want := results[i]
		if len(res) != 3 || res["title"] != want.Title || res["url"] != want.URL || res["content"] != want.Content {
			t.Fatalf("result %d = %+v, want exactly title/url/content of %+v", i, res, want)
		}
	}
	// The 11th and 12th are off-output but ON-ledger in every mode.
	for _, u := range []string{results[10].URL, results[11].URL} {
		key, ok := normalize(u)
		if !ok || !p.ledger.Has(key) {
			t.Fatalf("search result %s was not recorded in the ledger", u)
		}
	}
}

// TestStartStopPortLifecycle pins Start on 127.0.0.1:ports.WebPipe: the
// listener answers routes, unknown routes are 404, and StopPort closes it.
func TestStartStopPortLifecycle(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-web")
	port := freePort(t)

	searx, _ := fakeSearxng(t, searchResult{Title: "T", URL: "https://x.test/a", Content: "c"})
	reader, _ := fakeReader(t, "text")
	logs := &logBox{}

	cfg := Config{SearxngURL: searx.URL, ReaderURL: reader.URL, Mode: "model-only"}
	if err := Start(p, sandbox.Ports{WebPipe: port}, cfg, logs.add); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	resp, err := http.Get(base + "/search?q=x")
	if err != nil {
		t.Fatalf("listener not answering: %v", err)
	}
	body := make([]byte, 4096)
	n, _ := resp.Body.Read(body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body[:n]), `"results"`) {
		t.Fatalf("GET /search = %d %q", resp.StatusCode, string(body[:n]))
	}

	resp, err = http.Get(base + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown route = %d, want 404", resp.StatusCode)
	}

	if !StopPort(port) {
		t.Fatal("StopPort(port) = false while the pipe was registered")
	}
	if StopPort(port) {
		t.Fatal("StopPort(port) = true a second time")
	}
	if portInUse(port) {
		t.Fatal("the listener survived StopPort")
	}
	if !strings.Contains(logs.joined(), fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Fatalf("logf never mentioned the bound address: %q", logs.joined())
	}
}

// TestStartRefusesBusyPort mirrors the host proxy precedent: a port somebody
// else owns is refused with the portInUse-probe message family.
func TestStartRefusesBusyPort(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-web")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	err = Start(p, sandbox.Ports{WebPipe: port}, Config{Mode: "model-only"}, nil)
	want := fmt.Sprintf("ERROR: Port %d already in use", port)
	if err == nil || err.Error() != want {
		t.Fatalf("busy-port start = %v, want %q", err, want)
	}
}
