package net

import (
	stdnet "net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

func fixtureString(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(fixturePath(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestFirewallNFTFixture freezes the rendered nft ruleset against the bash NFT
// heredoc captured with the slot-0 ports (host proxy 14000, agent VM 19090).
func TestFirewallNFTFixture(t *testing.T) {
	ports := sandbox.PortsForSlot(0)
	if got, want := FirewallNFT(ports, nil), fixtureString(t, "firewall.nft"); got != want {
		t.Fatalf("FirewallNFT differs from bash fixture:\n got:\n%s\nwant:\n%s", got, want)
	}

	// Other slots must substitute both ports, not reuse the fixture values.
	got := FirewallNFT(sandbox.PortsForSlot(1), nil)
	if !strings.Contains(got, "10.0.2.100:14010") || !strings.Contains(got, "tcp dport 19100 accept") {
		t.Fatalf("FirewallNFT did not substitute the slot-1 ports:\n%s", got)
	}
	if strings.Contains(got, "10.0.2.100:14000") || strings.Contains(got, "tcp dport 19090 accept") {
		t.Fatalf("FirewallNFT kept the slot-0 ports:\n%s", got)
	}
}

// TestGuestArtifactsByteEqual requires every generated script/unit to equal
// its fixture byte-for-byte — any escaping difference changes the guest.
// The host_proxy.py fixture records the Plan D Task 3 hardened script, not
// the original bash heredoc: the private-address guard is an intentional
// divergence, and the fixture now pins that hardened behavior instead.
func TestGuestArtifactsByteEqual(t *testing.T) {
	cases := []struct {
		fixture string
		got     string
	}{
		{"host_proxy.py", HostProxyScript},
		{"agent-sandbox-firewall.sh", GuestFirewallScript()},
		{"dns_proxy.py", DnsProxyPy()},
		{"dns-proxy.service", DnsProxyUnit()},
		{"sandbox-firewall.service", FirewallUnit()},
	}
	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			if want := fixtureString(t, tc.fixture); tc.got != want {
				t.Fatalf("%s differs from bash fixture:\n got:\n%s\nwant:\n%s", tc.fixture, tc.got, want)
			}
		})
	}
}

func TestWhitelistFileTrimDedup(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	domains := []string{" github.com ", "", "npmjs.org\t", "github.com", "   ", "exa mple.com", "pypi.org"}
	if err := WriteWhitelist(p, domains); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p.WhitelistFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "github.com\nnpmjs.org\nexample.com\npypi.org\n"
	if string(data) != want {
		t.Fatalf("whitelist = %q, want %q", data, want)
	}
}

func TestStartHostProxyWritesScriptAndArgs(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	ports := sandbox.Ports{HostProxy: freePort(t)}

	oldStart, oldSleep := hostProxyStart, hostProxySleep
	t.Cleanup(func() { hostProxyStart, hostProxySleep = oldStart, oldSleep })
	hostProxySleep = func(time.Duration) {}
	var gotBin, gotLog, gotPid string
	var gotArgs []string
	hostProxyStart = func(bin, logPath, pidFile string, args ...string) error {
		gotBin, gotLog, gotPid = bin, logPath, pidFile
		gotArgs = append([]string(nil), args...)
		// A live process of this test stands in for the spawned python3.
		return os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0600)
	}

	if err := StartHostProxy(p, ports, nil); err != nil {
		t.Fatal(err)
	}
	if gotBin != "python3" || gotLog != p.HostProxyLog || gotPid != p.HostProxyPID {
		t.Fatalf("spawn = %q, %q, %q", gotBin, gotLog, gotPid)
	}
	wantArgs := []string{p.HostProxyScript, strconv.Itoa(ports.HostProxy), p.WhitelistFile}
	if strings.Join(gotArgs, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("args = %q, want %q", gotArgs, wantArgs)
	}
	data, err := os.ReadFile(p.HostProxyScript)
	if err != nil || string(data) != fixtureString(t, "host_proxy.py") {
		t.Fatalf("host proxy script was not written byte-for-byte: %v", err)
	}
}

func TestStartHostProxyRejectsBusyPortAndSkipsLiveProxy(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}

	// Busy port: no spawn may happen.
	oldStart := hostProxyStart
	t.Cleanup(func() { hostProxyStart = oldStart })
	spawned := false
	hostProxyStart = func(string, string, string, ...string) error { spawned = true; return nil }
	ln, err := stdnet.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*stdnet.TCPAddr).Port
	if err := StartHostProxy(p, sandbox.Ports{HostProxy: port}, nil); err == nil ||
		!strings.Contains(err.Error(), strconv.Itoa(port)) || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("busy port error = %v", err)
	}
	if spawned {
		t.Fatal("host proxy was spawned despite a busy port")
	}
	_ = ln.Close()

	// Live pidfile: bash skips start, and the port is not probed. The pid
	// must belong to a process whose cmdline names host_proxy.py — a merely
	// live pid is exactly the recycled-PID case that must NOT count.
	livePID := startLiveHostProxy(t, t.TempDir())
	if err := os.WriteFile(p.HostProxyPID, []byte(strconv.Itoa(livePID)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := StartHostProxy(p, sandbox.Ports{HostProxy: port}, nil); err != nil {
		t.Fatal(err)
	}
	if spawned {
		t.Fatal("host proxy was spawned despite a live pidfile")
	}
}

func TestStartHostProxyDeadProcessFailsClosed(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	oldStart, oldSleep := hostProxyStart, hostProxySleep
	t.Cleanup(func() { hostProxyStart, hostProxySleep = oldStart, oldSleep })
	hostProxySleep = func(time.Duration) {}
	hostProxyStart = func(_, _, pidFile string, _ ...string) error {
		return os.WriteFile(pidFile, []byte("2147483647\n"), 0600)
	}
	err := StartHostProxy(p, sandbox.Ports{HostProxy: freePort(t)}, nil)
	if err == nil || !strings.Contains(err.Error(), "failed to start") || !strings.Contains(err.Error(), p.HostProxyLog) {
		t.Fatalf("dead process error = %v", err)
	}
}

// TestFirewallNFTForwards pins the declared-forward accepts: one slirp-
// gateway accept line per declared guest port, declaration order, sitting
// between the AgentVM accept and the chain close; the no-forward rendering
// stays the fixture itself.
func TestFirewallNFTForwards(t *testing.T) {
	ports := sandbox.PortsForSlot(0)
	base := FirewallNFT(ports, nil)
	if base != fixtureString(t, "firewall.nft") {
		t.Fatal("nil-forward rendering is no longer the fixture")
	}
	got := FirewallNFT(ports, []int{3000, 5173})
	for _, want := range []string{
		"    ip saddr 10.0.2.2 tcp dport 3000 accept\n",
		"    ip saddr 10.0.2.2 tcp dport 5173 accept\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("FirewallNFT(forwards) missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "tcp dport 3000 accept") > strings.Index(got, "tcp dport 5173 accept") {
		t.Fatal("accept lines are not in declaration order")
	}
}
