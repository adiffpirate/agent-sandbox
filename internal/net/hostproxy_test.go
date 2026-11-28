package net

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
