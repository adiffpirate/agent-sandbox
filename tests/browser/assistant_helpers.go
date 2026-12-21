// assistant_helpers.go — the VM-free fixture pieces of the Homebase
// assistant scenario (Task 4.2). Nothing here boots a VM, touches a golden
// image, or POSTs a sandbox verb: the "running" sandbox is a copied sleep
// process whose /proc cmdline satisfies vm.Running's qemu-system probe, and
// the "agent" is a loopback fake that records every proxied request.
//
// Two families live here:
//
//   - seedFakeSandboxes: pure files + process management that writes the
//     registry (sandboxes.json), the per-instance .env, the project folder,
//     and — for the running sandbox — a fake qemu pidfile, in the EXACT
//     shapes internal/sandbox reads. No production imports (the browser
//     module must never depend on the daemon module).
//   - fakeAgent: an httptest-like listener bound to 127.0.0.1:<AgentVM> —
//     the exact shape of QEMU's loopback hostfwd the real agentproxy dials.
//     It requires the injected Basic credential on every route, records
//     every request (auth validity, Cookie, Sec-Fetch-*, Origin,
//     X-Forwarded-*), and serves a tiny same-origin HTML/JS app that
//     proves framing, auth injection, cookie stripping, same-origin POST,
//     and SSE streaming.
package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// --------------------------- seeded fake sandboxes ------------------------

// fakePorts is one slot's host port family. LOCKSTEP with
// internal/sandbox/paths.go PortsForSlot (slots 0..9, stride 10):
//
//	SSH=2222+s*10  LLMProxy=11434+s*10  AgentWeb=9090+s*10
//	AgentVM=19090+s*10  Registry=5000+s*10  HostProxy=14000+s*10
//	WebPipe=15000+s*10
//
// Change one side and the other: the scenario asserts agentWebPort through
// the state API, and the daemon binds AgentWeb while the fake agent binds
// AgentVM.
type fakePorts struct {
	SSH       int
	LLMProxy  int
	AgentWeb  int
	AgentVM   int
	Registry  int
	HostProxy int
	WebPipe   int
}

func portsForSlot(slot int) fakePorts {
	return fakePorts{
		SSH:       2222 + slot*10,
		LLMProxy:  11434 + slot*10,
		AgentWeb:  9090 + slot*10,
		AgentVM:   19090 + slot*10,
		Registry:  5000 + slot*10,
		HostProxy: 14000 + slot*10,
		WebPipe:   15000 + slot*10,
	}
}

// Throwaway test constants. The agent "password" is the credential the fake
// agent expects the proxy to inject; the cookie pair is a deliberately
// non-HttpOnly upstream cookie the proxy must strip before the browser ever
// sees it. Neither is a real secret and neither may ever leave the fixture.
const (
	fakeAgentUser     = "opencode"
	fakeAgentPassword = "fake-agent-password-for-tests-only"
	leakedCookieName  = "leaked_cookie"
	leakedCookieValue = "agent-cookie-secret"
)

// fakeSandbox is one seeded registry entry.
type fakeSandbox struct {
	ID      string
	Name    string
	Slot    int
	Ports   fakePorts
	Running bool
	Memory  string // sandbox.Settings.Memory; empty seeds the usual 4G
}

// fakeSandboxSeed is the pair the assistant scenario seeds: alpha RUNS (a
// fake qemu process whose pidfile satisfies vm.Running) and beta is stopped
// (files only, no process, no pidfile).
type fakeSandboxSeed struct {
	Alpha    fakeSandbox
	Beta     fakeSandbox
	stateDir string

	mu       sync.Mutex
	cleaned  bool
	qemuCmd  *exec.Cmd
	qemuCopy string // the copied fake qemu binary (inside stateDir)
	qemuPID  string // the pidfile naming it
}

