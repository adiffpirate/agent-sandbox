package orchestrator

import (
	"errors"
	"fmt"
	stdnet "net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/net"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Pins for the startup legacy retirement (task 1.9): a self-update restarts
// the user unit with KillMode=process, so a haproxy started by the OLD daemon
// keeps running with the OLD config that still publishes the raw unauthenticated
// agent frontend. RetireLegacyAgentFrontends must stop that process and restart
// haproxy LLM-only — fail closed — before the daemon serves. The fakes below
// need no real haproxy: a script FILE named haproxy carries the cmdline
// fragment vm.Running looks for (the startNamedSleeper pattern of
// internal/vm/probe_test.go), and the startHAProxy seam records the restart.

// legacyConfFixture renders the PRE-1.7 haproxy config — the one a legacy
// haproxy process still runs with after a self-update restart — with the
// sandbox's own ports substituted. The agent frontend is the raw
// unauthenticated pass-through task 1.9 must retire.
func legacyConfFixture(ports sandbox.Ports) string {
	return fmt.Sprintf(`global
  log stdout format raw local0
  maxconn 256

defaults
  mode http
  log global
  timeout connect 1s
  timeout client 1m
  timeout server 2m

frontend llm_in
  bind 0.0.0.0:%d
  default_backend llm_out

backend llm_out
  server llm 127.0.0.1:8080
  option accept-invalid-http-response

# The agent port is shared by both agents and republished by HAProxy. QEMU
# listens only on 127.0.0.1:%d, while HAProxy publishes it on every host
# interface.
frontend agent_in
  mode tcp
  bind 0.0.0.0:%d
  default_backend agent_out

backend agent_out
  mode tcp
  server agent 127.0.0.1:%d check
  timeout connect 2s
  timeout server 1h
`, ports.LLMProxy, ports.AgentVM, ports.AgentWeb, ports.AgentVM)
}

func procCmdlinePath(pid int) string {
	return "/proc/" + strconv.Itoa(pid) + "/cmdline"
}

// procLive reports whether pid is still the fake haproxy: a non-empty cmdline
// carrying the fragment. A gone process, a zombie (empty cmdline) and a reused
// pid all read as dead.
func procLive(pid int) bool {
	data, err := os.ReadFile(procCmdlinePath(pid))
	return err == nil && len(data) > 0 && strings.Contains(string(data), "haproxy")
}

func procGone(pid int) bool { return !procLive(pid) }

// waitProcGone polls until pid is gone or 5s pass.
func waitProcGone(t *testing.T, pid int) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if procGone(pid) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// startFakeHAProxy runs a shell script whose FILE NAME contains "haproxy", so
// /proc/<pid>/cmdline carries the fragment vm.Running looks for. The whole
// process group is killed at the end of the test. ignoreTerm installs
// `trap ” TERM` so the script survives SIGTERM — the SIGKILL-escalation pin.
func startFakeHAProxy(t *testing.T, dir string, ignoreTerm bool) int {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatalf("mkdir fake haproxy dir %q: %v", dir, err)
	}
	script := filepath.Join(dir, "haproxy")
	body := "#!/bin/sh\nwhile :; do sleep 1; done\n"
	if ignoreTerm {
		body = "#!/bin/sh\ntrap '' TERM\nwhile :; do sleep 1; done\n"
	}
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatalf("write fake haproxy script %q: %v", script, err)
	}
	cmd := exec.Command(script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fake haproxy: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	})
	// cmd.Start can return before the interpreter finishes exec; /proc cmdline
	// is empty during that window. Wait until it actually has content.
	for i := 0; i < 200; i++ {
		if data, err := os.ReadFile(procCmdlinePath(cmd.Process.Pid)); err == nil && len(data) > 0 {
			return cmd.Process.Pid
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fake haproxy pid %d never grew a cmdline", cmd.Process.Pid)
	return 0
}

// freeTestPort reserves a port by binding and releasing it.
func freeTestPort(t *testing.T) int {
	t.Helper()
	ln, err := stdnet.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free port: %v", err)
	}
	port := ln.Addr().(*stdnet.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("release free port %d: %v", port, err)
	}
	return port
}

// retirePorts builds an explicit port family for a seeded sandbox (the
// registry persists Ports, so the retirement sees exactly these).
func retirePorts(t *testing.T) sandbox.Ports {
	t.Helper()
	return sandbox.Ports{
		SSH:       2222,
		LLMProxy:  freeTestPort(t),
		AgentWeb:  freeTestPort(t),
		AgentVM:   freeTestPort(t),
		Registry:  freeTestPort(t),
		HostProxy: freeTestPort(t),
		WebPipe:   freeTestPort(t),
	}
}

