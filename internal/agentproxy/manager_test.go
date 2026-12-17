package agentproxy

// Manager lifecycle tests (task 1.6): real TCP listeners on free high ports,
// real handler servers, fake session store, temp state dirs. Everything the
// manager does is pinned through the observable surface: what is bound, what
// the handler serves, what the upstream sees, and what the logs carry.

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// portAllocator hands out distinct free TCP ports within one test. The
// bind-then-close window is the usual test race; a collision makes the real
// bind fail, so tests fail loudly rather than silently mis-bind.
type portAllocator struct {
	t    *testing.T
	used map[int]bool
}

func newPortAllocator(t *testing.T) *portAllocator {
	return &portAllocator{t: t, used: make(map[int]bool)}
}

func (p *portAllocator) port() int {
	p.t.Helper()
	for i := 0; i < 100; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			p.t.Fatalf("allocate free port: %v", err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		if !p.used[port] {
			p.used[port] = true
			return port
		}
	}
	p.t.Fatal("could not allocate distinct free ports")
	return 0
}

func (p *portAllocator) pair() (web, vm int) {
	p.t.Helper()
	web = p.port()
	for vm = p.port(); vm == web; {
		vm = p.port()
	}
	return web, vm
}

// startUpstream binds h on 127.0.0.1:<port> — the exact address the manager
// handler dials — and returns the base URL. httptest.Server cannot be used
// here: its port is random, and the manager derives the upstream from
// sb.Ports.AgentVM.
func startUpstream(t *testing.T, port int, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("bind test upstream on 127.0.0.1:%d: %v", port, err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

// mgrLog captures Logf output for assertions.
type mgrLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *mgrLog) logf(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
}

func (l *mgrLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *mgrLog) has(line string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if s == line {
			return true
		}
	}
	return false
}

func (l *mgrLog) count(line string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if s == line {
			n++
		}
	}
	return n
}

func (l *mgrLog) contains(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

// testManager builds a Manager over a state dir with the shared fake session
// store; mutate adjusts the config for invalid-config cases.
func testManager(t *testing.T, pa *portAllocator, stateDir string, logs *mgrLog, mutate func(*Config)) *Manager {
	t.Helper()
	cfg := Config{
		StateDir:   stateDir,
		PanelPort:  pa.port(),
		CookieName: gateCookie,
		Sessions:   newFakeSessionStore(gateValidTok),
	}
	if logs != nil {
		cfg.Logf = logs.logf
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return NewManager(cfg)
}

func testSandbox(id, agent string, web, vm int) *sandbox.Sandbox {
	return &sandbox.Sandbox{
		ID:       id,
		Name:     id,
		Settings: sandbox.Settings{Agent: agent},
		Ports:    sandbox.Ports{AgentWeb: web, AgentVM: vm},
	}
}

func writeEnvFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatalf("mkdir for env file: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
}

// rewriteEnv rewrites the env file and pins atime/mtime, so cache-invalidation
// tests control exactly which of mod time / size changed.
func rewriteEnv(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	writeEnvFile(t, path, content)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func assertPortClosed(t *testing.T, port int) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 500*time.Millisecond)
	if err == nil {
		conn.Close()
		t.Errorf("port %d is open; expected nothing bound", port)
	}
}

func assertPortOpen(t *testing.T, port int) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 500*time.Millisecond)
	if err != nil {
		t.Errorf("port %d is closed; want the manager listener: %v", port, err)
		return
	}
	conn.Close()
}

// agentGet performs one authenticated GET against the manager listener.
func agentGet(t *testing.T, web int, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(web)+path, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: gateCookie, Value: gateValidTok})
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("GET http://127.0.0.1:%d%s: %v", web, path, err)
	}
	return resp
}