// cleanup kills and reaps the fake qemu child and removes its binary copy
// and pidfile. Idempotent; safe to call from a defer even when the seed
// half-succeeded. Registered BEFORE fix.teardown so the fixture's teardown
// sees the sandbox as stopped and never issues a real stop against it.
func (s *fakeSandboxSeed) cleanup() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cleaned {
		return
	}
	s.cleaned = true
	if s.qemuCmd != nil && s.qemuCmd.Process != nil {
		_ = s.qemuCmd.Process.Kill()
		_, _ = s.qemuCmd.Process.Wait() // reap: no zombie may outlive the test
	}
	if s.qemuCopy != "" {
		_ = os.Remove(s.qemuCopy)
	}
	if s.qemuPID != "" {
		_ = os.Remove(s.qemuPID)
	}
}

// portBusy probes host:port and reports whether something already listens
// there (the probe listener is closed immediately; nothing is held).
func portBusy(host string, port int) bool {
	ln, err := net.Listen("tcp4", host+":"+strconv.Itoa(port))
	if err != nil {
		return true
	}
	_ = ln.Close()
	return false
}

// reserveFreeSlots returns the first `count` slots (0..9) whose two live
// ports are free: AgentWeb on 0.0.0.0 (what agentproxy.Manager binds for
// EVERY registered sandbox, running or not) and AgentVM on 127.0.0.1 (what
// the fake agent binds, the shape of QEMU's hostfwd). Fails loudly — a
// fixture that cannot get two distinct free slots must never skip.
func reserveFreeSlots(count int) ([]int, error) {
	var free []int
	for slot := 0; slot < 10 && len(free) < count; slot++ {
		p := portsForSlot(slot)
		if portBusy("0.0.0.0", p.AgentWeb) || portBusy("127.0.0.1", p.AgentVM) {
			continue
		}
		free = append(free, slot)
	}
	if len(free) < count {
		return nil, fmt.Errorf("only %d sandbox slot(s) have free AgentWeb/AgentVM ports, need %d — "+
			"a leaked fixture process or another suite is holding the port family", len(free), count)
	}
	return free, nil
}

// writeSandboxFiles creates the on-disk shape internal/sandbox expects for
// one seeded sandbox: the instance directory with its 0600 .env, and the
// project folder (ConfineFolder's root). No process, no pidfile — the caller
// decides whether the sandbox LOOKS running (startFakeQemu) or stopped
// (files only).
//
// instances/<id>/.env (0600): OPENCODE_PASSWORD carries the known fake
// secret the proxy injects (parseEnvFile reads plaintext fine; the asb64:
// marker is optional). LLM_API_KEY blank is valid (ValidateAPIKey allows
// empty).
func writeSandboxFiles(stateDir string, sb fakeSandbox) error {
	instanceDir := filepath.Join(stateDir, "instances", sb.ID)
	if err := os.MkdirAll(instanceDir, 0700); err != nil {
		return fmt.Errorf("mkdir instance %s: %w", sb.ID, err)
	}
	folder := filepath.Join(stateDir, "projects", sb.ID)
	if err := os.MkdirAll(folder, 0700); err != nil {
		return fmt.Errorf("mkdir project %s: %w", sb.ID, err)
	}
	envBody := fmt.Sprintf("LLM_API_KEY=\nOPENCODE_PASSWORD=%s\nHERMES_PASSWORD=\n", fakeAgentPassword)
	if err := os.WriteFile(filepath.Join(instanceDir, ".env"), []byte(envBody), 0600); err != nil {
		return fmt.Errorf("write .env %s: %w", sb.ID, err)
	}
	return nil
}

