package orchestrator

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

type stubRunner struct{}

func (stubRunner) Exec(user, cmd string, quiet bool) (string, error) { return "", nil }
func (stubRunner) StreamOut(user, cmd string, w io.Writer) error     { return nil }
func (stubRunner) CopyToVM(src, dest, mode string) error             { return nil }

type seamState struct {
	overlay  int
	uefi     int
	virtiofs int
	haproxy  int
	registry int
	qemu     int
	ssh      int
	mount    int
	env      int
	agent    int
}

func stubRunSeams(t *testing.T, s *seamState) {
	t.Helper()
	oldOverlay, oldUEFI, oldVirtio, oldProxy, oldReg, oldQEMU := ensureOverlay, ensureUEFI, startVirtiofsd, startHAProxy, startRegistry, startQEMU
	oldSSH, oldMount, oldEnv, oldSleep := waitSSH, mountWorkdir, configureVMEnv, stopSleep
	t.Cleanup(func() {
		ensureOverlay, ensureUEFI, startVirtiofsd, startHAProxy, startRegistry, startQEMU = oldOverlay, oldUEFI, oldVirtio, oldProxy, oldReg, oldQEMU
		waitSSH, mountWorkdir, configureVMEnv, stopSleep = oldSSH, oldMount, oldEnv, oldSleep
	})

	nextPid := 99000000
	writePid := func(path string) error {
		nextPid++
		return os.WriteFile(path, []byte(fmt.Sprint(nextPid)+"\n"), 0600)
	}
	ensureOverlay = func(string, string) error { s.overlay++; return nil }
	ensureUEFI = func(string, sandbox.Paths, func(string)) error { s.uefi++; return nil }
	startVirtiofsd = func(p sandbox.Paths, _ string, _ bool, _, _ int) error {
		s.virtiofs++
		return writePid(p.VirtiofsdPID)
	}
	startHAProxy = func(p sandbox.Paths, _ sandbox.Ports, _ string, _ []int, _ func(string)) error {
		s.haproxy++
		return writePid(p.HAProxyPID)
	}
	startRegistry = func(p sandbox.Paths, _ sandbox.Ports, _ func(string)) error {
		s.registry++
		return writePid(p.RegistryPID)
	}
	startQEMU = func(p sandbox.Paths, _ []string) error {
		s.qemu++
		return writePid(p.QEMUPID)
	}
	waitSSH = func(guest.Runner, func(string)) error { s.ssh++; return nil }
	mountWorkdir = func(guest.Runner, bool) error { s.mount++; return nil }
	configureVMEnv = func(guest.Runner, string) error { s.env++; return nil }
	stopSleep = func(time.Duration) {}
}

