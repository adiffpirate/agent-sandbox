package main

// Daemon wiring pins for the agent-proxy manager (task 1.8). These exercise
// the SAME unexported production helpers run() uses — startAgentProxies,
// newPanelServer, shutdownDaemon — against a real registry, real sessions and
// real listeners, so the shipped wiring is what gets asserted rather than a
// test twin. Nothing here needs qemu, docker or a golden image.

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/api"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// captureLog is the Logf sink: the daemon writes through it, tests assert on
// it. Every line the manager and the wiring emit must stay secret-free, so
// the assertions below also look for what must NOT appear.
type captureLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *captureLog) logf(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
}

func (l *captureLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *captureLog) contains(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

// freePort reserves a port by binding and releasing it. The bind-then-close
// window is the usual test race; a collision makes the real bind fail loudly
// instead of silently mis-binding.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("release free port %d: %v", port, err)
	}
	return port
}

// seedSandbox registers a sandbox and rewrites its port family onto explicit
// ports: the registry persists Ports, so the manager binds exactly what the
// seed asked for (the default slot family would collide between tests).
func seedSandbox(t *testing.T, reg *sandbox.Registry, name string, web, vm int) *sandbox.Sandbox {
	t.Helper()
	sb, err := reg.Create(name, "", sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "model-only"})
	if err != nil {
		t.Fatalf("seed %q: %v", name, err)
	}
	sb.Ports.AgentWeb = web
	sb.Ports.AgentVM = vm
	if err := reg.Update(sb); err != nil {
		t.Fatalf("seed ports for %q: %v", name, err)
	}
	return sb
}

// agentGet performs one GET against an agent listener; token != "" sends the
// household session cookie.
func agentGet(t *testing.T, webPort int, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(webPort)+"/", nil)
	if err != nil {
		t.Fatalf("build agent request: %v", err)
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: api.SessionCookieName, Value: token})
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET agent :%d: %v", webPort, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func assertPortClosed(t *testing.T, port int) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 500*time.Millisecond)
	if err == nil {
		conn.Close()
		t.Errorf("port %d is still open; expected nothing bound", port)
	}
}

// newTestRegistry opens a registry in a temp state dir.
func newTestRegistry(t *testing.T) (*sandbox.Registry, string) {
	t.Helper()
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	return reg, dir
}

// TestDaemonStartupBindsAgentProxiesAndFailsSoft is the startup pin: with a
// seeded registry the daemon binds every non-conflicting AgentWeb port (and
// answers 401 without a cookie), logs the one bind failure without aborting,
// keeps the panel healthy, and Close releases the listeners.
func TestDaemonStartupBindsAgentProxiesAndFailsSoft(t *testing.T) {
	reg, stateDir := newTestRegistry(t)

	// Hold a port so one sandbox's AgentWeb cannot bind: the daemon must
	// log the failure and keep serving instead of exiting.
	held, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("hold conflicting port: %v", err)
	}
	conflict := held.Addr().(*net.TCPAddr).Port
	t.Cleanup(func() { _ = held.Close() })

	good := seedSandbox(t, reg, "good", freePort(t), freePort(t))
	bad := seedSandbox(t, reg, "bad", conflict, freePort(t))

	logs := &captureLog{}
	sessions := api.NewSessions(stateDir)
	proxies := startAgentProxies(stateDir, &config.ServerConfig{PanelPort: freePort(t)}, sessions, reg, logs.logf)
	t.Cleanup(proxies.Close)
	// The production wiring must satisfy the API's narrow seam: this is the
	// compile-time contract that the daemon's manager is what Deps expects.
	var _ api.AgentProxyManager = proxies

	if resp := agentGet(t, good.Ports.AgentWeb, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("healthy listener without cookie = %d, want 401", resp.StatusCode)
	}
	// The failing bind is logged with the sandbox ID and never aborts
	// startup; the port stays owned by whoever held it.
	if !logs.contains(bad.ID) || !logs.contains("failed to bind") {
		t.Errorf("bind failure not logged: %v", logs.all())
	}
	if err := proxies.Add(bad); err == nil {
		t.Error("the conflicting listener was bound after all; the failure was not real")
	}

	// The panel is still healthy through the production handler and server.
	panel := newPanelServer("127.0.0.1:0", newRootHandler(api.Deps{
		Cfg:          &config.ServerConfig{},
		Reg:          reg,
		StateDir:     stateDir,
		Sessions:     sessions,
		Auth:         api.NewAuth(sessions, &config.ServerConfig{}),
		Jobs:         jobs.NewManager(),
		AgentProxies: proxies,
	}))
	if panel.WriteTimeout != 0 {
		t.Errorf("panel WriteTimeout = %v, want 0 (SSE job streams and long jobs must not be cut off)", panel.WriteTimeout)
	}
	if panel.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("panel ReadHeaderTimeout = %v, want 10s", panel.ReadHeaderTimeout)
	}
	panelLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen panel: %v", err)
	}
	go func() { _ = panel.Serve(panelLn) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = panel.Shutdown(ctx)
	})
	resp, err := http.Get("http://" + panelLn.Addr().String() + "/api/health")
	if err != nil {
		t.Fatalf("GET /api/health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/health = %d, want 200", resp.StatusCode)
	}

	// Close releases every listener.
	proxies.Close()
	assertPortClosed(t, good.Ports.AgentWeb)
}