// registryEntry builds one sandboxes.json map entry in the exact shape
// internal/sandbox reads: a JSON OBJECT MAP keyed by sandbox id
// (Registry.Open unmarshals straight into map[string]*Sandbox); Sandbox's
// own keys are lowercase, sandbox.Ports has NO json tags (so its keys are
// the capitalized Go field names), and Settings uses snake_case. Both seed
// paths — the fake-sandbox pair (Task 4.2) and the palette scenario's
// stopped beta (Task 4.3) — ride this ONE shape.
func registryEntry(stateDir string, sb fakeSandbox) map[string]any {
	folder := filepath.Join(stateDir, "projects", sb.ID)
	memory := sb.Memory
	if memory == "" {
		memory = "4G"
	}
	return map[string]any{
		"id":     sb.ID,
		"name":   sb.Name,
		"folder": folder,
		"slot":   sb.Slot,
		"ports": map[string]int{
			"SSH": sb.Ports.SSH, "LLMProxy": sb.Ports.LLMProxy,
			"AgentWeb": sb.Ports.AgentWeb, "AgentVM": sb.Ports.AgentVM,
			"Registry": sb.Ports.Registry, "HostProxy": sb.Ports.HostProxy,
			"WebPipe": sb.Ports.WebPipe,
		},
		"settings": map[string]any{
			"agent": "opencode", "model": "stub-model-a", "context_size": 0,
			"memory": memory, "network_mode": "model-only",
			"domains": []string{}, "forwards": []int{}, "forwards_lan": false,
			"instructions": "", "workdir_ro": false, "addons": map[string]any{},
		},
		"created": time.Now().UTC().Format(time.RFC3339),
	}
}

// seedFakeSandboxes writes the full registry + instance shape for one
// running (alpha) and one stopped (beta) sandbox into stateDir, in the exact
// shapes internal/sandbox reads (writeSandboxFiles + registryEntry below):
//
//   - instances/<id>/qemu-system-x86_64 + qemu.pid for the RUNNING one: a
//     copy of /bin/sleep started with argv [copy, "300"], so
//     /proc/<pid>/cmdline contains "qemu-system" and vm.Running("qemu",
//     pidFile) reports live. argv[0] IS the copy path — never rewritten.
//     The stopped beta gets no process and no pidfile.
//
// On any error the partially started state is cleaned up (fake child, copy,
// pidfile) before returning.
func seedFakeSandboxes(t *testing.T, stateDir string) (*fakeSandboxSeed, error) {
	t.Helper()
	slots, err := reserveFreeSlots(2)
	if err != nil {
		return nil, err
	}
	seed := &fakeSandboxSeed{stateDir: stateDir}
	seed.Alpha = fakeSandbox{
		ID: "alpha-a1b2c3", Name: "alpha", Slot: slots[0],
		Ports: portsForSlot(slots[0]), Running: true,
	}
	seed.Beta = fakeSandbox{
		ID: "beta-d4e5f6", Name: "beta", Slot: slots[1],
		Ports: portsForSlot(slots[1]), Running: false,
	}

	registry := map[string]any{}
	for _, sb := range []fakeSandbox{seed.Alpha, seed.Beta} {
		if err := writeSandboxFiles(stateDir, sb); err != nil {
			seed.cleanup()
			return nil, err
		}
		if sb.Running {
			if err := startFakeQemu(seed, sb); err != nil {
				seed.cleanup()
				return nil, err
			}
		}
		registry[sb.ID] = registryEntry(stateDir, sb)
	}

	raw, err := json.MarshalIndent(registry, "", "  ")
	if err != nil {
		seed.cleanup()
		return nil, fmt.Errorf("marshal registry: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "sandboxes.json"), append(raw, '\n'), 0600); err != nil {
		seed.cleanup()
		return nil, fmt.Errorf("write sandboxes.json: %w", err)
	}
	t.Logf("seeded fake sandboxes: alpha %s (slot %d, AgentWeb %d, AgentVM %d, running) + beta %s (slot %d, stopped) in %s",
		seed.Alpha.ID, seed.Alpha.Slot, seed.Alpha.Ports.AgentWeb, seed.Alpha.Ports.AgentVM,
		seed.Beta.ID, seed.Beta.Slot, stateDir)
	return seed, nil
}

// seedStoppedSandbox seeds ONE stopped sandbox (files only: registry entry,
// project folder, 0600 instance .env — NO fake process, no pidfile, no
// golden image) and returns its record. The palette scenario (Task 4.3)
// uses it: the palette's state-dependent actions are real without booting
// anything — "Open <name>" exists, "Open assistant for <name>" does not
// (command.js gates that entry on status==="on" && agentWebPort). The
// daemon binds AgentWeb for EVERY registered sandbox at startup, so
// reserveFreeSlots keeps that bind honest (it checks AgentVM too, which
// stays free — nothing binds it for a stopped box). Cleanup is the
// fixture's teardown (stateDir removal); seed.cleanup() is a no-op here
// (no child to reap) and is still registered for symmetry.
func seedStoppedSandbox(t *testing.T, stateDir, id, name string) (*fakeSandboxSeed, error) {
	return seedStoppedSandboxWithMemory(t, stateDir, id, name, "4G")
}

// seedStoppedSandboxWithMemory is seedStoppedSandbox with an explicit
// memory setting. The start-failure scenario seeds an absurd value so the
// daemon's memory budget refuses the boot deterministically on every host
// without starting a VM.
func seedStoppedSandboxWithMemory(t *testing.T, stateDir, id, name, memory string) (*fakeSandboxSeed, error) {
	t.Helper()
	slots, err := reserveFreeSlots(1)
	if err != nil {
		return nil, err
	}
	seed := &fakeSandboxSeed{stateDir: stateDir}
	seed.Beta = fakeSandbox{
		ID: id, Name: name, Slot: slots[0],
		Ports: portsForSlot(slots[0]), Running: false,
		Memory: memory,
	}
	if err := writeSandboxFiles(stateDir, seed.Beta); err != nil {
		return nil, err
	}
	registry := map[string]any{id: registryEntry(stateDir, seed.Beta)}
	raw, err := json.MarshalIndent(registry, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal registry: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "sandboxes.json"), append(raw, '\n'), 0600); err != nil {
		return nil, fmt.Errorf("write sandboxes.json: %w", err)
	}
	t.Logf("seeded stopped sandbox: %s %s (slot %d, AgentWeb %d) in %s",
		id, name, seed.Beta.Slot, seed.Beta.Ports.AgentWeb, stateDir)
	return seed, nil
}