// TestManagerAddBindsAndGatesWithoutCookie pins the happy bind: Add serves on
// the sandbox's AgentWeb port, the session gate answers 401 without a cookie,
// the upstream is never dialed, and the success log line carries the exact
// shape with no secret material.
func TestManagerAddBindsAndGatesWithoutCookie(t *testing.T) {
	pa := newPortAllocator(t)
	web, vm := pa.pair()
	var hits int64
	startUpstream(t, vm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		_, _ = io.WriteString(w, "upstream-ok")
	}))

	logs := &mgrLog{}
	m := testManager(t, pa, t.TempDir(), logs, nil)
	defer m.Close()

	if err := m.Add(testSandbox("sb-gate", agentOpenCode, web, vm)); err != nil {
		t.Fatalf("Add: %v", err)
	}

	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(web) + "/")
	if err != nil {
		t.Fatalf("GET without cookie: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status without cookie = %d, want 401", resp.StatusCode)
	}
	if n := atomic.LoadInt64(&hits); n != 0 {
		t.Errorf("upstream dials without a session = %d, want 0", n)
	}

	want := fmt.Sprintf("agent proxy listening on :%d for sandbox sb-gate (opencode)", web)
	if !logs.has(want) {
		t.Errorf("missing listening log line %q; logs: %q", want, logs.all())
	}
}

// TestManagerAddIdempotentSamePort pins that a second Add for the same
// sandbox ID and port is a no-op: no rebind, no second log line, the original
// listener still serves.
func TestManagerAddIdempotentSamePort(t *testing.T) {
	pa := newPortAllocator(t)
	web, vm := pa.pair()
	startUpstream(t, vm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "upstream-ok")
	}))

	logs := &mgrLog{}
	m := testManager(t, pa, t.TempDir(), logs, nil)
	defer m.Close()

	sb := testSandbox("sb-idem", agentOpenCode, web, vm)
	if err := m.Add(sb); err != nil {
		t.Fatalf("first Add: %v", err)
	}
	if err := m.Add(sb); err != nil {
		t.Fatalf("second Add (same id/port): %v, want nil (idempotent)", err)
	}

	line := fmt.Sprintf("agent proxy listening on :%d for sandbox sb-idem (opencode)", web)
	if n := logs.count(line); n != 1 {
		t.Errorf("listening log lines = %d, want exactly 1 (idempotent Add must not re-log): %q", n, logs.all())
	}
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(web) + "/")
	if err != nil {
		t.Fatalf("GET after idempotent re-Add: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

// TestManagerAddSameIDDifferentPortFails pins that an existing sandbox is
// never silently moved: the different-port Add errors, the original listener
// keeps serving, the new port stays unbound, and no goroutine leaks from the
// failed call.
func TestManagerAddSameIDDifferentPortFails(t *testing.T) {
	pa := newPortAllocator(t)
	web1, vm := pa.pair()
	web2 := pa.port()
	startUpstream(t, vm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "upstream-ok")
	}))

	m := testManager(t, pa, t.TempDir(), nil, nil)
	defer m.Close()

	if err := m.Add(testSandbox("sb-two", agentOpenCode, web1, vm)); err != nil {
		t.Fatalf("first Add: %v", err)
	}
	before := runtime.NumGoroutine()
	err := m.Add(testSandbox("sb-two", agentOpenCode, web2, vm))
	if err == nil {
		t.Fatal("Add of the same sandbox ID on a different port: want error, got nil")
	}
	assertPortOpen(t, web1)
	assertPortClosed(t, web2)
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after-before > 2 {
		t.Errorf("failed Add leaked goroutines: %d -> %d", before, after)
	}
}

// TestManagerAddSecondSandboxSamePortFails pins that two sandboxes can never
// share one AgentWeb port: the second Add errors and the first keeps serving.
func TestManagerAddSecondSandboxSamePortFails(t *testing.T) {
	pa := newPortAllocator(t)
	web, vm1 := pa.pair()
	vm2 := pa.port()
	startUpstream(t, vm1, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "upstream-ok")
	}))

	m := testManager(t, pa, t.TempDir(), nil, nil)
	defer m.Close()

	if err := m.Add(testSandbox("sb-p1", agentOpenCode, web, vm1)); err != nil {
		t.Fatalf("first Add: %v", err)
	}
	if err := m.Add(testSandbox("sb-p2", agentOpenCode, web, vm2)); err == nil {
		t.Fatal("second sandbox on the same AgentWeb port: want bind error, got nil")
	}
	assertPortOpen(t, web)
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(web) + "/")
	if err != nil {
		t.Fatalf("first listener still serving: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

// TestManagerAddRejectsInvalidConfig pins the daemon-wide validation: every
// bad Config is refused before anything binds.
func TestManagerAddRejectsInvalidConfig(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"nil sessions", func(c *Config) { c.Sessions = nil }},
		{"empty cookie name", func(c *Config) { c.CookieName = "" }},
		{"panel port zero", func(c *Config) { c.PanelPort = 0 }},
		{"panel port negative", func(c *Config) { c.PanelPort = -1 }},
		{"panel port too high", func(c *Config) { c.PanelPort = 65536 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pa := newPortAllocator(t)
			web, vm := pa.pair()
			m := testManager(t, pa, t.TempDir(), nil, tc.mutate)
			defer m.Close()
			if err := m.Add(testSandbox("sb-bad", agentOpenCode, web, vm)); err == nil {
				t.Fatal("Add with invalid config: want error, got nil")
			}
			assertPortClosed(t, web)
		})
	}
}