func testState(t *testing.T, golden bool) (sandbox.Paths, RunState) {
	t.Helper()
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	goldenPath := filepath.Join(stateDir, "vm-golden-image.qcow2")
	if golden {
		if err := os.WriteFile(goldenPath, []byte("golden"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var logs []string
	st := RunState{
		Paths:       p,
		Ports:       sandbox.PortsForSlot(0),
		Env:         &sandbox.Env{OpenCodePassword: "pw", HermesPassword: "pw"},
		Cfg:         &config.ServerConfig{Accel: "kvm"},
		Guest:       stubRunner{},
		GoldenImage: goldenPath,
		Logf:        func(line string) { logs = append(logs, line) },
	}
	return p, st
}

// TestRunInstallsServerModelKey: the panel's model-key arm
// (POST /api/server/model -> cfg.ModelKey) is the canonical credential.
// The per-sandbox env file is written before any key exists, and no route
// copies the server key into it, so a boot under an authenticated upstream
// must install the live key into Env before guest configs are written.
// The live real-model smoke found the gap this pins: every agent boot got
// provider.auth 401 ("missing or wrong API key") because the guest config
// carried an empty key. A blank server key keeps whatever the env file
// holds (bash-era files predate the route and carry their own value).
func TestRunInstallsServerModelKey(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	st.Cfg.ModelKey = "armed-server-key"
	var got string
	st.StartAgent = func(_ guest.Runner, _ sandbox.Ports, e *sandbox.Env) error {
		s.agent++
		got = e.LLMAPIKey
		return nil
	}
	sb := &sandbox.Sandbox{ID: "inst-1", Ports: st.Ports, Settings: sandbox.Settings{Memory: "4G", NetworkMode: "model-only"}}
	if err := Run(sb, st); err != nil {
		t.Fatal(err)
	}
	if got != "armed-server-key" {
		t.Fatalf("StartAgent saw LLMAPIKey %q, want the armed server key", got)
	}

	// Blank arm must not erase a key the env file already carries.
	_, st2 := testState(t, true)
	var s2 seamState
	stubRunSeams(t, &s2)
	st2.Env = &sandbox.Env{OpenCodePassword: "pw", HermesPassword: "pw", LLMAPIKey: "file-era-key"}
	st2.Cfg.ModelKey = ""
	got = ""
	st2.StartAgent = func(_ guest.Runner, _ sandbox.Ports, e *sandbox.Env) error {
		s2.agent++
		got = e.LLMAPIKey
		return nil
	}
	if err := Run(sb, st2); err != nil {
		t.Fatal(err)
	}
	if got != "file-era-key" {
		t.Fatalf("StartAgent saw LLMAPIKey %q, want the env-file key preserved", got)
	}
}

// TestRunUnwindsOnFailure: any error after the first daemon spawn must stop
// every daemon and return the original error.
func TestRunUnwindsOnFailure(t *testing.T) {
	p, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var logs []string
	st.Logf = func(line string) { logs = append(logs, line) }
	boom := errors.New("agent hook failed")
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error {
		s.agent++
		return boom
	}

	// Simulate the host proxy that the Network hook would have started; it must
	// be stopped first and its pidfile removed by StopAll.
	if err := os.WriteFile(p.HostProxyPID, []byte("99999999\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.FSSock, []byte("socket"), 0600); err != nil {
		t.Fatal(err)
	}

	err := Run(&sandbox.Sandbox{ID: "inst-1", Ports: st.Ports, Settings: sandbox.Settings{Memory: "4G", NetworkMode: "model-only"}}, st)
	if !errors.Is(err, boom) {
		t.Fatalf("Run error = %v, want the StartAgent error", err)
	}
	if s.agent != 1 || s.qemu != 1 || s.virtiofs != 1 || s.haproxy != 1 || s.registry != 1 {
		t.Fatalf("pipeline was not fully executed: %+v", s)
	}
	for name, path := range map[string]string{
		"virtiofsd": p.VirtiofsdPID, "haproxy": p.HAProxyPID,
		"registry": p.RegistryPID, "qemu": p.QEMUPID, "host_proxy": p.HostProxyPID,
	} {
		if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s pidfile %s survived unwind (stat error %v)", name, path, statErr)
		}
	}
	if _, statErr := os.Stat(p.FSSock); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("virtiofsd socket survived unwind (stat error %v)", statErr)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "Stopping host_proxy...") || !strings.Contains(joined, "Stopping virtiofsd...") {
		t.Errorf("unwind did not log daemon stops: %q", joined)
	}
	if strings.Index(joined, "Stopping host_proxy...") > strings.Index(joined, "Stopping virtiofsd...") {
		t.Errorf("host_proxy was not stopped first: %q", joined)
	}
}

// TestRunRefusesWhenAlreadyRunning: a live qemu pidfile short-circuits Run
// before any daemon, mount or agent hook can be started.
func TestRunRefusesWhenAlreadyRunning(t *testing.T) {
	p, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)

	cmd := exec.Command("/bin/sleep", "60")
	cmd.Args[0] = "qemu-system-x86_64"
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start fake qemu process: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if err := os.WriteFile(p.QEMUPID, []byte(fmt.Sprint(cmd.Process.Pid)), 0600); err != nil {
		t.Fatal(err)
	}
	// cmd.Start returns before the child has necessarily exec'd; /proc may
	// briefly still show the parent's cmdline.
	live := false
	for i := 0; i < 50; i++ {
		if vm.Running("qemu", p.QEMUPID) {
			live = true
			break
		}
		time.Sleep(10 * time.Millisecond)
		if err := os.WriteFile(p.QEMUPID, []byte(fmt.Sprint(cmd.Process.Pid)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !live {
		raw, _ := os.ReadFile(p.QEMUPID)
		t.Fatalf("fake qemu pidfile %q (pid %d) was not recognised as running", raw, cmd.Process.Pid)
	}

	err := Run(&sandbox.Sandbox{ID: "inst-1", Ports: st.Ports}, st)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("Run error = %v, want ErrAlreadyRunning", err)
	}
	if s.overlay+s.uefi+s.virtiofs+s.haproxy+s.registry+s.qemu+s.ssh+s.mount+s.env+s.agent != 0 {
		t.Fatalf("a pipeline step ran despite live qemu: %+v", s)
	}
	if data, err := os.ReadFile(p.QEMUPID); err != nil || strings.TrimSpace(string(data)) == "" {
		t.Fatalf("live qemu pidfile was modified or removed: %q, %v", data, err)
	}
}

func TestRunFailureBeforeSpawnLeavesPidfilesAlone(t *testing.T) {
	p, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	overlayErr := errors.New("overlay failed")
	ensureOverlay = func(string, string) error { return overlayErr }
	stale := filepath.Join(p.Dir, "stale.pid")
	if err := os.WriteFile(stale, []byte("99999998\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err := Run(&sandbox.Sandbox{ID: "inst-1"}, st)
	if !errors.Is(err, overlayErr) {
		t.Fatalf("Run error = %v, want overlay failure", err)
	}
	if _, statErr := os.Stat(stale); statErr != nil {
		t.Fatalf("StopAll ran before any daemon was spawned: %v", statErr)
	}
}

func TestRunCallsHooksInOrder(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var seq []string
	oldEnv := configureVMEnv
	t.Cleanup(func() { configureVMEnv = oldEnv })
	configureVMEnv = func(r guest.Runner, restrict string) error {
		seq = append(seq, "env:"+restrict)
		return oldEnv(r, restrict)
	}
	st.Network = func(guest.Runner) error { seq = append(seq, "network"); return nil }
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error {
		seq = append(seq, "agent")
		return nil
	}
	if err := Run(&sandbox.Sandbox{ID: "inst-1", Ports: st.Ports, Settings: sandbox.Settings{NetworkMode: "sites"}}, st); err != nil {
		t.Fatal(err)
	}
	want := []string{"env:on", "network", "agent"}
	if !reflect.DeepEqual(seq, want) {
		t.Fatalf("hook order = %q, want %q", seq, want)
	}
}

func TestRunRefusesWithoutGoldenImage(t *testing.T) {
	_, st := testState(t, false)
	err := Run(&sandbox.Sandbox{}, st)
	if err == nil || err.Error() != "Build the system image first." {
		t.Fatalf("Run error = %v, want 'Build the system image first.'", err)
	}
}

// TestQemuConfigForwards pins the settings→RunConfig mapping: declared guest
// ports resolve through the slot family, nil settings resolve to none.
func TestQemuConfigForwards(t *testing.T) {
	ports := sandbox.PortsForSlot(0)
	sb := &sandbox.Sandbox{
		ID: "inst-1", Ports: ports,
		Settings: sandbox.Settings{Memory: "4G", Forwards: []int{3000}},
	}
	got := qemuConfig(sb, nil, true, ports)
	want := []sandbox.ForwardPort{{Host: 20000, Guest: 3000}}
	if !reflect.DeepEqual(got.Forwards, want) {
		t.Fatalf("qemuConfig Forwards = %+v, want %+v", got.Forwards, want)
	}
	if none := qemuConfig(nil, nil, true, ports); len(none.Forwards) != 0 {
		t.Fatalf("nil sandbox produced forwards %+v", none.Forwards)
	}
}