// fakeQemuCandidates are the sleep binaries tried, in order, to fake a
// running qemu. The brief's "/bin/sleep, fallback /usr/bin/sleep" assumed a
// STANDALONE sleep, but some hosts ship a MULTICALL (busybox-style) coreutils
// where sleep dispatches on argv[0]: a copy named "qemu-system-x86_64" prints
// "unknown program" and exits within milliseconds. Every candidate is copied,
// started, and then VERIFIED to still be alive with "qemu-system" in its
// /proc cmdline; the first candidate that survives wins, so the scenario is
// robust on both standalone and multicall hosts (and fails loudly — never
// skips — when none does).
var fakeQemuCandidates = []string{
	"/bin/sleep",
	"/usr/bin/sleep",
	"/usr/lib/klibc/bin/sleep", // statically linked, standalone (dispatch-free)
}

// startFakeQemu makes one seeded sandbox look running to vm.Running: copy a
// sleep binary to <instance>/qemu-system-x86_64, chmod 0755, start it with
// the EXACT argv [copy, "300"] (no shell), and write the pid to qemu.pid.
// argv[0] is the copy path, so /proc/<pid>/cmdline contains "qemu-system" —
// the fragment vm.Running("qemu", …) demands. The copy lives inside the
// fixture stateDir, so even a leaked child is reaped by the fixture teardown's
// killProcsMatching.
func startFakeQemu(seed *fakeSandboxSeed, sb fakeSandbox) error {
	instanceDir := filepath.Join(seed.stateDir, "instances", sb.ID)
	copyPath := filepath.Join(instanceDir, "qemu-system-x86_64")
	pidFile := filepath.Join(instanceDir, "qemu.pid")

	var lastErr error
	anyMissing := true
	for _, src := range fakeQemuCandidates {
		if _, err := os.Stat(src); err != nil {
			continue // candidate not present on this host
		}
		anyMissing = false
		if err := tryFakeQemu(seed, src, copyPath, pidFile); err == nil {
			return nil
		} else {
			lastErr = err
		}
		// tryFakeQemu already killed/reaped its child and removed the copy +
		// pidfile, so the next candidate starts from a clean slate.
	}
	if anyMissing {
		return fmt.Errorf("no sleep binary to fake qemu with (tried %v)", fakeQemuCandidates)
	}
	return fmt.Errorf("no candidate sleep binary produced a fake qemu that stays alive: %w", lastErr)
}

