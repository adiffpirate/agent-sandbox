// Package webpipe is the single web-browse application of the appliance
// (spec §6, the partner directive): one per-slot listener on
// 127.0.0.1:<ports.WebPipe> serving GET /search and POST /fetch, with
// admission (search-ledger / site-whitelist / all-mode) enforced before any
// transport, and a guarded tor→direct→wayback fetch ladder. Agents reach it
// only through the pinned guest endpoint 10.0.2.100:8444 (QEMU guestfwd),
// so the listener's slot is the caller's unforgeable identity.
package webpipe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Paths aliases the instance file set so Start keeps the StartHostProxy
// sibling signature (internal/net/haproxy.go precedent).
type Paths = sandbox.Paths

// Config carries everything the pipe needs: plain upstream URLs (callers
// derive them from config + service ports), the sandbox's network mode and
// site whitelist, and the log sink.
type Config struct {
	SearxngURL  string // http://127.0.0.1:<searxng port>
	TorProxyURL string // socks5h://127.0.0.1:<tor port>; empty = no tor leg
	ReaderURL   string // http://127.0.0.1:<reader port>; empty = Go fallback only
	Mode        string // sandbox.Settings.NetworkMode: model-only | sites | all
	Domains     []string
	Logf        func(string)
}

// searchMax caps the results the guest sees (the ledger records all of them).
const searchMax = 10

// searchResult doubles as the searxng JSON shape and our wire shape:
// exactly title/url/content.
type searchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Content string `json:"content"`
}

// Pipe is one sandbox's web pipe.
type Pipe struct {
	cfg    Config
	ledger *Ledger

	tor    *http.Client // nil when no (usable) tor proxy is configured
	direct *http.Client // the SSRF-guarded direct leg, and the wayback leg
	search *http.Client // the searxng upstream (host-side loopback, unguarded by design)
	reader *http.Client // the trafilatura sidecar

	// Test seams (hostProxyStart precedent in internal/net): production New
	// installs the guarded defaults.
	dialDirect  func(ctx context.Context, network, addr string) (net.Conn, error)
	dialIP      func(ctx context.Context, network, addr string) (net.Conn, error)
	lookupIP    func(ctx context.Context, host string) ([]net.IPAddr, error)
	waybackBase string // overridable for tests; https://web.archive.org in production (scheme pinned by TestWaybackBaseIsHTTPS)

	srv *http.Server
	ln  net.Listener
}

// New builds the pipe and its three upstream clients. The direct transport
// dials through p.dialDirect, which defaults to the resolve-then-dial guard;
// the tor transport uses socks5h via the stdlib proxy hook (spec S0-proven,
// remote DNS by design).
func New(cfg Config) *Pipe {
	p := &Pipe{
		cfg:         cfg,
		ledger:      newLedger(time.Hour, 512, time.Now),
		dialIP:      (&net.Dialer{Timeout: legTimeout}).DialContext,
		lookupIP:    net.DefaultResolver.LookupIPAddr,
		waybackBase: "https://web.archive.org",
	}
	// Tolerate trailing slashes in the caller-derived upstream URLs.
	p.cfg.SearxngURL = strings.TrimSuffix(p.cfg.SearxngURL, "/")
	p.cfg.ReaderURL = strings.TrimSuffix(p.cfg.ReaderURL, "/")
	p.dialDirect = p.guardDialContext

	if cfg.TorProxyURL != "" {
		if proxy, err := url.Parse(cfg.TorProxyURL); err == nil &&
			(proxy.Scheme == "socks5" || proxy.Scheme == "socks5h") && proxy.Host != "" {
			p.tor = &http.Client{
				Timeout:   legTimeout,
				Transport: &http.Transport{Proxy: http.ProxyURL(proxy), ForceAttemptHTTP2: true},
			}
		} else {
			p.logf("webpipe: ignoring unusable tor proxy url %q", cfg.TorProxyURL)
		}
	}
	if p.tor != nil {
		p.tor.CheckRedirect = p.checkRedirect
	}
	p.direct = &http.Client{
		Timeout: legTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return p.dialDirect(ctx, network, addr)
			},
			ForceAttemptHTTP2: true,
		},
	}
	p.direct.CheckRedirect = p.checkRedirect
	p.search = &http.Client{Timeout: searchCap}
	p.reader = &http.Client{Timeout: readerCap}
	return p
}

// Handler is the guest-visible surface: GET /search, POST /fetch, 404 else.
func (p *Pipe) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /search", p.handleSearch)
	mux.HandleFunc("POST /fetch", p.handleFetch)
	return mux
}

func (p *Pipe) logf(format string, args ...any) {
	if p.cfg.Logf == nil {
		return
	}
	p.cfg.Logf(fmt.Sprintf(format, args...))
}

// writeJSON answers with the body-driven contract: every route answers 200
// and the payload itself says ok-or-error ({"results":...} / {"error":...}),
// so the Task 4 helpers branch on fields, not status codes. Routing faults
// (unknown path, wrong method) stay real 404/405s from the mux.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func errBody(msg string) map[string]string { return map[string]string{"error": msg} }

