package vm

import (
	"context"
	"fmt"
	stdnet "net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

func fixturePath(name string) string {
	return filepath.Join("..", "..", "tests", "fixtures", name)
}

// TestQEMUArgvFixture freezes both the full argv order and the -netdev string
// against the bash start_qemu authority at slot-0 ports.
func TestQEMUArgvFixture(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(filepath.Dir(p.OVMFVars), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "OVMF_CODE.fd"), []byte("code"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.OVMFVars, []byte("vars"), 0600); err != nil {
		t.Fatal(err)
	}

	ports := sandbox.PortsForSlot(0)
	cfg := RunConfig{
		VMName: "agent-sandbox-inst-1", Memory: "4G", Threads: 8,
		Accel: "kvm", CPUModel: "host", Restrict: true,
	}
	netdev, err := os.ReadFile(fixturePath("qemu-netdev"))
	if err != nil {
		t.Fatal(err)
	}
	wantNetdev := string(netdev)

	argv := QEMUArgv(p, ports, cfg)
	var gotNetdev string
	for i, arg := range argv {
		if arg == "-netdev" && i+1 < len(argv) {
			gotNetdev = argv[i+1]
		}
	}
	if gotNetdev != wantNetdev {
		t.Fatalf("-netdev = %q, want fixture %q", gotNetdev, wantNetdev)
	}

	want := []string{
		"qemu-system-x86_64",
		"-name", cfg.VMName,
		"-accel", "kvm",
		"-cpu", "host", "-smp", "8", "-m", "4G",
		"-display", "none", "-monitor", "none", "-serial", "file:" + p.QEMULog,
		"-daemonize", "-pidfile", p.QEMUPID,
		"-drive", "if=pflash,format=raw,readonly=on,file=" + filepath.Join(stateDir, "OVMF_CODE.fd"),
		"-drive", "if=pflash,format=raw,file=" + p.OVMFVars,
		"-drive", "file=" + p.SessionImage + ",if=virtio,format=qcow2",
		"-device", "virtio-net-pci,netdev=host",
		"-netdev", wantNetdev,
		"-object", "memory-backend-memfd,id=mem,size=4G,share=on",
		"-numa", "node,memdev=mem",
		"-chardev", "socket,id=fs0,path=" + p.FSSock,
		"-device", "vhost-user-fs-pci,chardev=fs0,tag=workdir",
	}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("QEMUArgv =\n%q\nwant\n%q", argv, want)
	}
}

// TestQEMUArgvWebOnGuestfwd pins the web-on netdev: the fixture string (the
// web-OFF authority) plus exactly one appended guestfwd segment mapping the
// pinned guest port 8444 to the slot's host-side webpipe port (slot 0 =
// 15000). The off-path byte-identity stays pinned by TestQEMUArgvFixture.
func TestQEMUArgvWebOnGuestfwd(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(filepath.Dir(p.OVMFVars), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "OVMF_CODE.fd"), []byte("code"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.OVMFVars, []byte("vars"), 0600); err != nil {
		t.Fatal(err)
	}

	ports := sandbox.PortsForSlot(0)
	if ports.WebPipe != 15000 {
		t.Fatalf("slot-0 WebPipe = %d, want 15000", ports.WebPipe)
	}
	cfg := RunConfig{
		VMName: "agent-sandbox-inst-1", Memory: "4G", Threads: 8,
		Accel: "kvm", CPUModel: "host", Restrict: true, WebPipe: ports.WebPipe,
	}
	netdev, err := os.ReadFile(fixturePath("qemu-netdev"))
	if err != nil {
		t.Fatal(err)
	}

	var gotNetdev string
	full := QEMUArgv(p, ports, cfg)
	for i, arg := range full {
		if arg == "-netdev" && i+1 < len(full) {
			gotNetdev = full[i+1]
		}
	}
	want := string(netdev) + ",guestfwd=tcp:10.0.2.100:8444-cmd:socat - TCP:127.0.0.1:15000"
	if gotNetdev != want {
		t.Fatalf("-netdev with WebPipe = %q, want %q", gotNetdev, want)
	}
	if WebPipeGuestPort != 8444 {
		t.Errorf("WebPipeGuestPort = %d, want 8444", WebPipeGuestPort)
	}
}