// tryFakeQemu copies src to copyPath, starts it with argv [copy, "300"], and
// VERIFIES ~500ms later that the process is STILL alive with "qemu-system" in
// its /proc cmdline (a multicall binary dispatching on argv[0] exits within
// milliseconds, leaving a zombie whose cmdline reads empty). On success the
// pidfile is written and the child/cmd/paths recorded for cleanup. On any
// failure the child is killed/reaped and the copy + pidfile removed, returning
// the error so startFakeQemu can try the next candidate.
func tryFakeQemu(seed *fakeSandboxSeed, src, copyPath, pidFile string) error {
	if err := copyFile(src, copyPath); err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	if err := os.Chmod(copyPath, 0755); err != nil {
		os.Remove(copyPath)
		return fmt.Errorf("chmod %s: %w", copyPath, err)
	}
	cmd := exec.Command(copyPath, "300") // argv[0] carries "qemu-system"; never rewritten
	if err := cmd.Start(); err != nil {
		os.Remove(copyPath)
		return fmt.Errorf("start %s: %w", src, err)
	}
	cmdlinePath := filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "cmdline")
	// A multicall binary exits within milliseconds; a real sleep stays alive
	// for the full 300s. One beat is ample separation, and the cmdline read is
	// exactly what vm.Running does, so the check mirrors the daemon's truth.
	time.Sleep(500 * time.Millisecond)
	raw, err := os.ReadFile(cmdlinePath)
	if err != nil {
		reapFakeQemu(cmd, copyPath, pidFile)
		return fmt.Errorf("%s: fake qemu exited immediately (cmdline unreadable: %v)", src, err)
	}
	if !strings.Contains(string(raw), "qemu-system") {
		reapFakeQemu(cmd, copyPath, pidFile)
		return fmt.Errorf("%s: fake qemu cmdline lacks qemu-system (got %q — a multicall binary dispatching on argv[0]?)", src, string(raw))
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0600); err != nil {
		reapFakeQemu(cmd, copyPath, pidFile)
		return fmt.Errorf("write qemu.pid: %w", err)
	}
	seed.qemuCmd = cmd
	seed.qemuCopy = copyPath
	seed.qemuPID = pidFile
	return nil
}

// reapFakeQemu kills and reaps a failed fake-qemu attempt and removes its
// binary copy and pidfile, so the next candidate starts clean.
func reapFakeQemu(cmd *exec.Cmd, copyPath, pidFile string) {
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	os.Remove(copyPath)
	os.Remove(pidFile)
}

// ------------------------------- fake agent --------------------------------

// agentRequest is one recorded request to the fake agent. The Authorization
// VALUE is deliberately never recorded (only presence + validity) so no
// failure dump can ever print the injected credential.
type agentRequest struct {
	Method             string
	Path               string
	Query              string
	Body               string
	AuthPresent        bool
	AuthValid          bool
	Cookie             string
	SecFetchSite       string
	Origin             string
	Referer            string
	XForwardedFor      string
	ProxyAuthorization string
}