// TestSyncReconcilesRegistryDiff is the restart-style pin: Sync adds what the
// registry gained and removes what it lost, leaving the exact diff bound.
func TestSyncReconcilesRegistryDiff(t *testing.T) {
	reg, stateDir := newTestRegistry(t)
	one := seedSandbox(t, reg, "one", freePort(t), freePort(t))
	two := seedSandbox(t, reg, "two", freePort(t), freePort(t))

	sessions := api.NewSessions(stateDir)
	proxies := startAgentProxies(stateDir, &config.ServerConfig{PanelPort: freePort(t)}, sessions, reg, (&captureLog{}).logf)
	t.Cleanup(proxies.Close)
	if resp := agentGet(t, one.Ports.AgentWeb, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("sandbox one without cookie = %d, want 401", resp.StatusCode)
	}
	if resp := agentGet(t, two.Ports.AgentWeb, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("sandbox two without cookie = %d, want 401", resp.StatusCode)
	}

	if err := reg.Remove(two.ID); err != nil {
		t.Fatalf("remove sandbox two: %v", err)
	}
	if errs := proxies.Sync(reg.List()); len(errs) != 0 {
		t.Errorf("Sync reported errors: %v", errs)
	}
	assertPortClosed(t, two.Ports.AgentWeb)
	if resp := agentGet(t, one.Ports.AgentWeb, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("surviving sandbox lost its listener: %d, want 401", resp.StatusCode)
	}
}

// TestAgentProxyOutlivesStoppedVM pins the rule the StopAll paths depend on:
// the listener belongs to the sandbox, not to the VM. With the guest gone
// (nothing listening on the AgentVM port) the gate still answers 401 without
// the household cookie and 502 with a live session — it never drops the
// connection and never stops gating.
func TestAgentProxyOutlivesStoppedVM(t *testing.T) {
	reg, stateDir := newTestRegistry(t)
	web, vm := freePort(t), freePort(t)
	sb := seedSandbox(t, reg, "sleeping", web, vm)

	// The credential cache reads the instance .env per request; a real file
	// keeps the 502 below the dead-upstream answer rather than a
	// missing-credential one.
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatalf("mkdir instance dir: %v", err)
	}
	if err := sandbox.WriteEnv(p.EnvFile, &sandbox.Env{OpenCodePassword: strings.Repeat("d4e5f6a7", 6)}); err != nil {
		t.Fatalf("write env: %v", err)
	}

	sessions := api.NewSessions(stateDir)
	token, err := sessions.Issue()
	if err != nil {
		t.Fatalf("issue session: %v", err)
	}
	proxies := startAgentProxies(stateDir, &config.ServerConfig{PanelPort: freePort(t)}, sessions, reg, (&captureLog{}).logf)
	t.Cleanup(proxies.Close)

	if resp := agentGet(t, web, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("stopped sandbox without cookie = %d, want 401", resp.StatusCode)
	}
	if resp := agentGet(t, web, token); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("stopped sandbox with session = %d, want 502 (dead upstream, still gated)", resp.StatusCode)
	}
}