// TestManagerAddRejectsInvalidSandbox pins the per-sandbox validation: every
// bad Sandbox is refused with a structural error and binds nothing — no
// listener, no goroutine.
func TestManagerAddRejectsInvalidSandbox(t *testing.T) {
	cases := []struct {
		name string
		sb   func(web, vm int) *sandbox.Sandbox
	}{
		{"nil sandbox", func(int, int) *sandbox.Sandbox { return nil }},
		{"empty id", func(web, vm int) *sandbox.Sandbox {
			sb := testSandbox("x", agentOpenCode, web, vm)
			sb.ID = ""
			return sb
		}},
		{"dot id", func(web, vm int) *sandbox.Sandbox {
			sb := testSandbox("x", agentOpenCode, web, vm)
			sb.ID = "."
			return sb
		}},
		{"dotdot id", func(web, vm int) *sandbox.Sandbox {
			sb := testSandbox("x", agentOpenCode, web, vm)
			sb.ID = ".."
			return sb
		}},
		{"slash id", func(web, vm int) *sandbox.Sandbox {
			sb := testSandbox("x", agentOpenCode, web, vm)
			sb.ID = "a/b"
			return sb
		}},
		{"backslash id", func(web, vm int) *sandbox.Sandbox {
			sb := testSandbox("x", agentOpenCode, web, vm)
			sb.ID = `a\b`
			return sb
		}},
		{"traversal id", func(web, vm int) *sandbox.Sandbox {
			sb := testSandbox("x", agentOpenCode, web, vm)
			sb.ID = "../../etc"
			return sb
		}},
		{"unknown agent", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", "claude", web, vm); return sb }},
		{"empty agent", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", "", web, vm); return sb }},
		{"agent wrong case", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", "OpenCode", web, vm); return sb }},
		{"agentweb zero", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", agentOpenCode, 0, vm); return sb }},
		{"agentweb negative", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", agentOpenCode, -1, vm); return sb }},
		{"agentweb too high", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", agentOpenCode, 65536, vm); return sb }},
		{"agentvm zero", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", agentOpenCode, web, 0); return sb }},
		{"agentvm too high", func(web, vm int) *sandbox.Sandbox { sb := testSandbox("x", agentOpenCode, web, 65536); return sb }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pa := newPortAllocator(t)
			web, vm := pa.pair()
			m := testManager(t, pa, t.TempDir(), nil, nil)
			defer m.Close()
			sb := tc.sb(web, vm)
			before := runtime.NumGoroutine()
			if err := m.Add(sb); err == nil {
				t.Fatalf("Add(%s): want error, got nil", tc.name)
			}
			if sb != nil {
				// The sandbox's own AgentWeb port must never be bound.
				assertPortClosed(t, web)
			}
			time.Sleep(50 * time.Millisecond)
			if after := runtime.NumGoroutine(); after-before > 2 {
				t.Errorf("rejected Add(%s) leaked goroutines: %d -> %d", tc.name, before, after)
			}
		})
	}
}

// TestManagerNilReceiver pins that the manager methods tolerate a nil
// receiver: errors instead of panics, no-ops for the void methods.
func TestManagerNilReceiver(t *testing.T) {
	var m *Manager
	if err := m.Add(testSandbox("sb-nil", agentOpenCode, 12345, 12346)); err == nil {
		t.Error("Add on a nil Manager: want error, got nil")
	}
	if errs := m.Sync(nil); len(errs) != 0 {
		t.Errorf("Sync on a nil Manager = %v, want empty map", errs)
	}
	m.Remove("sb-nil") // must not panic
	m.Close()          // must not panic
}

// TestManagerRemoveClosesListenerAndCancelsStream pins the removal contract:
// Remove cancels an in-flight SSE/streaming request promptly, returns within
// the bounded timeout, closes the listener (new dials refused), is idempotent,
// and the upstream handler observes the cancellation.
func TestManagerRemoveClosesListenerAndCancelsStream(t *testing.T) {
	pa := newPortAllocator(t)
	web, vm := pa.pair()

	started := make(chan struct{})
	var stopped int64
	startUpstream(t, vm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("upstream: ResponseWriter is not a Flusher")
			return
		}
		_, _ = fmt.Fprint(w, "data: start\n\n")
		flusher.Flush()
		close(started)
		n := 0
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				atomic.AddInt64(&stopped, 1)
				return
			case <-ticker.C:
				if _, err := fmt.Fprintf(w, "data: %d\n\n", n); err != nil {
					atomic.AddInt64(&stopped, 1)
					return
				}
				flusher.Flush()
				n++
			}
		}
	}))

	stateDir := t.TempDir()
	writeEnvFile(t, sandbox.PathsFor(stateDir, "sb-stream").EnvFile, "OPENCODE_PASSWORD=stream-pw\n")
	m := testManager(t, pa, stateDir, nil, nil)
	defer m.Close()
	if err := m.Add(testSandbox("sb-stream", agentOpenCode, web, vm)); err != nil {
		t.Fatalf("Add: %v", err)
	}

	resp := agentGet(t, web, "/stream")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	deadline := time.Now().Add(2 * time.Second)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading first stream chunk: %v", err)
		}
		if strings.HasPrefix(line, "data: start") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first stream chunk never arrived")
		}
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the upstream stream handler never started")
	}

	// Remove must return promptly even with the stream in flight.
	removed := make(chan struct{})
	go func() { m.Remove("sb-stream"); close(removed) }()
	select {
	case <-removed:
	case <-time.After(3 * time.Second):
		t.Fatal("Remove with an in-flight stream did not return within 3s")
	}

	// The client sees the stream terminate within 2s.
	streamEnded := make(chan error, 1)
	go func() {
		for {
			if _, err := br.ReadString('\n'); err != nil {
				streamEnded <- err
				return
			}
		}
	}()
	select {
	case err := <-streamEnded:
		t.Logf("stream read ended with: %v", err)
	case <-time.After(2 * time.Second):
		t.Error("the in-flight stream did not terminate within 2s of Remove")
	}

	// The listener is gone: new connections are refused.
	assertPortClosed(t, web)

	// The upstream handler observed the cancellation.
	deadline = time.Now().Add(2 * time.Second)
	for atomic.LoadInt64(&stopped) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt64(&stopped) == 0 {
		t.Error("the upstream stream handler never observed cancellation")
	}

	// Remove is idempotent: unknown IDs are no-ops.
	m.Remove("sb-stream")
	m.Remove("never-registered")
	assertPortClosed(t, web)
}

