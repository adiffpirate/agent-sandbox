package net

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startNamedSleeper runs a shell script whose file name contains name. The
// kernel puts the script path in the process cmdline, so /proc/<pid>/cmdline
// carries the fragment a real daemon would have (same helper shape as
// internal/vm/probe_test.go). The whole process group is killed at cleanup.
func startNamedSleeper(t *testing.T, dir, name string) int {
	t.Helper()
	script := filepath.Join(dir, name)
	// A loop keeps the shell (and its script name in cmdline) alive; a bare
	// `sleep` as the last command is exec-optimized by dash, losing the name.
	if err := os.WriteFile(script, []byte("#!/bin/sh\nwhile :; do sleep 1; done\n"), 0700); err != nil {
		t.Fatalf("write helper script %q: %v", script, err)
	}
	cmd := exec.Command(script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper script %q: %v", script, err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	})
	return waitCmdlineReady(t, cmd.Process.Pid)
}

// startLiveHostProxy stands in for a real host proxy: a python3 process whose
// cmdline names host_proxy.py, sleeping instead of serving.
func startLiveHostProxy(t *testing.T, dir string) int {
	t.Helper()
	script := filepath.Join(dir, "host_proxy.py")
	src := "#!/usr/bin/env python3\nimport time\nwhile True:\n    time.sleep(1)\n"
	if err := os.WriteFile(script, []byte(src), 0700); err != nil {
		t.Fatalf("write host_proxy.py helper: %v", err)
	}
	cmd := exec.Command(script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start host_proxy.py helper: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	})
	return waitCmdlineReady(t, cmd.Process.Pid)
}

// waitCmdlineReady blocks until /proc/<pid>/cmdline has content: cmd.Start
// can return before the interpreter finishes exec, and /proc cmdline is empty
// during that window.
func waitCmdlineReady(t *testing.T, pid int) int {
	t.Helper()
	for i := 0; i < 200; i++ {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if err == nil && len(data) > 0 {
			return pid
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("pid %d cmdline never became readable", pid)
	return 0
}

func writeProxyPidfile(t *testing.T, path string, pid int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0600); err != nil {
		t.Fatalf("write pidfile %q: %v", path, err)
	}
}

// TestProxyRunningStalePidfile: a pid that cannot exist is stale, and the
// pidfile is deleted like bash is_running's rm on ESRCH.
func TestProxyRunningStalePidfile(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "host_proxy.pid")
	writeProxyPidfile(t, pidFile, 2147483646)

	if proxyRunning(pidFile) {
		t.Fatal("proxyRunning returned true for a pid that cannot exist")
	}
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale pidfile still present (stat error %v)", err)
	}
}

// TestProxyRunningRecycledPidIsStale is the security half: a bare kill -0
// would call a recycled PID the host proxy, so the 'sites' firewall keeps
// DNATing guest egress to a port nothing listens on — silent whitelist
// breakage. A live pid whose cmdline lacks host_proxy must be treated as
// stale, and its pidfile removed.
func TestProxyRunningRecycledPidIsStale(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "host_proxy.pid")

	squatter := startNamedSleeper(t, dir, "logrotate") // alive, but no host_proxy fragment
	writeProxyPidfile(t, pidFile, squatter)

	if proxyRunning(pidFile) {
		t.Fatalf("proxyRunning accepted recycled pid %d whose cmdline lacks host_proxy", squatter)
	}
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recycled-pid pidfile still present (stat error %v)", err)
	}
}

// TestProxyRunningLiveHostProxy: a live python3 process whose cmdline names
// host_proxy.py is the proxy, and its pidfile must survive the probe.
func TestProxyRunningLiveHostProxy(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "host_proxy.pid")

	proxy := startLiveHostProxy(t, dir)
	writeProxyPidfile(t, pidFile, proxy)

	if !proxyRunning(pidFile) {
		t.Fatalf("proxyRunning rejected live host_proxy.py pid %d", proxy)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatalf("live pidfile was deleted: %v", err)
	}
}