// handleSearch proxies one SearXNG JSON search and records the ledger — the
// recording is what makes later /fetch admissions possible, so it runs in
// every mode (audit trail), not just model-only.
func (p *Pipe) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		writeJSON(w, errBody("search failed: no query"))
		return
	}
	if p.cfg.SearxngURL == "" {
		writeJSON(w, errBody("search failed: no searxng upstream configured"))
		return
	}
	target := p.cfg.SearxngURL + "/search?q=" + url.QueryEscape(q) + "&format=json"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		writeJSON(w, errBody("search failed: bad query"))
		return
	}
	resp, err := p.search.Do(req)
	if err != nil {
		p.logf("search: searxng unreachable: %v", err)
		writeJSON(w, errBody("search failed: searxng unreachable"))
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if resp.StatusCode >= 400 {
		p.logf("search: searxng %s: %s", resp.Status, truncateForLog(body, 200))
		writeJSON(w, errBody(fmt.Sprintf("search failed: %s", resp.Status)))
		return
	}
	var reply struct {
		Results []searchResult `json:"results"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		p.logf("search: searxng %s reply unparseable: %s", resp.Status, truncateForLog(body, 200))
		writeJSON(w, errBody(fmt.Sprintf("search failed: %s", resp.Status)))
		return
	}
	urls := make([]string, 0, len(reply.Results))
	for _, res := range reply.Results {
		urls = append(urls, res.URL)
	}
	p.ledger.Add(urls)
	out := make([]searchResult, 0, searchMax)
	for _, res := range reply.Results {
		if len(out) >= searchMax {
			break
		}
		out = append(out, res)
	}
	writeJSON(w, struct {
		Results []searchResult `json:"results"`
	}{Results: out})
}

// handleFetch admits first (§6, before any transport), then walks the
// ladder inside a whole-request cap.
func (p *Pipe) handleFetch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil || body.URL == "" {
		writeJSON(w, errBody("missing url"))
		return
	}
	v := p.admit(body.URL)
	if !v.allow {
		p.logf("fetch refused (%s mode): %s", p.cfg.Mode, body.URL)
		writeJSON(w, errBody(v.msg))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestCap)
	defer cancel()
	res, err := p.fetch(ctx, body.URL)
	if err != nil {
		writeJSON(w, errBody(err.Error()))
		return
	}
	res.Text = clampText(res.Text)
	writeJSON(w, res)
}

// Close stops the pipe's listener (nil-safe for in-process New() pipes).
func (p *Pipe) Close() error {
	if p.srv == nil {
		return nil
	}
	return p.srv.Close()
}

// registry maps host port -> running pipe, one per sandbox slot, so Task 3's
// StopAll can close a slot's listener without a handle on the Pipe.
var registry = struct {
	mu     sync.Mutex
	byPort map[int]*Pipe
}{byPort: make(map[int]*Pipe)}

// portInUse mirrors internal/net's probe (nc -z 127.0.0.1 <port>): a
// successful TCP connect means somebody already owns the port.
func portInUse(port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 150*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// Start is the sibling of StartHostProxy: collision-check ports.WebPipe with
// the portInUse probe, refuse with the same "ERROR: Port %d already in use"
// family message, then serve the pipe in-process on 127.0.0.1:ports.WebPipe.
// Paths stays unused (in-process server, no pidfile), keeping the sibling
// call shape for Task 3's boot wiring.
func Start(p Paths, ports sandbox.Ports, cfg Config, logf func(string)) error {
	emit := func(line string) {
		if logf != nil {
			logf(line)
		}
	}
	if portInUse(ports.WebPipe) {
		return fmt.Errorf("ERROR: Port %d already in use", ports.WebPipe)
	}
	registry.mu.Lock()
	_, dup := registry.byPort[ports.WebPipe]
	registry.mu.Unlock()
	if dup {
		return fmt.Errorf("ERROR: Port %d already in use", ports.WebPipe)
	}
	emit(fmt.Sprintf("Starting web pipe on 127.0.0.1:%d (search + guarded fetch)...", ports.WebPipe))
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(ports.WebPipe)))
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return fmt.Errorf("ERROR: Port %d already in use", ports.WebPipe)
		}
		return fmt.Errorf("start web pipe on 127.0.0.1:%d: %w", ports.WebPipe, err)
	}
	if cfg.Logf == nil {
		cfg.Logf = logf
	}
	pipe := New(cfg)
	pipe.ln = ln
	pipe.srv = &http.Server{Handler: pipe.Handler(), ReadHeaderTimeout: 10 * time.Second}
	registry.mu.Lock()
	registry.byPort[ports.WebPipe] = pipe
	registry.mu.Unlock()
	go func() {
		if serr := pipe.srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			pipe.logf("web pipe listener: %v", serr)
		}
	}()
	emit(fmt.Sprintf("Web pipe ready on 127.0.0.1:%d", ports.WebPipe))
	return nil
}

// StopPort closes and unregisters the pipe listening on a host port;
// false when no pipe is registered there (StopAll tolerates that).
func StopPort(port int) bool {
	registry.mu.Lock()
	pipe := registry.byPort[port]
	delete(registry.byPort, port)
	registry.mu.Unlock()
	if pipe == nil {
		return false
	}
	if err := pipe.Close(); err != nil {
		pipe.logf("web pipe stop: %v", err)
	}
	return true
}