// TestManagerCloseRemovesAll pins that Close tears every listener down and is
// itself idempotent.
func TestManagerCloseRemovesAll(t *testing.T) {
	pa := newPortAllocator(t)
	w1, v1 := pa.pair()
	w2, v2 := pa.pair()
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	startUpstream(t, v1, okHandler)
	startUpstream(t, v2, okHandler)

	m := testManager(t, pa, t.TempDir(), nil, nil)
	if err := m.Add(testSandbox("sb-c1", agentOpenCode, w1, v1)); err != nil {
		t.Fatalf("Add sb-c1: %v", err)
	}
	if err := m.Add(testSandbox("sb-c2", agentHermes, w2, v2)); err != nil {
		t.Fatalf("Add sb-c2: %v", err)
	}
	assertPortOpen(t, w1)
	assertPortOpen(t, w2)

	m.Close()
	assertPortClosed(t, w1)
	assertPortClosed(t, w2)
	m.Close() // idempotent
}

// TestManagerListenerHeaderTimeouts pins the pre-auth connection hygiene on
// every manager listener: ReadHeaderTimeout bounds the Slowloris window on
// the 0.0.0.0-bound agent port, because header parsing happens before the
// session gate — the repo-wide 10s convention (daemon main, webpipe). The
// companion assertion pins ReadTimeout/WriteTimeout at zero: those would cut
// long agent turns and SSE streams (the §1.5 ResponseHeaderTimeout: 0
// rationale) and must never be added. The pin fails on the zero value, so it
// genuinely fails if the timeout is ever removed.
func TestManagerListenerHeaderTimeouts(t *testing.T) {
	pa := newPortAllocator(t)
	web, vm := pa.pair()
	startUpstream(t, vm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))

	m := testManager(t, pa, t.TempDir(), nil, nil)
	defer m.Close()
	sb := testSandbox("sb-timeout", agentOpenCode, web, vm)
	if err := m.Add(sb); err != nil {
		t.Fatalf("Add: %v", err)
	}

	m.mu.Lock()
	l := m.listeners[sb.ID]
	m.mu.Unlock()
	if l == nil {
		t.Fatal("Add did not register the listener")
	}
	if got := l.srv.ReadHeaderTimeout; got != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s (pre-auth Slowloris hygiene on a 0.0.0.0 listener)", got)
	}
	if l.srv.ReadTimeout != 0 || l.srv.WriteTimeout != 0 {
		t.Errorf("ReadTimeout/WriteTimeout = %v/%v, want 0/0 (must not cut long agent turns or SSE)",
			l.srv.ReadTimeout, l.srv.WriteTimeout)
	}
}

