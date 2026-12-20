package main

// Startup-ordering pins for the legacy haproxy retirement (task 1.9). These
// drive the REAL run() with a substituted retirement seam: a retirement error
// must fail startup (nonzero) BEFORE the panel or any agent proxy listener
// binds, and a successful retirement must run BEFORE the proxy manager binds
// the AgentWeb port the legacy process just released. Nothing here needs
// qemu, docker, haproxy or a golden image.

import (
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// TestRetirementErrorFailsStartupBeforeServing: a retirement error must make
// run() return an error naming the affected sandbox, and neither the panel
// port nor the sandbox's AgentWeb proxy port may be bound or served — the
// daemon must never come up with a possible raw legacy bypass alive.
func TestRetirementErrorFailsStartupBeforeServing(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	web, vmPort := freePort(t), freePort(t)
	sb := seedSandbox(t, reg, "wedged-legacy", web, vmPort)
	if err := reg.Close(); err != nil {
		t.Fatalf("close registry: %v", err)
	}

	panelPort := freePort(t)
	old := retireLegacyAgentFrontends
	t.Cleanup(func() { retireLegacyAgentFrontends = old })
	calls := 0
	retireLegacyAgentFrontends = func(r *sandbox.Registry, stateDir string, _ *config.ServerConfig, _ func(string)) ([]string, map[string]error) {
		calls++
		if stateDir != dir {
			t.Errorf("retirement got state dir %q, want %q", stateDir, dir)
		}
		return nil, map[string]error{sb.ID: errors.New("haproxy pid 4242 survived SIGKILL")}
	}

	runErr := run([]string{"serve", "--state", dir, "--panel-port", strconv.Itoa(panelPort)})
	if runErr == nil {
		t.Fatal("run() succeeded despite a retirement error; startup must fail closed")
	}
	if !strings.Contains(runErr.Error(), sb.ID) {
		t.Errorf("startup error %q does not name the affected sandbox %s", runErr, sb.ID)
	}
	if calls != 1 {
		t.Fatalf("retirement seam ran %d times, want 1", calls)
	}
	// Fail closed: no panel listener, no agent proxy listener.
	assertPortClosed(t, panelPort)
	assertPortClosed(t, web)
}

// TestRetirementRunsBeforeAgentProxyBind pins the startup ORDER: the
// retirement must run BEFORE the proxy manager binds. A fake legacy holder
// owns 0.0.0.0:<AgentWeb> (the exact bind the raw frontend used to hold); the
// fake retirement releases it — as the real one stops the legacy process —
// and the proxy then binds the port and answers 401 without a cookie. Had the
// proxy bound first, the held port would have made the bind fail and nothing
// would ever answer.
func TestRetirementRunsBeforeAgentProxyBind(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	web, vmPort := freePort(t), freePort(t)
	sb := seedSandbox(t, reg, "legacy-holder", web, vmPort)
	if err := reg.Close(); err != nil {
		t.Fatalf("close registry: %v", err)
	}

	// The "legacy haproxy": a real listener on the AgentWeb port.
	blocker, err := net.Listen("tcp", "0.0.0.0:"+strconv.Itoa(web))
	if err != nil {
		t.Fatalf("hold legacy AgentWeb port: %v", err)
	}
	t.Cleanup(func() { _ = blocker.Close() })

	panelPort := freePort(t)
	old := retireLegacyAgentFrontends
	t.Cleanup(func() { retireLegacyAgentFrontends = old })
	retired := 0
	retireLegacyAgentFrontends = func(_ *sandbox.Registry, _ string, _ *config.ServerConfig, _ func(string)) ([]string, map[string]error) {
		retired++
		if err := blocker.Close(); err != nil {
			t.Errorf("release the legacy holder: %v", err)
		}
		return []string{sb.ID}, map[string]error{}
	}

	// run() serves until a signal: arm our own handler FIRST so the SIGTERM
	// below can never hit the test process with the default disposition,
	// whichever of the two handlers registers first.
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(term) })

	runDone := make(chan error, 1)
	runFinished := make(chan struct{})
	go func() {
		defer close(runFinished)
		runDone <- run([]string{"serve", "--state", dir, "--panel-port", strconv.Itoa(panelPort)})
	}()

	// The proxy must pick up the released AgentWeb port and answer 401.
	deadline := time.Now().Add(10 * time.Second)
	var resp *http.Response
	for time.Now().Before(deadline) {
		select {
		case err := <-runDone:
			t.Fatalf("run() exited early: %v", err)
		default:
		}
		req, reqErr := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(web)+"/", nil)
		if reqErr != nil {
			t.Fatalf("build agent request: %v", reqErr)
		}
		if r, doErr := (&http.Client{Timeout: 2 * time.Second}).Do(req); doErr == nil {
			resp = r
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if resp == nil {
		t.Fatal("the retired AgentWeb port never answered; the proxy did not bind it after retirement")
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("retired AgentWeb port answered %d, want 401 (the authenticated proxy, not a raw frontend)", resp.StatusCode)
	}
	_ = resp.Body.Close()
	if retired != 1 {
		t.Fatalf("retirement seam ran %d times, want 1", retired)
	}

	// The panel is serving too (run reached the serve step).
	panelReady := false
	for time.Now().Before(deadline) {
		r, err := http.Get("http://127.0.0.1:" + strconv.Itoa(panelPort) + "/api/health")
		if err == nil {
			_ = r.Body.Close()
			panelReady = r.StatusCode == http.StatusOK
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !panelReady {
		t.Error("the panel never answered /api/health")
	}

	// Graceful stop: SIGTERM run()'s handler (our own handler keeps a copy).
	// Re-send on a tick until run() returns — the signal must never be lost
	// to the registration window between ListenAndServe and signal.Notify.
	// The loop watches runFinished (closed when run returns): runDone is a
	// buffered channel and main consumes its value, so the goroutine could
	// never observe it there.
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		until := time.Now().Add(10 * time.Second)
		for time.Now().Before(until) {
			select {
			case <-runFinished:
				return
			default:
			}
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			time.Sleep(50 * time.Millisecond)
		}
	}()
	select {
	case err := <-runDone:
		if err != nil {
			t.Errorf("run() after SIGTERM = %v, want nil (graceful shutdown)", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run() never returned after SIGTERM")
	}
	<-stop
	assertPortClosed(t, web)
}