// seedRetireSandbox registers a sandbox with the given port family.
func seedRetireSandbox(t *testing.T, reg *sandbox.Registry, name string, ports sandbox.Ports) *sandbox.Sandbox {
	t.Helper()
	sb, err := reg.Create(name, "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatalf("create %q: %v", name, err)
	}
	sb.Ports = ports
	if err := reg.Update(sb); err != nil {
		t.Fatalf("update ports for %q: %v", name, err)
	}
	return sb
}

// seedLegacyInstance writes the legacy haproxy.conf and (optionally) a pidfile
// naming pid into the sandbox's instance dir.
func seedLegacyInstance(t *testing.T, dir string, sb *sandbox.Sandbox, pid int) sandbox.Paths {
	t.Helper()
	p := sandbox.PathsFor(dir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatalf("mkdir instance dir: %v", err)
	}
	if err := os.WriteFile(p.HAProxyConf, []byte(legacyConfFixture(sb.Ports)), 0600); err != nil {
		t.Fatalf("write legacy haproxy.conf: %v", err)
	}
	if pid > 0 {
		if err := os.WriteFile(p.HAProxyPID, []byte(strconv.Itoa(pid)+"\n"), 0600); err != nil {
			t.Fatalf("write haproxy pidfile: %v", err)
		}
	}
	return p
}

// TestRetireLegacyAgentFrontendsStopsLegacyAndRestartsLLMOnly is the core
// pin: a sandbox whose haproxy pidfile is LIVE and whose haproxy.conf still
// carries the raw agent frontend gets that process stopped, the fresh LLM-only
// config on disk, and haproxy restarted through the startHAProxy seam with the
// SAME config boot would install — model host/port from cfg, LAN forwards from
// the sandbox settings (shared haproxyConfigFor helper, task 1.9).
func TestRetireLegacyAgentFrontendsStopsLegacyAndRestartsLLMOnly(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	ports := retirePorts(t)
	sb := seedRetireSandbox(t, reg, "legacy", ports)
	// LAN forwards on: the restart must republish them exactly like boot.
	sb.Settings.ForwardsLAN = true
	sb.Settings.Forwards = []int{3000, 9000}
	if err := reg.Update(sb); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	pid := startFakeHAProxy(t, filepath.Join(dir, "fake"), false)
	p := seedLegacyInstance(t, dir, sb, pid)

	cfg := &config.ServerConfig{ModelHost: "192.168.31.50", ModelPort: 12345}
	var (
		startCalls  int
		gotPaths    sandbox.Paths
		gotPorts    sandbox.Ports
		gotConf     string
		gotLanPorts []int
		logged      []string
	)
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(p sandbox.Paths, ports sandbox.Ports, conf string, lanPorts []int, _ func(string)) error {
		startCalls++
		gotPaths, gotPorts, gotConf, gotLanPorts = p, ports, conf, lanPorts
		return nil
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, cfg, func(s string) { logged = append(logged, s) })

	if len(errs) != 0 {
		t.Fatalf("unexpected retirement errors: %v", errs)
	}
	if len(migrated) != 1 || migrated[0] != sb.ID {
		t.Fatalf("migrated = %v, want [%s]", migrated, sb.ID)
	}
	if startCalls != 1 {
		t.Fatalf("start hook called %d times, want 1", startCalls)
	}
	if !waitProcGone(t, pid) {
		t.Fatal("the legacy haproxy process is still alive after retirement")
	}
	if _, err := os.Stat(p.HAProxyPID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("legacy pidfile still present after retirement (stat error %v)", err)
	}

	// The restarted invocation carries the sandbox's own paths and ports...
	if gotPaths.Dir != p.Dir || gotPorts != sb.Ports {
		t.Errorf("start hook got paths %q ports %+v, want instance of %s", gotPaths.Dir, gotPorts, sb.ID)
	}
	// ...and the CURRENT LLM-only config: no raw agent frontend, the LLM
	// family from cfg, the LAN forwards from the settings.
	if strings.Contains(gotConf, "agent_in") || strings.Contains(gotConf, "backend agent_out") ||
		strings.Contains(gotConf, fmt.Sprintf("bind 0.0.0.0:%d", ports.AgentWeb)) {
		t.Errorf("restarted config still carries the raw agent frontend:\n%s", gotConf)
	}
	if !strings.Contains(gotConf, fmt.Sprintf("bind 0.0.0.0:%d", ports.LLMProxy)) {
		t.Errorf("restarted config does not bind the LLM proxy port %d:\n%s", ports.LLMProxy, gotConf)
	}
	if !strings.Contains(gotConf, "server llm 192.168.31.50:12345") {
		t.Errorf("restarted config does not front the cfg model host/port:\n%s", gotConf)
	}
	wantForwards := sandbox.ForwardHostPorts(ports, sb.Settings.Forwards)
	if len(gotLanPorts) != len(wantForwards) {
		t.Fatalf("lanPorts = %v, want the forward host ports %v", gotLanPorts, wantForwards)
	}
	for i, f := range wantForwards {
		if gotLanPorts[i] != f.Host {
			t.Fatalf("lanPorts = %v, want hosts %+v", gotLanPorts, wantForwards)
		}
		if !strings.Contains(gotConf, fmt.Sprintf("bind 0.0.0.0:%d", f.Host)) {
			t.Errorf("restarted config does not republish LAN forward host port %d", f.Host)
		}
	}
	// The file on disk is the fresh config too: the retirement replaced the
	// legacy file BEFORE the start hook ran, so even a failing start cannot
	// leave the raw frontend behind.
	onDisk, err := os.ReadFile(p.HAProxyConf)
	if err != nil {
		t.Fatalf("read haproxy.conf after retirement: %v", err)
	}
	if strings.Contains(string(onDisk), "agent_in") || strings.Contains(string(onDisk), "agent_out") ||
		strings.Contains(string(onDisk), fmt.Sprintf("bind 0.0.0.0:%d", ports.AgentWeb)) {
		t.Errorf("haproxy.conf on disk still carries the legacy frontend:\n%s", onDisk)
	}
	// The retirement is observable in the daemon log: a line naming the
	// sandbox and the action.
	found := false
	for _, l := range logged {
		if strings.Contains(l, sb.ID) && strings.Contains(l, "retiring") {
			found = true
		}
	}
	if !found {
		t.Errorf("no retirement log line naming %s: %v", sb.ID, logged)
	}
}