func TestPFlashSplitAndCombined(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(filepath.Dir(p.OVMFVars), 0700); err != nil {
		t.Fatal(err)
	}
	code := filepath.Join(stateDir, "OVMF_CODE.fd")
	if err := os.WriteFile(p.OVMFVars, []byte("vars"), 0600); err != nil {
		t.Fatal(err)
	}

	split := PFlashArgs(p)
	want := []string{
		"-drive", "if=pflash,format=raw,readonly=on,file=" + code,
		"-drive", "if=pflash,format=raw,file=" + p.OVMFVars,
	}
	if !reflect.DeepEqual(split, want) {
		t.Fatalf("split PFlashArgs = %q, want %q", split, want)
	}

	if err := os.Remove(p.OVMFVars); err != nil {
		t.Fatal(err)
	}
	combined := PFlashArgs(p)
	wantCombined := []string{"-drive", "if=pflash,format=raw,file=" + code}
	if !reflect.DeepEqual(combined, wantCombined) {
		t.Fatalf("combined PFlashArgs = %q, want %q", combined, wantCombined)
	}
}

func TestEnsureUEFICopiesSyncsOnlyChangedBytes(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	codeSrc := filepath.Join(t.TempDir(), "code.fd")
	varsSrc := filepath.Join(t.TempDir(), "vars.fd")
	if err := os.WriteFile(codeSrc, []byte("code v1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(varsSrc, []byte("vars v1"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OVMF_CODE_SOURCE", codeSrc)
	t.Setenv("OVMF_VARS_SOURCE", varsSrc)

	if err := EnsureUEFICopies(stateDir, p, nil); err != nil {
		t.Fatal(err)
	}
	codeCopy, varsCopy := UEFICodeCopy(stateDir), p.OVMFVars
	for path, want := range map[string]string{codeCopy: "code v1", varsCopy: "vars v1"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v; want %q", path, data, err, want)
		}
	}

	before, err := os.Stat(codeCopy)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureUEFICopies(stateDir, p, nil); err != nil {
		t.Fatal(err)
	}
	unchanged, err := os.Stat(codeCopy)
	if err != nil || !unchanged.ModTime().Equal(before.ModTime()) {
		t.Fatalf("unchanged firmware was rewritten: %v, %v", unchanged, err)
	}

	if err := os.WriteFile(codeSrc, []byte("code v2"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureUEFICopies(stateDir, p, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(codeCopy)
	if err != nil || string(data) != "code v2" {
		t.Fatalf("updated code copy = %q, %v", data, err)
	}
}

func TestEnsureUEFICopiesCombinedRemovesVars(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	codeSrc := filepath.Join(t.TempDir(), "OVMF.fd")
	if err := os.WriteFile(codeSrc, []byte("combined"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.OVMFVars, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OVMF_CODE_SOURCE", codeSrc)
	t.Setenv("OVMF_VARS_SOURCE", "")
	old := findUEFIVars
	t.Cleanup(func() { findUEFIVars = old })
	findUEFIVars = func() (string, bool) { return "", false }
	if err := EnsureUEFICopies(stateDir, p, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.OVMFVars); !os.IsNotExist(err) {
		t.Fatalf("stale vars copy survived combined firmware: %v", err)
	}
	if got := PFlashArgs(p); len(got) != 2 || strings.Contains(got[1], "readonly=on") {
		t.Fatalf("combined firmware pflash = %q", got)
	}
}

func TestStartVirtiofsdArgs(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}

	oldStart, oldFind, oldPoll := virtiofsdStart, findVirtiofsd, virtiofsdPoll
	t.Cleanup(func() { virtiofsdStart, findVirtiofsd, virtiofsdPoll = oldStart, oldFind, oldPoll })
	findVirtiofsd = func() (string, bool) { return "/fake/virtiofsd", true }
	virtiofsdPoll = 5 * time.Millisecond
	var gotBin, gotLog, gotPid string
	var gotArgs []string
	var listener stdnet.Listener
	virtiofsdStart = func(bin, logPath, pidFile string, args ...string) error {
		gotBin, gotLog, gotPid, gotArgs = bin, logPath, pidFile, append([]string(nil), args...)
		if err := os.WriteFile(pidFile, []byte("12345\n"), 0600); err != nil {
			return err
		}
		// The real daemon creates the socket after StartVirtiofsd removes any
		// stale one; the fake must do the same.
		var err error
		listener, err = stdnet.Listen("unix", p.FSSock)
		return err
	}
	t.Cleanup(func() {
		if listener != nil {
			listener.Close()
		}
		_ = os.Remove(p.FSSock)
	})

	if err := StartVirtiofsd(p, "/work/project", true, 1001, 1002); err != nil {
		t.Fatal(err)
	}
	if gotBin != "/fake/virtiofsd" || gotLog != p.VirtiofsdLog || gotPid != p.VirtiofsdPID {
		t.Fatalf("spawn = %q, %q, %q", gotBin, gotLog, gotPid)
	}
	want := []string{
		"--socket-path=" + p.FSSock,
		"--shared-dir=/work/project",
		"--sandbox", "namespace",
		fmt.Sprintf("--uid-map=:1001:%d:1:", os.Getuid()),
		fmt.Sprintf("--gid-map=:1002:%d:1:", os.Getgid()),
		"--readonly",
	}
	if !reflect.DeepEqual(gotArgs, want) {
		t.Fatalf("virtiofsd args = %q, want %q", gotArgs, want)
	}
}

func TestStartVirtiofsdTimesOutNamingLog(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	oldStart, oldFind, oldPoll, oldTimeout := virtiofsdStart, findVirtiofsd, virtiofsdPoll, virtiofsdTimeout
	t.Cleanup(func() {
		virtiofsdStart, findVirtiofsd, virtiofsdPoll, virtiofsdTimeout = oldStart, oldFind, oldPoll, oldTimeout
	})
	findVirtiofsd = func() (string, bool) { return "/fake/virtiofsd", true }
	virtiofsdPoll = time.Millisecond
	virtiofsdTimeout = 10 * time.Millisecond
	virtiofsdStart = func(string, string, string, ...string) error { return nil }

	err := StartVirtiofsd(p, "/work", false, 1001, 1002)
	if err == nil || !strings.Contains(err.Error(), p.VirtiofsdLog) {
		t.Fatalf("timeout error = %v, want the virtiofsd log path", err)
	}
}

func TestEnsureOverlaySkipsExisting(t *testing.T) {
	orig := build.Exec
	t.Cleanup(func() { build.Exec = orig })
	var calls []string
	build.Exec = func(_ context.Context, dir, name string, args ...string) (string, error) {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		return "", nil
	}

	golden := filepath.Join(t.TempDir(), "golden.qcow2")
	session := filepath.Join(t.TempDir(), "session.qcow2")
	if err := os.WriteFile(session, []byte("existing overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureOverlay(golden, session); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("existing overlay ran commands: %q", calls)
	}

	if err := os.Remove(session); err != nil {
		t.Fatal(err)
	}
	if err := EnsureOverlay(golden, session); err != nil {
		t.Fatal(err)
	}
	want := []string{"qemu-img create -f qcow2 -b " + golden + " -F qcow2 " + session + " 20G"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("commands = %q, want %q", calls, want)
	}
}

// TestQEMUArgvForwards pins the declared-forward segments: the fixture string
// (the no-forwards authority) with one hostfwd segment per forward inserted
// after the two fixed hostfwd segments and before the guestfwd segments.
func TestQEMUArgvForwards(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(filepath.Dir(p.OVMFVars), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "OVMF_CODE.fd"), []byte("code"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.OVMFVars, []byte("vars"), 0600); err != nil {
		t.Fatal(err)
	}

	ports := sandbox.PortsForSlot(0)
	cfg := RunConfig{
		VMName: "agent-sandbox-inst-1", Memory: "4G", Threads: 8,
		Accel: "kvm", CPUModel: "host", Restrict: true,
		Forwards: []sandbox.ForwardPort{{Host: 20000, Guest: 3000}, {Host: 20001, Guest: 5173}},
	}
	netdevData, err := os.ReadFile(fixturePath("qemu-netdev"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(netdevData), ",guestfwd=", 2)
	if len(parts) != 2 {
		t.Fatal("fixture has no guestfwd segment to split on")
	}
	want := parts[0] +
		",hostfwd=tcp:127.0.0.1:20000-:3000,hostfwd=tcp:127.0.0.1:20001-:5173" +
		",guestfwd=" + parts[1]

	argv := QEMUArgv(p, ports, cfg)
	var gotNetdev string
	for i, arg := range argv {
		if arg == "-netdev" && i+1 < len(argv) {
			gotNetdev = argv[i+1]
		}
	}
	if gotNetdev != want {
		t.Fatalf("-netdev with forwards = %q, want %q", gotNetdev, want)
	}
}

// TestQEMUArgvForwardLAN pins the LAN toggle's effect on the slirp port:
// with the toggle OFF slirp owns the family port on loopback; with it ON
// slirp moves to the internal port (family+1000) on loopback and haproxy
// republishes the family port on every interface — slirp's own non-loopback
// hostfwd accepts but does not relay, so LAN exposure never rides it. The
// fixed control pair (ssh/agentVM) never moves in either state.
func TestQEMUArgvForwardLAN(t *testing.T) {
	stateDir := t.TempDir()
	p := sandbox.PathsFor(stateDir, "inst-1")
	if err := os.MkdirAll(filepath.Dir(p.OVMFVars), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "OVMF_CODE.fd"), []byte("code"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.OVMFVars, []byte("vars"), 0600); err != nil {
		t.Fatal(err)
	}
	ports := sandbox.PortsForSlot(0)
	netdevData, err := os.ReadFile(fixturePath("qemu-netdev"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(netdevData), ",guestfwd=", 2)
	if len(parts) != 2 {
		t.Fatal("fixture has no guestfwd segment to split on")
	}
	netdev := func(cfg RunConfig) string {
		t.Helper()
		argv := QEMUArgv(p, ports, cfg)
		for i, arg := range argv {
			if arg == "-netdev" && i+1 < len(argv) {
				return argv[i+1]
			}
		}
		t.Fatal("no -netdev in argv")
		return ""
	}
	base := RunConfig{
		VMName: "agent-sandbox-inst-1", Memory: "4G", Threads: 8,
		Accel: "kvm", CPUModel: "host", Restrict: true,
		Forwards: []sandbox.ForwardPort{{Host: 20000, Guest: 3000}},
	}
	// Toggle off: the declared forward stays loopback-only.
	if got, want := netdev(base), parts[0]+
		",hostfwd=tcp:127.0.0.1:20000-:3000"+
		",guestfwd="+parts[1]; got != want {
		t.Fatalf("-netdev with LAN off = %q, want %q", got, want)
	}
	// Toggle on: the declared forward moves to its internal loopback port
	// (haproxy republishes the family port); the fixed pair (inside parts[0])
	// does not move with it.
	base.ForwardsLAN = true
	if got, want := netdev(base), parts[0]+
		",hostfwd=tcp:127.0.0.1:21000-:3000"+
		",guestfwd="+parts[1]; got != want {
		t.Fatalf("-netdev with LAN on = %q, want %q", got, want)
	}
}