// scriptDecision writes the HostProxyScript const next to a throwaway dir and
// evaluates an expression against it as an imported module: the script's
// __main__ guard keeps the listening main() out of an import, and sys.argv is
// replaced before the import because the module still reads its two argv
// entries at top level.
func scriptDecision(t *testing.T, expr string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "host_proxy.py"), []byte(HostProxyScript), 0644); err != nil {
		t.Fatalf("write host_proxy.py: %v", err)
	}
	code := fmt.Sprintf(
		"import sys; sys.argv = ['host_proxy.py', '0', '/nonexistent-whitelist']; "+
			"sys.path.insert(0, %s); import host_proxy; print(host_proxy.%s)",
		strconv.Quote(dir), expr)
	out, err := exec.Command("python3", "-c", code).CombinedOutput()
	if err != nil {
		t.Fatalf("python3 -c ...%s: %v\n%s", expr, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestAddrAllowedMatrix is the SSRF gate's truth table: the host proxy runs on
// the host, so every private/loopback/link-local/multicast/reserved address
// plus CGNAT 100.64.0.0/10 must be refused (is_private no longer covers CGNAT
// on recent Pythons — 100.64.0.1 and 100.100.100.100 pin both edges), while
// ordinary public hosts stay allowed.
func TestAddrAllowedMatrix(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"127.0.0.1", false},
		{"10.0.2.2", false}, // the slirp gateway: host-side pivot
		{"192.168.0.220", false},
		{"169.254.1.1", false},
		{"100.64.0.1", false},
		{"100.100.100.100", false},
		{"fc00::1", false},
		{"::1", false},
		{"fe80::1", false},
		{"8.8.8.8", true},
		{"93.184.216.34", true},
		{"2606:2800:220:1::", true},
	}
	for _, tc := range cases {
		t.Run(tc.ip, func(t *testing.T) {
			want := "False"
			if tc.want {
				want = "True"
			}
			if got := scriptDecision(t, "addr_allowed("+strconv.Quote(tc.ip)+")"); got != want {
				t.Fatalf("addr_allowed(%s) = %s, want %s", tc.ip, got, want)
			}
		})
	}
}

// TestDNSFilterResponseCases drives the guest-DNS half of the guard: public
// answers pass through untouched, a mixed answer keeps only the public one
// (rebuilt, ANCOUNT fixed), and an all-private answer must become NXDOMAIN so
// the guest never dials an address the proxy would refuse anyway.
func TestDNSFilterResponseCases(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "host_proxy.py"), []byte(HostProxyScript), 0644); err != nil {
		t.Fatalf("write host_proxy.py: %v", err)
	}
	prog := `
import socket, struct, sys
sys.argv = ['host_proxy.py', '0', '/nonexistent-whitelist']
sys.path.insert(0, %s)
import host_proxy as m

def enc(name):
    out = b''
    for label in name.split(b'.'):
        out += bytes([len(label)]) + label
    return out + b'\x00'

query = b'\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00' + enc(b'a.test') + struct.pack('>HH', 1, 1)

def response(ips):
    an = b''
    for ip in ips:
        an += b'\xc0\x0c' + struct.pack('>HHIH', 1, 1, 60, 4) + socket.inet_aton(ip)
    header = query[:2] + b'\x81\x80' + struct.pack('>HHHH', 1, len(ips), 0, 0)
    return header + query[12:] + an

r = m.filter_dns_response('a.test', query, response(['93.184.216.34']))
print('passthrough', r == response(['93.184.216.34']))

r = m.filter_dns_response('a.test', query, response(['127.0.0.1', '93.184.216.34']))
print('mixed', struct.unpack('>H', r[6:8])[0] == 1 and
      socket.inet_aton('127.0.0.1') not in r and socket.inet_aton('93.184.216.34') in r)

r = m.filter_dns_response('a.test', query, response(['10.0.2.2']))
print('allprivate', r == m.nxdomain_response(query))

def response_txt(ips):
    # A TXT answer alongside the A answers: verbatim-safe only when nothing drops.
    records = b'\xc0\x0c' + struct.pack('>HHIH', 16, 1, 60, 5) + b'\x04test'
    for ip in ips:
        records += b'\xc0\x0c' + struct.pack('>HHIH', 1, 1, 60, 4) + socket.inet_aton(ip)
    header = query[:2] + b'\x81\x80' + struct.pack('>HHHH', 1, len(ips) + 1, 0, 0)
    return header + query[12:] + records

r = m.filter_dns_response('a.test', query, response_txt(['93.184.216.34']))
print('opaque_kept', r == response_txt(['93.184.216.34']))

r = m.filter_dns_response('a.test', query, response_txt(['10.0.2.2']))
print('opaque_dropped', r == m.nxdomain_response(query))
`
	out, err := exec.Command("python3", "-c", fmt.Sprintf(prog, strconv.Quote(dir))).CombinedOutput()
	if err != nil {
		t.Fatalf("filter_dns_response driver: %v\n%s", err, out)
	}
	for _, want := range []string{"passthrough True", "mixed True", "allprivate True",
		"opaque_kept True", "opaque_dropped True"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("filter_dns_response: missing %q in output:\n%s", want, out)
		}
	}
}
