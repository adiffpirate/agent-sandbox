package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/webpipe"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// fakeWebServices is the docker-free stand-in for the daemon-wide
// webservices.Manager (ruling R8: exactly one Manager per daemon, threaded
// through RunState — the fake keeps unit tests from ever exec-ing docker).
type fakeWebServices struct {
	seq        *[]string
	ensureErr  error
	stopErr    error
	ports      webservices.Ports
	ensures    int
	stops      int
	ensureHook func() // observed INSIDE Ensure, for in-flight-counter pins
}

func (f *fakeWebServices) Ensure(context.Context) error {
	f.ensures++
	if f.ensureHook != nil {
		f.ensureHook()
	}
	if f.seq != nil {
		*f.seq = append(*f.seq, "ensure")
	}
	return f.ensureErr
}

func (f *fakeWebServices) Stop(context.Context) error {
	f.stops++
	if f.seq != nil {
		*f.seq = append(*f.seq, "stop")
	}
	return f.stopErr
}

func (f *fakeWebServices) Ports() webservices.Ports {
	return f.ports
}

// webSandbox is a sites-mode sandbox with the web add-on switched on.
func webSandbox() *sandbox.Sandbox {
	return &sandbox.Sandbox{ID: "inst-1", Settings: sandbox.Settings{
		Memory: "4G", NetworkMode: "sites", Domains: []string{"example.com"},
		Addons: map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}},
	}}
}

// stubWebSeams replaces the webpipe process seams and records their order.
func stubWebSeams(t *testing.T, seq *[]string, startErr error, registered bool) (gotCfg *webpipe.Config, gotPort *int) {
	t.Helper()
	oldStart, oldStop := startWebPipe, stopWebPipe
	t.Cleanup(func() { startWebPipe, stopWebPipe = oldStart, oldStop })
	cfg := &webpipe.Config{}
	port := 0
	startWebPipe = func(p sandbox.Paths, ports sandbox.Ports, c webpipe.Config, logf func(string)) error {
		*seq = append(*seq, "webpipe")
		port = ports.WebPipe
		*cfg = c
		return startErr
	}
	stopWebPipe = func(stopPort int) bool {
		*seq = append(*seq, fmt.Sprintf("stopwebpipe:%d", stopPort))
		return registered
	}
	return cfg, &port
}

// TestRunWebOnBootsServicesBeforeQEMU pins the boot order the spec demands:
// Ensure web services (logged "Ensuring web services..."), then the per-slot
// webpipe listener, then qemu — and that qemuConfig turned the add-on on into
// the pinned 8444 guestfwd segment. The webpipe Config must carry the
// Manager-derived upstream URLs plus the sandbox's mode and whitelist.
func TestRunWebOnBootsServicesBeforeQEMU(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var seq []string
	web := &fakeWebServices{
		seq:   &seq,
		ports: webservices.Ports{Searxng: 8888, Tor: 9050, Reader: 8081},
	}
	st.WebServices = web
	gotCfg, gotPort := stubWebSeams(t, &seq, nil, false)
	var logs []string
	st.Logf = func(line string) { logs = append(logs, line) }

	var argv []string
	oldQEMU := startQEMU
	t.Cleanup(func() { startQEMU = oldQEMU })
	startQEMU = func(qp sandbox.Paths, a []string) error {
		argv = append([]string(nil), a...)
		return oldQEMU(qp, a)
	}
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error { s.agent++; return nil }

	sb := webSandbox()
	sb.Ports = st.Ports
	if err := Run(sb, st); err != nil {
		t.Fatal(err)
	}
	if web.ensures != 1 {
		t.Errorf("Ensure calls = %d, want 1", web.ensures)
	}
	if got := []string{"ensure", "webpipe"}; fmt.Sprint(seq) != fmt.Sprint(got) {
		t.Errorf("web boot order = %q, want %q", seq, got)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "Ensuring web services...") {
		t.Errorf("logs lack the 'Ensuring web services...' line: %q", joined)
	}
	if *gotPort != st.Ports.WebPipe {
		t.Errorf("webpipe started on %d, want ports.WebPipe %d", *gotPort, st.Ports.WebPipe)
	}
	if gotCfg.SearxngURL != "http://127.0.0.1:8888" ||
		gotCfg.TorProxyURL != "socks5h://127.0.0.1:9050" ||
		gotCfg.ReaderURL != "http://127.0.0.1:8081" {
		t.Errorf("webpipe URLs derived from Manager ports = %q %q %q",
			gotCfg.SearxngURL, gotCfg.TorProxyURL, gotCfg.ReaderURL)
	}
	if gotCfg.Mode != "sites" || len(gotCfg.Domains) != 1 || gotCfg.Domains[0] != "example.com" {
		t.Errorf("webpipe mode/domains = %q %q, want sites/example.com", gotCfg.Mode, gotCfg.Domains)
	}
	var netdev string
	for i, arg := range argv {
		if arg == "-netdev" && i+1 < len(argv) {
			netdev = argv[i+1]
		}
	}
	if want := ",guestfwd=tcp:10.0.2.100:8444-cmd:socat - TCP:127.0.0.1:15000"; !strings.HasSuffix(netdev, want) {
		t.Errorf("-netdev = %q, want it to end with %q", netdev, want)
	}
}