// TestManagerSyncAddsRemovesAndReportsErrors pins the reconciliation: Sync
// binds what is registered, removes what is not, reports per-sandbox errors
// in the returned map while every other sandbox still binds, and never starts
// a listener for a rejected sandbox.
func TestManagerSyncAddsRemovesAndReportsErrors(t *testing.T) {
	pa := newPortAllocator(t)
	w1, v1 := pa.pair()
	w2, v2 := pa.pair()
	w3, v3 := pa.pair()
	w4, v4 := pa.pair()
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	startUpstream(t, v1, okHandler)
	startUpstream(t, v2, okHandler)

	logs := &mgrLog{}
	m := testManager(t, pa, t.TempDir(), logs, nil)
	defer m.Close()

	sb1 := testSandbox("sb-s1", agentOpenCode, w1, v1)
	sb2 := testSandbox("sb-s2", agentOpenCode, w2, v2)
	sbBadAgent := testSandbox("sb-s3", "claude", w3, v3)
	sbBusy := testSandbox("sb-s4", agentOpenCode, w4, v4)

	// 1. Sync binds everything registered.
	if errs := m.Sync([]*sandbox.Sandbox{sb1, sb2}); len(errs) != 0 {
		t.Fatalf("Sync = %v, want no errors", errs)
	}
	assertPortOpen(t, w1)
	assertPortOpen(t, w2)

	// 2. Sync removes stale listeners and keeps the rest.
	if errs := m.Sync([]*sandbox.Sandbox{sb1}); len(errs) != 0 {
		t.Fatalf("Sync = %v, want no errors", errs)
	}
	assertPortOpen(t, w1)
	assertPortClosed(t, w2)

	// 3. A bind failure is reported per sandbox while the others still bind,
	//    and the failure is logged.
	busy, err := net.Listen("tcp", fmt.Sprintf(":%d", w4))
	if err != nil {
		t.Fatalf("occupy port %d: %v", w4, err)
	}
	errs := m.Sync([]*sandbox.Sandbox{sb1, sbBusy})
	if len(errs) != 1 {
		t.Fatalf("Sync errors = %v, want exactly the busy-port sandbox", errs)
	}
	if _, ok := errs["sb-s4"]; !ok {
		t.Errorf("Sync errors missing sb-s4: %v", errs)
	}
	assertPortOpen(t, w1)
	if !logs.contains("sb-s4") {
		t.Errorf("the bind failure was not logged: %q", logs.all())
	}

	// 4. Once the port frees, the same sandbox binds.
	busy.Close()
	if err := m.Add(sbBusy); err != nil {
		t.Fatalf("Add after the port freed: %v", err)
	}
	assertPortOpen(t, w4)

	// 5. A nil entry is skipped, not an error; an invalid sandbox is reported
	//    without stopping the others.
	errs = m.Sync([]*sandbox.Sandbox{nil, sbBadAgent, sb1})
	if len(errs) != 1 {
		t.Fatalf("Sync errors = %v, want exactly sb-s3", errs)
	}
	if _, ok := errs["sb-s3"]; !ok {
		t.Errorf("Sync errors missing sb-s3: %v", errs)
	}
	assertPortClosed(t, w3) // never bound
	assertPortOpen(t, w1)

	// 6. A nil list removes everything.
	if errs := m.Sync(nil); len(errs) != 0 {
		t.Fatalf("Sync(nil) = %v, want no errors", errs)
	}
	assertPortClosed(t, w1)
	assertPortClosed(t, w4)
}