// fakeAgent is the loopback stand-in for the framed sandbox agent, bound to
// 127.0.0.1:<AgentVM> — the exact upstream the real agentproxy dials. Every
// route requires the proxy's injected Basic credential; anything else gets
// 401 + WWW-Authenticate (and is still recorded), proving the proxy must
// never let a challenge leak to the browser.
type fakeAgent struct {
	port   int
	secret string

	ln  net.Listener
	srv *http.Server

	mu       sync.Mutex
	requests []agentRequest

	closeOnce sync.Once
	done      chan struct{} // closed by close(); unblocks the SSE handler
}

// startFakeAgent binds 127.0.0.1:<port> and serves the fake agent until
// close(). A bind failure is fatal: the scenario's whole premise is that the
// fake occupies the exact AgentVM port the proxy dials.
func startFakeAgent(t *testing.T, port int, secret string) *fakeAgent {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("fake agent listen 127.0.0.1:%d: %v", port, err)
	}
	f := &fakeAgent{port: port, secret: secret, ln: ln, done: make(chan struct{})}
	f.srv = &http.Server{Handler: f}
	go func() {
		// Serve only ends on close (ErrServerClosed) or a harness-level bug;
		// never t.Errorf from here (the test may already be done).
		if err := f.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "fake agent serve: %v\n", err)
		}
	}()
	return f
}

// close is idempotent: it unblocks the SSE handler, force-closes the server
// (which closes active connections, cancelling their request contexts), and
// closes the listener.
func (f *fakeAgent) close() {
	f.closeOnce.Do(func() {
		close(f.done)
		_ = f.srv.Close()
		_ = f.ln.Close()
	})
}

// recorded returns a copy of every request seen so far.
func (f *fakeAgent) recorded() []agentRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agentRequest(nil), f.requests...)
}

// docHits counts GET / — the framed agent's document loads, one per iframe
// navigation (assets/API/SSE hits are separate paths and never counted).
func (f *fakeAgent) docHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method == http.MethodGet && r.Path == "/" {
			n++
		}
	}
	return n
}

// mutationHits counts POST /api/mutate.
func (f *fakeAgent) mutationHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method == http.MethodPost && r.Path == "/api/mutate" {
			n++
		}
	}
	return n
}

// total is every recorded request, auth-rejected ones included.
func (f *fakeAgent) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// hasRequest reports whether a method+path pair is already recorded.
func (f *fakeAgent) hasRequest(method, path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if r.Method == method && r.Path == path {
			return true
		}
	}
	return false
}