// TestRunWebEnsureFailsClosed: the docker-absent sentence must reach the
// caller verbatim (the job error shows it raw), qemu never boots, and the
// already-spawned daemons unwind through StopAll.
func TestRunWebEnsureFailsClosed(t *testing.T) {
	p, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var seq []string
	daemonGone := errors.New("web pipe needs the docker daemon: the local docker daemon is not reachable: Cannot connect to the Docker daemon at unix:///run/user/1000/docker.sock. Is the docker daemon running? (exit status 1)")
	st.WebServices = &fakeWebServices{seq: &seq, ensureErr: daemonGone}
	stubWebSeams(t, &seq, nil, false)
	var logs []string
	st.Logf = func(line string) { logs = append(logs, line) }
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error { s.agent++; return nil }

	err := Run(webSandbox(), st)
	if !errors.Is(err, daemonGone) {
		t.Fatalf("Run error = %v, want the docker-absent error", err)
	}
	if err.Error() != daemonGone.Error() {
		t.Errorf("Run error = %q, want the daemon sentence verbatim", err.Error())
	}
	if s.qemu != 0 || s.agent != 0 {
		t.Errorf("boot continued past a failed Ensure: %+v", s)
	}
	if _, statErr := os.Stat(p.VirtiofsdPID); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("virtiofsd pidfile survived the Ensure-failure unwind: %v", statErr)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "Stopping virtiofsd...") {
		t.Errorf("Ensure failure did not unwind through StopAll: %q", joined)
	}
}

// TestRunWebPipeStartFailsClosed: a port the webpipe refuses (the busy-port
// sentence) unwinds like any other boot failure — qemu never boots and the
// error reaches the caller verbatim.
func TestRunWebPipeStartFailsClosed(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var seq []string
	st.WebServices = &fakeWebServices{seq: &seq, ports: webservices.Ports{Searxng: 8888, Tor: 9050, Reader: 8081}}
	busy := errors.New("ERROR: Port 15000 already in use")
	stubWebSeams(t, &seq, busy, false)
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error { s.agent++; return nil }

	err := Run(webSandbox(), st)
	if err == nil || err.Error() != busy.Error() {
		t.Fatalf("Run error = %v, want %q verbatim", err, busy)
	}
	if s.qemu != 0 {
		t.Errorf("qemu booted despite the refused webpipe: %+v", s)
	}
}

// TestRunWebOnWithoutManagerRefused: the API always threads the daemon-wide
// Manager, but a boot that somehow lacks it must fail closed rather than
// hand a web-on VM the 8444 guestfwd with nothing behind it.
func TestRunWebOnWithoutManagerRefused(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	st.WebServices = nil
	if err := Run(webSandbox(), st); err == nil {
		t.Fatal("web-on boot without a WebServices manager = nil, want a refusal")
	}
	if s.qemu != 0 {
		t.Errorf("qemu booted without a web services manager: %+v", s)
	}
}

// TestRunWebOffNeverTouchesWebServices: the off-means-off pin — no Ensure, no
// webpipe listener, and no 8444 segment anywhere in the qemu argv, even when
// a Manager is threaded.
func TestRunWebOffNeverTouchesWebServices(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var seq []string
	web := &fakeWebServices{seq: &seq, ensureErr: errors.New("fake Ensure must never run")}
	st.WebServices = web
	gotCfg, gotPort := stubWebSeams(t, &seq, errors.New("fake startWebPipe must never run"), false)
	_ = gotCfg
	var argv []string
	oldQEMU := startQEMU
	t.Cleanup(func() { startQEMU = oldQEMU })
	startQEMU = func(qp sandbox.Paths, a []string) error {
		argv = append([]string(nil), a...)
		return oldQEMU(qp, a)
	}
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error { s.agent++; return nil }

	if err := Run(&sandbox.Sandbox{ID: "inst-1", Settings: sandbox.Settings{Memory: "4G", NetworkMode: "model-only"}}, st); err != nil {
		t.Fatal(err)
	}
	if web.ensures != 0 || len(seq) != 0 {
		t.Errorf("web-off boot touched web services: ensures=%d seq=%q", web.ensures, seq)
	}
	if *gotPort != 0 {
		t.Errorf("webpipe seam ran on a web-off boot")
	}
	joined := strings.Join(argv, " ")
	if strings.Contains(joined, "8444") || strings.Contains(joined, "15000") {
		t.Errorf("web-off qemu argv carries a web segment: %q", joined)
	}
}

