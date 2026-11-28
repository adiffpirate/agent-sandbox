package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// writePidfile writes pid (with a trailing newline, like the bash `echo >`)
// into path.
func writePidfile(t *testing.T, path string, pid int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0600); err != nil {
		t.Fatalf("write pidfile %q: %v", path, err)
	}
}

// startNamedSleeper runs a shell script whose file name contains name. The
// kernel puts the script path in the process cmdline, so /proc/<pid>/cmdline
// contains the fragment a real daemon would have. The whole process group is
// killed at the end of the test.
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
	// cmd.Start can return before the interpreter finishes exec; /proc cmdline
	// is empty during that window. Wait until it actually has content.
	for i := 0; i < 200; i++ {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cmdline")
		if err == nil && len(data) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cmd.Process.Pid
}

// TestMemAvailableMBUsesMemInfoPath pins the link-time probe seam used by the
// live harness: a daemon built with -X ...vm.memInfoPath=<file> must read that
// file instead of the host's /proc/meminfo.
func TestMemAvailableMBUsesMemInfoPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meminfo")
	data := "MemTotal:        8000000 kB\nMemFree:         2000000 kB\nMemAvailable:    6000123 kB\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	old := memInfoPath
	t.Cleanup(func() { memInfoPath = old })
	memInfoPath = path

	got, err := MemAvailableMB()
	if err != nil {
		t.Fatalf("MemAvailableMB: %v", err)
	}
	if got != 5859 { // 6000123 / 1024, matching production's integer conversion
		t.Fatalf("MemAvailableMB = %d, want 5859", got)
	}

	// With the seam overridden, the error text must name the file actually
	// read, not the hardcoded /proc/meminfo.
	missing := filepath.Join(t.TempDir(), "meminfo-missing")
	memInfoPath = missing
	if _, err := MemAvailableMB(); err == nil || !strings.Contains(err.Error(), "read "+missing) {
		t.Errorf("error for seam path %s = %v, want it to name the path", missing, err)
	}
}

func TestRunningFalseForStalePidfile(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "qemu.pid")
	writePidfile(t, pidFile, 2147483646)

	if Running("qemu", pidFile) {
		t.Fatal("Running returned true for a pid that cannot exist")
	}
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale pidfile still present (stat error %v)", err)
	}
}

func TestRunningValidatesCmdline(t *testing.T) {
	dir := t.TempDir()

	// A genuinely live process whose cmdline contains "haproxy".
	livePID := startNamedSleeper(t, dir, "haproxy")
	good := filepath.Join(dir, "haproxy.pid")
	writePidfile(t, good, livePID)
	if !Running("haproxy", good) {
		t.Fatalf("Running returned false for live haproxy pid %d", livePID)
	}
	if _, err := os.Stat(good); err != nil {
		t.Fatalf("live pidfile was deleted: %v", err)
	}

	// This test process is alive, but its cmdline contains no "qemu-system".
	bad := filepath.Join(dir, "qemu.pid")
	writePidfile(t, bad, os.Getpid())
	if Running("qemu", bad) {
		t.Fatal("Running returned true for a live pid with the wrong cmdline")
	}
	if _, err := os.Stat(bad); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mismatched pidfile still present (stat error %v)", err)
	}
}

func TestInstanceRunningFalseOnEmptyDir(t *testing.T) {
	if InstanceRunning(t.TempDir()) {
		t.Fatal("InstanceRunning returned true for a directory with no pidfiles")
	}
}

func TestPidFilesDedupesRepeatedPids(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "qemu.pid")
	second := filepath.Join(dir, "haproxy.pid")
	third := filepath.Join(dir, "registry.pid")
	writePidfile(t, first, 1111111)
	writePidfile(t, second, 1111111)
	writePidfile(t, third, 2222222)

	files := PidFiles(dir)
	if len(files) != 2 {
		t.Fatalf("PidFiles returned %d files (%v), want 2", len(files), files)
	}
	found := make(map[string]bool, len(files))
	for _, f := range files {
		found[filepath.Base(f)] = true
	}
	// The bash glob is lexically ordered, so haproxy.pid (the first file for
	// this pid) wins and qemu.pid is the one removed.
	if !found["haproxy.pid"] || !found["registry.pid"] {
		t.Fatalf("PidFiles kept the wrong files: %v", files)
	}
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("duplicate pidfile was not deleted (stat error %v)", err)
	}
}