// TestRetireLegacyAgentFrontendsSkipsNonLegacyConfig: a sandbox with a live
// haproxy but the CURRENT config is untouched — process alive, config file
// byte-identical, no stop/start.
func TestRetireLegacyAgentFrontendsSkipsNonLegacyConfig(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	ports := retirePorts(t)
	sb := seedRetireSandbox(t, reg, "current", ports)

	p := sandbox.PathsFor(dir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	current := net.HAProxyConf(ports, "127.0.0.1", 8080, nil, false)
	if err := os.WriteFile(p.HAProxyConf, []byte(current), 0600); err != nil {
		t.Fatal(err)
	}
	pid := startFakeHAProxy(t, filepath.Join(dir, "fake"), false)
	if err := os.WriteFile(p.HAProxyPID, []byte(strconv.Itoa(pid)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	startCalls := 0
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(sandbox.Paths, sandbox.Ports, string, []int, func(string)) error {
		startCalls++
		return nil
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(migrated) != 0 {
		t.Errorf("migrated = %v, want none for a current-config sandbox", migrated)
	}
	if startCalls != 0 {
		t.Error("a restart was attempted for a current-config sandbox")
	}
	// Give a wrongful kill a moment to land, then require the process alive.
	time.Sleep(200 * time.Millisecond)
	if !procLive(pid) {
		t.Error("the live haproxy was stopped despite the current config")
	}
	onDisk, err := os.ReadFile(p.HAProxyConf)
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != current {
		t.Error("the current haproxy.conf was rewritten")
	}
}

// TestRetireLegacyAgentFrontendsSkipsStoppedVM: a sandbox with no haproxy
// pidfile (VM stopped) is untouched — its legacy conf on disk is left alone
// (nothing live to retire; the next boot overwrites it), no stop, no start,
// no error.
func TestRetireLegacyAgentFrontendsSkipsStoppedVM(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	sbA := seedRetireSandbox(t, reg, "stopped", retirePorts(t))
	pA := seedLegacyInstance(t, dir, sbA, 0)

	startCalls := 0
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(sandbox.Paths, sandbox.Ports, string, []int, func(string)) error {
		startCalls++
		return nil
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors for a stopped sandbox: %v", errs)
	}
	if len(migrated) != 0 {
		t.Errorf("migrated = %v, want none", migrated)
	}
	if startCalls != 0 {
		t.Error("a stop/start was attempted without a live legacy haproxy")
	}
	data, err := os.ReadFile(pA.HAProxyConf)
	if err != nil || !strings.Contains(string(data), "agent_in") {
		t.Errorf("stopped sandbox's legacy conf was disturbed (err %v)", err)
	}
}

// TestRetireLegacyAgentFrontendsFailsClosedOnUnreadableLiveConfig: a LIVE
// haproxy whose haproxy.conf is missing/unreadable cannot be proven
// frontend-free — it could still be publishing the raw AgentWeb port. The
// retirement must fail closed for that sandbox (one error keyed by its ID,
// so run() exits nonzero before Sync/serve) and must NOT touch the process:
// no kill, no restart.
func TestRetireLegacyAgentFrontendsFailsClosedOnUnreadableLiveConfig(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	sbB := seedRetireSandbox(t, reg, "noshape", retirePorts(t))
	pB := sandbox.PathsFor(dir, sbB.ID)
	if err := os.MkdirAll(pB.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Live fake haproxy with a pidfile but NO haproxy.conf to inspect.
	pidB := startFakeHAProxy(t, filepath.Join(dir, "fake"), false)
	if err := os.WriteFile(pB.HAProxyPID, []byte(strconv.Itoa(pidB)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	startCalls := 0
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(sandbox.Paths, sandbox.Ports, string, []int, func(string)) error {
		startCalls++
		return nil
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(migrated) != 0 {
		t.Errorf("migrated = %v, want none for an unverifiable sandbox", migrated)
	}
	if len(errs) != 1 {
		t.Fatalf("errs = %v, want exactly one error for %s", errs, sbB.ID)
	}
	if errs[sbB.ID] == nil {
		t.Fatalf("no error keyed by %s", sbB.ID)
	}
	if startCalls != 0 {
		t.Error("a restart was attempted for an unverifiable live haproxy")
	}
	// The process is left untouched (it may still hold the raw port; the
	// daemon must exit nonzero instead of serving alongside it).
	time.Sleep(100 * time.Millisecond)
	if !procLive(pidB) {
		t.Error("the live haproxy with a missing config was stopped")
	}
	if _, err := os.Stat(pB.HAProxyPID); err != nil {
		t.Errorf("the live sandbox's pidfile was disturbed: %v", err)
	}
}

// TestRetireLegacyAgentFrontendsFailsClosedWhenRestartFails: when the
// LLM-only restart fails, the legacy process stays dead, the legacy config is
// already gone, the AgentWeb port is free for the authenticated proxy, and the
// sandbox is reported as an error so the daemon exits nonzero instead of
// serving. A second pass sees no live haproxy and stays quiet — the failed
// restart is never retried into resurrecting the raw port.
func TestRetireLegacyAgentFrontendsFailsClosedWhenRestartFails(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	ports := retirePorts(t)
	sb := seedRetireSandbox(t, reg, "wedged", ports)
	pid := startFakeHAProxy(t, filepath.Join(dir, "fake"), false)
	p := seedLegacyInstance(t, dir, sb, pid)

	startCalls := 0
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(_ sandbox.Paths, ports sandbox.Ports, _ string, _ []int, _ func(string)) error {
		startCalls++
		return fmt.Errorf("ERROR: Port %d already in use", ports.LLMProxy)
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(migrated) != 0 {
		t.Errorf("migrated = %v, want none when the restart fails", migrated)
	}
	if _, ok := errs[sb.ID]; !ok || errs[sb.ID] == nil {
		t.Fatalf("errs = %v, want an error entry for %s", errs, sb.ID)
	}
	if startCalls != 1 {
		t.Fatalf("start hook called %d times, want 1", startCalls)
	}
	if !waitProcGone(t, pid) {
		t.Fatal("the legacy haproxy survived the failed restart")
	}
	if _, err := os.Stat(p.HAProxyPID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("legacy pidfile still present after the failed restart (stat error %v)", err)
	}
	// The legacy config is gone from disk even though the start failed.
	onDisk, err := os.ReadFile(p.HAProxyConf)
	if err != nil {
		t.Fatalf("read haproxy.conf after failed restart: %v", err)
	}
	if strings.Contains(string(onDisk), "agent_in") || strings.Contains(string(onDisk), "agent_out") ||
		strings.Contains(string(onDisk), fmt.Sprintf("bind 0.0.0.0:%d", ports.AgentWeb)) {
		t.Errorf("legacy frontend survived the failed restart:\n%s", onDisk)
	}
	// The raw AgentWeb port is free for the authenticated proxy.
	ln, err := stdnet.Listen("tcp", "0.0.0.0:"+strconv.Itoa(ports.AgentWeb))
	if err != nil {
		t.Fatalf("AgentWeb port %d not free after the failed restart: %v", ports.AgentWeb, err)
	}
	_ = ln.Close()

	// Second pass with a working hook: no live haproxy is left, so nothing is
	// touched and no error is reported (the daemon already failed closed).
	startCalls = 0
	startHAProxy = func(sandbox.Paths, sandbox.Ports, string, []int, func(string)) error {
		startCalls++
		return nil
	}
	migrated2, errs2 := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(errs2) != 0 || len(migrated2) != 0 || startCalls != 0 {
		t.Errorf("second pass: migrated=%v errs=%v startCalls=%d, want all empty/zero", migrated2, errs2, startCalls)
	}
}

// TestRetireLegacyAgentFrontendsCleansStalePidfile: a dead pid + legacy conf
// is cleaned up (the stale pidfile removed by the live-probe contract) with no
// stop/start and no error.
func TestRetireLegacyAgentFrontendsCleansStalePidfile(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	sb := seedRetireSandbox(t, reg, "stale", retirePorts(t))
	// A pid that cannot exist: the classic stale pidfile after a crash.
	p := seedLegacyInstance(t, dir, sb, 2147483646)

	startCalls := 0
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(sandbox.Paths, sandbox.Ports, string, []int, func(string)) error {
		startCalls++
		return nil
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors for a stale pidfile: %v", errs)
	}
	if len(migrated) != 0 {
		t.Errorf("migrated = %v, want none for a stale pidfile", migrated)
	}
	if startCalls != 0 {
		t.Error("a stop/start was attempted for a dead pid")
	}
	if _, err := os.Stat(p.HAProxyPID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale pidfile was not cleaned up (stat error %v)", err)
	}
}

// TestRetireLegacyAgentFrontendsNeverSignalsMismatchedPid: a pidfile naming a
// LIVE process that is not haproxy (here: the test process itself) is stale by
// the cmdline contract — removed, and the process is never signalled.
func TestRetireLegacyAgentFrontendsNeverSignalsMismatchedPid(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	sb := seedRetireSandbox(t, reg, "mismatch", retirePorts(t))
	p := seedLegacyInstance(t, dir, sb, os.Getpid())

	startCalls := 0
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(sandbox.Paths, sandbox.Ports, string, []int, func(string)) error {
		startCalls++
		return nil
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(errs) != 0 || len(migrated) != 0 || startCalls != 0 {
		t.Fatalf("migrated=%v errs=%v startCalls=%d, want all empty/zero", migrated, errs, startCalls)
	}
	if _, err := os.Stat(p.HAProxyPID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("mismatched pidfile was not removed (stat error %v)", err)
	}
}

// TestRetireLegacyAgentFrontendsEscalatesToSigkill: a legacy haproxy that
// ignores SIGTERM is escalated to SIGKILL after legacyTermGrace and confirmed
// dead before the LLM-only restart.
func TestRetireLegacyAgentFrontendsEscalatesToSigkill(t *testing.T) {
	dir := t.TempDir()
	reg, err := sandbox.Open(dir)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	sb := seedRetireSandbox(t, reg, "stubborn", retirePorts(t))
	pid := startFakeHAProxy(t, filepath.Join(dir, "fake"), true) // trap '' TERM
	seedLegacyInstance(t, dir, sb, pid)

	oldGrace := legacyTermGrace
	t.Cleanup(func() { legacyTermGrace = oldGrace })
	legacyTermGrace = 150 * time.Millisecond

	startCalls := 0
	oldStart := startHAProxy
	t.Cleanup(func() { startHAProxy = oldStart })
	startHAProxy = func(sandbox.Paths, sandbox.Ports, string, []int, func(string)) error {
		startCalls++
		return nil
	}

	migrated, errs := RetireLegacyAgentFrontends(reg, dir, &config.ServerConfig{}, func(string) {})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(migrated) != 1 || migrated[0] != sb.ID {
		t.Fatalf("migrated = %v, want [%s]", migrated, sb.ID)
	}
	if startCalls != 1 {
		t.Fatalf("start hook called %d times, want 1", startCalls)
	}
	if !waitProcGone(t, pid) {
		t.Fatal("the TERM-ignoring haproxy survived the SIGKILL escalation")
	}
}