// TestWebBootInFlightCounterBracketsTheBoot: the reap-race guard. A
// web-enabled Run must report WebBootInFlight from before Ensure until Run
// returns on BOTH exits (success and fail-unwind) — that is the window in
// which the VM has no qemu pidfile yet but its containers are live, exactly
// when a concurrent stop's reap must not fire.
func TestWebBootInFlightCounterBracketsTheBoot(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var seq []string
	var duringEnsure, duringStart bool
	web := &fakeWebServices{
		seq:   &seq,
		ports: webservices.Ports{Searxng: 8888, Tor: 9050, Reader: 8081},
		ensureHook: func() {
			duringEnsure = WebBootInFlight()
		},
	}
	st.WebServices = web
	stubWebSeams(t, &seq, nil, false)
	oldStart := startWebPipe
	t.Cleanup(func() { startWebPipe = oldStart })
	innerStart := startWebPipe
	startWebPipe = func(p sandbox.Paths, ports sandbox.Ports, c webpipe.Config, logf func(string)) error {
		duringStart = WebBootInFlight()
		return innerStart(p, ports, c, logf)
	}
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error { s.agent++; return nil }

	if WebBootInFlight() {
		t.Fatal("WebBootInFlight before the boot")
	}
	if err := Run(webSandbox(), st); err != nil {
		t.Fatal(err)
	}
	if !duringEnsure || !duringStart {
		t.Errorf("WebBootInFlight false inside the boot (ensure=%v, startWebPipe=%v)", duringEnsure, duringStart)
	}
	if WebBootInFlight() {
		t.Error("WebBootInFlight still set after a successful Run")
	}

	// The fail-unwind exit decrements too.
	web.ensureErr = errors.New("web pipe needs the docker daemon: not reachable")
	if err := Run(webSandbox(), st); err == nil {
		t.Fatal("Run with a failing Ensure = nil")
	}
	if WebBootInFlight() {
		t.Error("WebBootInFlight still set after the fail-unwind")
	}
	// A web-off boot never touches the counter.
	if WebBootInFlight() {
		t.Error("counter nonzero before the web-off boot")
	}
	if err := Run(&sandbox.Sandbox{ID: "inst-1", Settings: sandbox.Settings{Memory: "4G", NetworkMode: "model-only"}}, st); err != nil {
		t.Fatal(err)
	}
	if WebBootInFlight() {
		t.Error("a web-off boot touched the in-flight counter")
	}
}

// TestStopAllStopsWebPipeBeforeHostProxy pins the stop order: the webpipe
// listener closes first (logged "Stopping web pipe..."), before host_proxy
// and before the pidfile sweep.
func TestStopAllStopsWebPipeBeforeHostProxy(t *testing.T) {
	p, st := testState(t, true)
	var seq []string
	stubWebSeams(t, &seq, nil, true)
	if err := os.WriteFile(p.HostProxyPID, []byte("99999996\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var logs []string
	StopAll(p, st.Ports, func(line string) { logs = append(logs, line) })

	want := []string{fmt.Sprintf("stopwebpipe:%d", st.Ports.WebPipe)}
	if fmt.Sprint(seq) != fmt.Sprint(want) {
		t.Errorf("stopWebPipe calls = %q, want %q", seq, want)
	}
	joined := strings.Join(logs, "\n")
	iWeb := strings.Index(joined, "Stopping web pipe...")
	iProxy := strings.Index(joined, "Stopping host_proxy...")
	if iWeb < 0 || iProxy < 0 {
		t.Fatalf("stop logs = %q, want both a web pipe and a host_proxy line", joined)
	}
	if iWeb > iProxy {
		t.Errorf("web pipe was not stopped before host_proxy: %q", joined)
	}
}

// TestStopAllWebOffPins: with no pipe registered on the slot's port (the
// web-off steady state) no web-pipe log line appears and the stop stays
// byte-identical to the pre-web behaviour.
func TestStopAllWebOffPins(t *testing.T) {
	p, st := testState(t, true)
	var seq []string
	stubWebSeams(t, &seq, nil, false)
	var logs []string
	StopAll(p, st.Ports, func(line string) { logs = append(logs, line) })
	if len(seq) != 1 || seq[0] != fmt.Sprintf("stopwebpipe:%d", st.Ports.WebPipe) {
		t.Errorf("StopAll must still probe the slot port once: %q", seq)
	}
	joined := strings.Join(logs, "\n")
	if strings.Contains(joined, "Stopping web pipe...") {
		t.Errorf("web-off stop logged a web pipe stop: %q", joined)
	}
}