// TestManagerOpenCodeCredentialFlow pins the read-only credential cache
// end to end: the cached password is injected as Basic auth upstream; reads
// never create or modify the .env; a same-size rewrite with a new mtime and a
// size-change-only rewrite both invalidate the cache; a missing or blank
// password fails closed with 502 and zero upstream dials; and no log line
// ever carries a password.
func TestManagerOpenCodeCredentialFlow(t *testing.T) {
	pa := newPortAllocator(t)
	web, vm := pa.pair()

	var authMu sync.Mutex
	var lastAuth string
	var hits int64
	startUpstream(t, vm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		authMu.Lock()
		lastAuth = r.Header.Get("Authorization")
		authMu.Unlock()
		_, _ = io.WriteString(w, "agent-ui")
	}))

	logs := &mgrLog{}
	stateDir := t.TempDir()
	envPath := sandbox.PathsFor(stateDir, "sb-cred").EnvFile
	envWith := func(pw string) string {
		return "LLM_API_KEY=\nOPENCODE_PASSWORD=" + pw + "\nHERMES_PASSWORD=\n"
	}
	writeEnvFile(t, envPath, envWith("pw-one"))
	info, err := os.Stat(envPath)
	if err != nil {
		t.Fatal(err)
	}
	mtime1 := info.ModTime()
	before, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	wantAuth := func(pw string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("opencode:"+pw))
	}
	lastAuthorization := func() string {
		authMu.Lock()
		defer authMu.Unlock()
		return lastAuth
	}

	m := testManager(t, pa, stateDir, logs, nil)
	defer m.Close()
	if err := m.Add(testSandbox("sb-cred", agentOpenCode, web, vm)); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// 1. The cached credential is injected upstream.
	resp := agentGet(t, web, "/?a=b")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "agent-ui" {
		t.Fatalf("first request = %d %q, want 200 agent-ui", resp.StatusCode, body)
	}
	if got := lastAuthorization(); got != wantAuth("pw-one") {
		t.Errorf("Authorization = %q, want %q", got, wantAuth("pw-one"))
	}

	// 2. Reads never create or modify the env file.
	after, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("env bytes changed by reads:\ngot  %q\nwant %q", after, before)
	}
	info, err = os.Stat(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(mtime1) {
		t.Errorf("env mtime changed by reads: %v -> %v", mtime1, info.ModTime())
	}

	// 3. Same-size rewrite with a new mtime invalidates the cache.
	mtime2 := mtime1.Add(time.Hour)
	writeEnvFile(t, envPath, envWith("pw-two")) // same byte length as pw-one
	if err := os.Chtimes(envPath, mtime2, mtime2); err != nil {
		t.Fatal(err)
	}
	resp = agentGet(t, web, "/")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status after mtime-only rotation = %d, want 200", resp.StatusCode)
	}
	if got := lastAuthorization(); got != wantAuth("pw-two") {
		t.Errorf("Authorization after mtime-only rotation = %q, want %q", got, wantAuth("pw-two"))
	}

	// 4. Size-change-only rewrite (mtime pinned back to the cached value)
	// invalidates the cache: only the size differs.
	writeEnvFile(t, envPath, envWith("pw-three")) // different byte length
	if err := os.Chtimes(envPath, mtime2, mtime2); err != nil {
		t.Fatal(err)
	}
	resp = agentGet(t, web, "/")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status after size-only rotation = %d, want 200", resp.StatusCode)
	}
	if got := lastAuthorization(); got != wantAuth("pw-three") {
		t.Errorf("Authorization after size-only rotation = %q, want %q", got, wantAuth("pw-three"))
	}

	// 5. A missing env file fails closed: 502, zero new upstream dials, and
	//    the file is never created by the read.
	hitsBefore := atomic.LoadInt64(&hits)
	if err := os.Remove(envPath); err != nil {
		t.Fatal(err)
	}
	resp = agentGet(t, web, "/")
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status with a missing env = %d, want 502", resp.StatusCode)
	}
	if n := atomic.LoadInt64(&hits); n != hitsBefore {
		t.Errorf("upstream dials with a missing env = %d, want %d (no change)", n, hitsBefore)
	}
	if _, err := os.Stat(envPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the credential read created %q: %v", envPath, err)
	}

	// 6. A blank password stays blank and fails closed.
	writeEnvFile(t, envPath, envWith(""))
	hitsBefore = atomic.LoadInt64(&hits)
	resp = agentGet(t, web, "/")
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status with a blank password = %d, want 502", resp.StatusCode)
	}
	if n := atomic.LoadInt64(&hits); n != hitsBefore {
		t.Errorf("upstream dials with a blank password = %d, want %d (no change)", n, hitsBefore)
	}

	// 7. No log line ever carries a password or an auth header.
	for _, secret := range []string{"pw-one", "pw-two", "pw-three", "Authorization", "Basic "} {
		if logs.contains(secret) {
			t.Errorf("log line carries secret material %q: %q", secret, logs.all())
		}
	}
}

