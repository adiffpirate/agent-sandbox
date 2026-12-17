package orchestrator

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/webpipe"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// TestRearmWebPipesReArmsRunningWebBoxes pins the daemon-restart contract:
// the web pipe is the ONE per-slot listener that lives inside the daemon
// process (qemu, virtiofsd, haproxy and the host proxy are separate
// processes and survive a daemon restart), so a daemon restart — including
// the self-update's unit restart — must re-arm it for every registry sandbox
// whose VM is still running and whose web add-on is on. Without this the
// panel keeps showing a running box whose guest helper answers "the web pipe
// is unreachable". Fail-soft: one box's port collision is logged and skipped,
// never fatal to the rest or to boot.
func TestRearmWebPipesReArmsRunningWebBoxes(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	svc := webservices.Ports{Searxng: 8888, Tor: 9050, Reader: 8081}

	webOn := sandbox.Settings{
		NetworkMode: "sites",
		Domains:     []string{"example.com"},
		Addons:      map[string]sandbox.Addon{"web": {Enabled: true}},
	}
	sbA, err := reg.Create("Pipe A", dir+"/projects/a", webOn)
	if err != nil {
		t.Fatalf("create A: %v", err)
	}
	sbB, err := reg.Create("Pipe B", dir+"/projects/b", webOn)
	if err != nil {
		t.Fatalf("create B: %v", err)
	}
	sbC, err := reg.Create("No Web", dir+"/projects/c", sandbox.Settings{})
	if err != nil {
		t.Fatalf("create C: %v", err)
	}

	var (
		armed    []string
		gotMode  []string
		gotDom   []string
		failPort int
		logged   []string
	)
	oldStart := startWebPipe
	oldRunning := instanceRunning
	t.Cleanup(func() { startWebPipe, instanceRunning = oldStart, oldRunning })

	startWebPipe = func(p sandbox.Paths, ports sandbox.Ports, c webpipe.Config, logf func(string)) error {
		if ports.WebPipe == failPort {
			return errors.New("ERROR: Port " + strconv.Itoa(ports.WebPipe) + " already in use")
		}
		armed = append(armed, p.Dir)
		gotMode = append(gotMode, c.Mode)
		gotDom = append(gotDom, strings.Join(c.Domains, ","))
		if c.SearxngURL != "http://127.0.0.1:8888" || c.TorProxyURL != "socks5h://127.0.0.1:9050" ||
			c.ReaderURL != "http://127.0.0.1:8081" {
			t.Errorf("pipe config upstreams = %q / %q / %q", c.SearxngURL, c.TorProxyURL, c.ReaderURL)
		}
		return nil
	}
	running := map[string]bool{sbA.ID: true, sbC.ID: true}
	instanceRunning = func(instanceDir string) bool {
		for id := range running {
			if sandbox.PathsFor(dir, id).Dir == instanceDir {
				return true
			}
		}
		return false
	}
	logf := func(s string) { logged = append(logged, s) }

	// Phase 1: A (web-on, running) re-arms with its stored settings; C
	// (web-off) is skipped even though it runs; B (web-on) is skipped while
	// its VM is down — the next boot starts its pipe anyway.
	if n := RearmWebPipes(reg, dir, svc, logf); n != 1 {
		t.Fatalf("re-armed = %d, want 1 (only the running web-on box)", n)
	}
	if len(armed) != 1 || armed[0] != sandbox.PathsFor(dir, sbA.ID).Dir {
		t.Fatalf("armed dirs = %v, want only %s", armed, sandbox.PathsFor(dir, sbA.ID).Dir)
	}
	if gotMode[0] != "sites" || gotDom[0] != "example.com" {
		t.Errorf("re-armed config = mode %q domains %q, want the stored sites/settings", gotMode[0], gotDom[0])
	}
	// The re-arm is observable in the daemon log: one success line naming the
	// port and the sandbox, so an operator can see what happened to their
	// pipes after a restart.
	if len(logged) != 1 || !strings.Contains(logged[0], fmt.Sprintf("127.0.0.1:%d", sbA.Ports.WebPipe)) ||
		!strings.Contains(logged[0], sbA.ID) {
		t.Errorf("clean re-arm logged %v, want the single re-armed line for %s", logged, sbA.ID)
	}

	// Phase 2: fail-soft. B's VM comes up and D is a second running web-on
	// box whose port the pipe refuses; A re-arms regardless, the refusal is
	// logged verbatim, and the count reports only the successes.
	sbD, err := reg.Create("Pipe D", dir+"/projects/d", webOn)
	if err != nil {
		t.Fatalf("create D: %v", err)
	}
	running[sbB.ID] = true
	running[sbD.ID] = true
	failPort = sbD.Ports.WebPipe
	armed, gotMode, gotDom, logged = nil, nil, nil, nil
	if n := RearmWebPipes(reg, dir, svc, logf); n != 2 {
		t.Fatalf("re-armed = %d, want 2 (A and B; D refuses)", n)
	}
	wantErr := "ERROR: Port " + strconv.Itoa(sbD.Ports.WebPipe) + " already in use"
	found := false
	for _, l := range logged {
		if strings.Contains(l, wantErr) {
			found = true
		}
	}
	if !found {
		t.Errorf("refusal for D not logged verbatim: %v", logged)
	}
}