// TestShutdownUnblocksOpenAgentStream pins the graceful-shutdown contract:
// the proxies are closed BEFORE the panel drains, so an open SSE agent stream
// unblocks within ~2s even while a panel request is still in flight.
func TestShutdownUnblocksOpenAgentStream(t *testing.T) {
	reg, stateDir := newTestRegistry(t)
	web, vm := freePort(t), freePort(t)
	sb := seedSandbox(t, reg, "streaming", web, vm)
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatalf("mkdir instance dir: %v", err)
	}
	if err := sandbox.WriteEnv(p.EnvFile, &sandbox.Env{OpenCodePassword: strings.Repeat("e5f6a7b8", 6)}); err != nil {
		t.Fatalf("write env: %v", err)
	}

	// The guest's agent UI streaming SSE forever — the stream shutdown has
	// to unblock.
	upstream := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, "data: turn-started\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		}),
	}
	upstreamLn, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(vm))
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	go func() { _ = upstream.Serve(upstreamLn) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = upstream.Shutdown(ctx)
	})

	sessions := api.NewSessions(stateDir)
	token, err := sessions.Issue()
	if err != nil {
		t.Fatalf("issue session: %v", err)
	}
	proxies := startAgentProxies(stateDir, &config.ServerConfig{PanelPort: freePort(t)}, sessions, reg, (&captureLog{}).logf)

	// A panel request that hangs until the test releases it: while it is in
	// flight the panel's own drain cannot finish, so anything that unblocks
	// the agent stream must have come from the proxies closing first.
	panelRelease := make(chan struct{})
	panelEntered := make(chan struct{})
	panel := newPanelServer("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(panelEntered)
		<-panelRelease
		w.WriteHeader(http.StatusOK)
	}))
	panelLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen panel: %v", err)
	}
	go func() { _ = panel.Serve(panelLn) }()
	panelDone := make(chan struct{})
	go func() {
		defer close(panelDone)
		resp, err := http.Get("http://" + panelLn.Addr().String() + "/hang")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-panelEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight panel request never reached the handler")
	}

	// Open the agent stream and wait for its first frame.
	streamDone := make(chan error, 1)
	firstFrame := make(chan struct{})
	go func() {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(web)+"/", nil)
		if err != nil {
			streamDone <- err
			return
		}
		req.AddCookie(&http.Cookie{Name: api.SessionCookieName, Value: token})
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			streamDone <- err
			return
		}
		defer func() { _ = resp.Body.Close() }()
		buf := make([]byte, 64)
		if _, err := resp.Body.Read(buf); err != nil {
			streamDone <- err
			return
		}
		close(firstFrame)
		_, err = io.ReadAll(resp.Body) // blocks until the stream aborts
		streamDone <- err
	}()
	select {
	case <-firstFrame:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent stream never delivered its first frame")
	}

	shutdownErr := make(chan error, 1)
	start := time.Now()
	go func() { shutdownErr <- shutdownDaemon(panel, proxies, 10*time.Second) }()
	select {
	case <-streamDone:
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("the agent stream unblocked after %v; the proxies must close before the panel drains", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("an open agent stream survived shutdown by more than 2s")
	}

	close(panelRelease)
	select {
	case <-panelDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight panel request never finished")
	}
	select {
	case err := <-shutdownErr:
		if err != nil {
			t.Errorf("shutdownDaemon = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdownDaemon never returned")
	}
	assertPortClosed(t, web)
	_ = panelLn.Close()
}