// TestManagerHermesRotationInvalidatesJar pins the §1.6 credential-revision
// behavior through the real manager: the first request logs the hermes
// upstream in with the cached password, and after a password rotation the jar
// logs in again with the new password and the old session cookie is never
// sent.
func TestManagerHermesRotationInvalidatesJar(t *testing.T) {
	pa := newPortAllocator(t)
	web, vm := pa.pair()

	var st struct {
		mu           sync.Mutex
		logins       int
		lastPassword string
		lastCookie   string
	}
	startUpstream(t, vm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/auth/login" {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<12))
			var in struct {
				Password string `json:"password"`
			}
			_ = json.Unmarshal(body, &in)
			st.mu.Lock()
			st.logins++
			st.lastPassword = in.Password
			n := st.logins
			st.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "hermes_session", Value: fmt.Sprintf("sess-%d", n), Path: "/", HttpOnly: true})
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		st.mu.Lock()
		st.lastCookie = r.Header.Get("Cookie")
		st.mu.Unlock()
		_, _ = io.WriteString(w, "hermes-ui")
	}))

	stateDir := t.TempDir()
	envPath := sandbox.PathsFor(stateDir, "sb-hm").EnvFile
	writeEnvFile(t, envPath, "HERMES_PASSWORD=pw-one\n")
	info, err := os.Stat(envPath)
	if err != nil {
		t.Fatal(err)
	}

	m := testManager(t, pa, stateDir, nil, nil)
	defer m.Close()
	if err := m.Add(testSandbox("sb-hm", agentHermes, web, vm)); err != nil {
		t.Fatalf("Add: %v", err)
	}

	resp := agentGet(t, web, "/")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "hermes-ui" {
		t.Fatalf("first request = %d %q, want 200 hermes-ui", resp.StatusCode, body)
	}
	st.mu.Lock()
	if st.logins != 1 || st.lastPassword != "pw-one" || st.lastCookie != "hermes_session=sess-1" {
		t.Errorf("after first request: logins=%d password=%q cookie=%q, want 1/pw-one/hermes_session=sess-1",
			st.logins, st.lastPassword, st.lastCookie)
	}
	st.mu.Unlock()

	// Rotate the password: same-size rewrite with a new mtime.
	rewriteEnv(t, envPath, "HERMES_PASSWORD=pw-two\n", info.ModTime().Add(time.Hour))

	resp = agentGet(t, web, "/")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status after rotation = %d, want 200", resp.StatusCode)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.logins != 2 {
		t.Errorf("logins = %d, want 2 (the credential revision change must re-login)", st.logins)
	}
	if st.lastPassword != "pw-two" {
		t.Errorf("login password = %q, want pw-two", st.lastPassword)
	}
	if st.lastCookie != "hermes_session=sess-2" {
		t.Errorf("cookie after rotation = %q, want the fresh sess-2 (the old session cookie must never be sent)", st.lastCookie)
	}
}