// waitForRequest polls until a method+path pair is recorded (deadline
// reached => false, never a fatal: the caller decides the failure shape).
func (f *fakeAgent) waitForRequest(method, path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if f.hasRequest(method, path) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ServeHTTP records first, then gates on the injected credential, then
// routes. The record happens before the auth decision so a rejected request
// is still visible to the assertions.
func (f *fakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body := ""
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		body = string(raw)
	}
	auth := r.Header.Get("Authorization")
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(fakeAgentUser+":"+f.secret))
	rec := agentRequest{
		Method:             r.Method,
		Path:               r.URL.Path,
		Query:              r.URL.RawQuery,
		Body:               body,
		AuthPresent:        auth != "",
		AuthValid:          auth == want,
		Cookie:             r.Header.Get("Cookie"),
		SecFetchSite:       r.Header.Get("Sec-Fetch-Site"),
		Origin:             r.Header.Get("Origin"),
		Referer:            r.Header.Get("Referer"),
		XForwardedFor:      r.Header.Get("X-Forwarded-For"),
		ProxyAuthorization: r.Header.Get("Proxy-Authorization"),
	}
	f.mu.Lock()
	f.requests = append(f.requests, rec)
	f.mu.Unlock()

	if !rec.AuthValid {
		// The proxy must never forward a request that lacks the exact
		// injected credential — and never let this challenge reach the
		// browser (modifyUpstreamResponse fails closed on any 401/403).
		w.Header().Set("WWW-Authenticate", `Basic realm="fake-agent"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.URL.Path {
	case "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store") // a fresh iframe nav must always hit upstream
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		// Deliberately non-HttpOnly and deliberately tempting: the proxy
		// strips this header, so the browser jar and the panel's
		// document.cookie must never see it.
		w.Header().Add("Set-Cookie", leakedCookieName+"="+leakedCookieValue+"; Path=/; SameSite=Lax")
		_, _ = io.WriteString(w, fakeAgentIndexHTML)
	case "/app.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, fakeAgentCSS)
	case "/app.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, fakeAgentJS)
	case "/api/ping":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(`{"ok":true}`))
	case "/api/mutate":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(`{"mutated":true}`))
	case "/api/sse-received":
		w.WriteHeader(http.StatusNoContent)
	case "/events":
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: hello\n\n")
		flusher.Flush()
		// Hold the stream open until the client/proxy goes away or the fake
		// shuts down. srv.Close() closes active connections, which cancels
		// the request context, so this never blocks shutdown.
		select {
		case <-r.Context().Done():
		case <-f.done:
		}
	default:
		http.NotFound(w, r)
	}
}

// The fake agent's tiny same-origin app. The document carries the framing
// bait headers (X-Frame-Options: DENY + frame-ancestors 'none') that the
// proxy's response sanitizer must neutralize for the frame to load at all;
// the script proves fetch/POST/SSE end-to-end and writes diagnostics into
// #agent-root (unreadable by the panel — the frame is cross-origin).
const fakeAgentIndexHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>fake agent</title>
<link rel="stylesheet" href="/app.css">
</head>
<body>
<div id="agent-root">agent-loading</div>
<script src="/app.js"></script>
</body>
</html>
`

const fakeAgentCSS = `body { margin: 0; font-family: system-ui, sans-serif; background: #101418; color: #e6e9ef; }
#agent-root { padding: 16px; font-size: 14px; }
`

// fakeAgentJS: sequential ping -> mutate -> SSE. Every call is same-origin
// (the frame's own origin), so the browser attaches Sec-Fetch-Site:
// same-origin and the exact agent Origin on the POST — the pair the proxy's
// CSRF gate demands. Syntax is deliberately plain ES5-style async/await with
// no template literals, so no escaping hazard can produce a broken script.
const fakeAgentJS = `(async function () {
  var root = document.getElementById("agent-root");
  try {
    await fetch("/api/ping");
    await fetch("/api/mutate", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ change: "from-agent" })
    });
    var es = new EventSource("/events");
    es.onmessage = async function (ev) {
      try {
        await fetch("/api/sse-received", {
          method: "POST",
          headers: { "Content-Type": "text/plain" },
          body: ev.data
        });
      } catch (e) { /* diagnostics only */ }
      es.close();
      root.textContent = "agent-ok:" + ev.data;
    };
    es.onerror = function () {
      root.textContent = "agent-sse-error";
    };
    root.textContent = "agent-stream-open";
  } catch (e) {
    root.textContent = "agent-error";
  }
})();
`

// ---------------------------- browser-side bits ----------------------------

// pageTargetCount counts the browser's top-level page targets (Type ==
// "page") — the denominator of the same-tab/no-reload proof. OOPIF/iframe
// targets carry other types and never ride this count.
func pageTargetCount(t *testing.T, ctx context.Context) int {
	t.Helper()
	targets, err := chromedp.Targets(ctx)
	if err != nil {
		t.Fatalf("list browser targets: %v", err)
	}
	n := 0
	for _, tg := range targets {
		if tg.Type == "page" {
			n++
		}
	}
	return n
}

// waitExpr polls a JS expression that yields a boolean until it is true.
// Defensive expressions (null-guarded) keep transient absence from killing
// the poll; the deadline failure carries an evidence shot.
func (b *browserTab) waitExpr(expr, what string, timeout time.Duration) {
	b.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if b.jsStr(expr) == "true" {
			return
		}
		if time.Now().After(deadline) {
			b.shot("FAILED-wait-" + what)
			b.t.Fatalf("%s did not become true within %s", what, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// assistantRailStateExpr reports the assistant route's shared LEFT sidebar
// state in one '|' string: data-shell, sidebar placement/geometry, wordmark
// home icon vs text, nav/active row/gear visibility, gear-in-active-row-box
// alignment, footer, backdrop, main inert, iframe left/width, and the
// absence of the old dock/pill/quick-rail/arrow.
const assistantRailStateExpr = `(function(){var app=document.getElementById('app');var sb=document.getElementById('sidebar');var main=document.querySelector('.app-main');var bd=document.getElementById('home-drawer-backdrop');var wordmark=sb?sb.querySelector('.wordmark'):null;var text=sb?sb.querySelector('.wordmark-text'):null;var homeIcon=sb?sb.querySelector('.wordmark-home'):null;var navLink=sb?sb.querySelector('#sidebar-nav .nav-link'):null;var footer=sb?sb.querySelector('.sidebar-footer'):null;var frame=document.getElementById('assistant-frame');var item=sb?sb.querySelector('#sidebar-sandboxes .sidebar-sandbox-item.is-active'):null;var link=item?item.querySelector('.sidebar-sandbox-link'):null;var gear=document.getElementById('sandbox-settings-button');if(!app||!sb||!wordmark||!text||!homeIcon||!navLink||!footer)return 'MISSING';function vis(el){if(!el)return 'missing';var s=getComputedStyle(el);return (s.display!=='none'&&s.visibility!=='hidden'&&s.visibility!=='collapse'&&el.getClientRects().length>0)?'visible':'hidden';}var sr=getComputedStyle(sb);var r=sb.getBoundingClientRect();var fr=frame?frame.getBoundingClientRect():null;var clean=(document.getElementById('homebase-pill')===null&&document.querySelector('.assistant-dock')===null&&document.getElementById('assistant-sidebar-toggle')===null&&document.querySelector('.sidebar-quick')===null)?'clean':'leftover';var aligned='no-gear';if(gear){if(vis(gear)!=='visible'){aligned='gear-hidden';}else if(item&&item.contains(gear)){var ir=item.getBoundingClientRect();var gr=gear.getBoundingClientRect();aligned=(gr.right<=ir.right+1&&gr.right>=ir.right-10)?'gear-far-right':'gear-misaligned';}else{aligned='gear-outside';}}return [app.getAttribute('data-shell')||'',sr.position,sr.visibility,String(Math.round(r.left)),String(Math.round(r.width)),vis(wordmark),getComputedStyle(text).display==='none'?'text-hidden':'text-shown',vis(homeIcon),vis(navLink)==='visible'?'nav-shown':'nav-hidden',item&&item.classList.contains('is-active')?'row-active':'no-active',link?vis(link):'no-link',footer?getComputedStyle(footer).display:'nofooter',gear?(item&&item.contains(gear)?'gear-in-row':'gear-outside'):'no-gear',vis(gear),aligned,bd?(bd.hasAttribute('hidden')?'bd-hidden':'bd-visible'):'no-bd',String(main.hasAttribute('inert')),String(sb.hasAttribute('inert')),String(sb.getAttribute('aria-hidden')),fr?String(Math.round(fr.left)):'noframe',fr?String(Math.round(fr.width)):'nowidth',clean].join('|');})()`

// escapeKeyExpr dispatches the Escape the shell's document-level keydown
// listener consumes (the same synthetic-dispatch shape the existing drawer
// tests use; the listener only checks !event.defaultPrevented). It is an
// IIFE so the tab.call wrapper's `return (expr);` stays a single expression.
const escapeKeyExpr = `(function(){document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}));return 'OK';})()`