// TestCredCacheReReadsOnModTimeOrSizeChange pins the cache directly for the
// precise invalidation cases: a same-size rewrite with a new mtime re-reads,
// a size-change-only rewrite with the mtime pinned re-reads, an unchanged
// file is served from cache, and every stat/read failure returns an error
// instead of stale or empty credentials. Reads never create or modify the
// file.
func TestCredCacheReReadsOnModTimeOrSizeChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	writeEnvFile(t, path, "OPENCODE_PASSWORD=aaa\n")
	c := &credCache{path: path}

	env, err := c.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if env.OpenCodePassword != "aaa" {
		t.Fatalf("first load = %q, want aaa", env.OpenCodePassword)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mtime1 := info.ModTime()

	// Same size, new mtime -> must re-read.
	writeEnvFile(t, path, "OPENCODE_PASSWORD=bbb\n") // same byte length
	if err := os.Chtimes(path, mtime1.Add(time.Hour), mtime1.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	env, err = c.load()
	if err != nil {
		t.Fatalf("load after mtime-only change: %v", err)
	}
	if env.OpenCodePassword != "bbb" {
		t.Errorf("after mtime-only change = %q, want bbb (stale cache served)", env.OpenCodePassword)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mtime2 := info.ModTime()

	// Different size with the mtime pinned back -> must re-read via size.
	writeEnvFile(t, path, "OPENCODE_PASSWORD=cccc\n")
	if err := os.Chtimes(path, mtime2, mtime2); err != nil {
		t.Fatal(err)
	}
	env, err = c.load()
	if err != nil {
		t.Fatalf("load after size-only change: %v", err)
	}
	if env.OpenCodePassword != "cccc" {
		t.Errorf("after size-only change = %q, want cccc (stale cache served)", env.OpenCodePassword)
	}

	// Unchanged file -> cached, stable.
	env, err = c.load()
	if err != nil {
		t.Fatalf("load unchanged: %v", err)
	}
	if env.OpenCodePassword != "cccc" {
		t.Errorf("unchanged load = %q, want cccc", env.OpenCodePassword)
	}

	// Missing file -> error, never the stale env.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := c.load(); err == nil {
		t.Error("load with a missing file: want error, got a stale env")
	}
	// Recreated -> loads again.
	writeEnvFile(t, path, "OPENCODE_PASSWORD=ddd\n")
	env, err = c.load()
	if err != nil {
		t.Fatalf("load after recreate: %v", err)
	}
	if env.OpenCodePassword != "ddd" {
		t.Errorf("after recreate = %q, want ddd", env.OpenCodePassword)
	}

	// Read error (the path is a directory) -> error.
	dirPath := filepath.Join(dir, "dir-env")
	if err := os.Mkdir(dirPath, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (&credCache{path: dirPath}).load(); err == nil {
		t.Error("load with an unreadable env path: want error")
	}

	// A missing nested env path is never created by a load.
	missing := filepath.Join(dir, "nope", ".env")
	if _, err := (&credCache{path: missing}).load(); err == nil {
		t.Error("load with a missing nested path: want error")
	}
	if _, err := os.Stat(filepath.Join(dir, "nope")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("credCache load created directories: %v", err)
	}
}

// TestManagerConcurrentAddRemoveSyncClose hammers the lifecycle with
// concurrent Add/Remove/Sync/nil-Add across real ports; run under -race it
// pins the locking discipline (no deadlock, no data race, no half state).
func TestManagerConcurrentAddRemoveSyncClose(t *testing.T) {
	pa := newPortAllocator(t)
	const n = 4
	sbs := make([]*sandbox.Sandbox, n)
	for i := range sbs {
		web, vm := pa.pair()
		sbs[i] = testSandbox(fmt.Sprintf("sb-race-%d", i), agentOpenCode, web, vm)
	}

	m := testManager(t, pa, t.TempDir(), nil, nil)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	worker := func(id int) {
		defer wg.Done()
		for j := 1; ; j++ {
			select {
			case <-stop:
				return
			default:
			}
			i := (id + j) % n
			switch (id + j) % 5 {
			case 0:
				_ = m.Add(sbs[i])
			case 1:
				m.Remove(sbs[i].ID)
			case 2:
				_ = m.Sync([]*sandbox.Sandbox{sbs[i], sbs[(i+1)%n]})
			case 3:
				_ = m.Add(nil)
			case 4:
				m.Remove("never-" + strconv.Itoa(j))
			}
		}
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go worker(i)
	}
	time.Sleep(200 * time.Millisecond)
	close(stop)
	wg.Wait()
	m.Close()

	for _, sb := range sbs {
		assertPortClosed(t, sb.Ports.AgentWeb)
	}
}
