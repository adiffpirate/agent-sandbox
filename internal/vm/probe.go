// Package vm contains host-side probes for sandbox virtual machines.
package vm

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// cmdlineFragments maps a pidfile's daemon name to the string that must appear
// in /proc/<pid>/cmdline for that pidfile to be considered live.
var cmdlineFragments = map[string]string{
	"virtiofsd":  "virtiofsd",
	"haproxy":    "haproxy",
	"registry":   "registry",
	"qemu":       "qemu-system",
	"host_proxy": "host_proxy",
}

// Running reports whether pidFile belongs to a live daemon of the given name.
// A pid is live only when /proc/<pid>/cmdline contains the fragment expected
// for that daemon: a bare kill -0 is not enough. A stale pid, an unreadable
// cmdline, or a cmdline mismatch makes the pidfile stale; it is deleted and
// Running returns false.
func Running(name, pidFile string) bool {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}
	pid := strings.TrimSpace(string(data))
	if _, err := strconv.Atoi(pid); err != nil {
		_ = os.Remove(pidFile)
		return false
	}

	fragment, ok := cmdlineFragments[name]
	if !ok {
		fragment = name
	}
	cmdline, err := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
	if err != nil {
		_ = os.Remove(pidFile)
		return false
	}
	if !strings.Contains(string(cmdline), fragment) {
		_ = os.Remove(pidFile)
		return false
	}
	return true
}

// PidFiles returns the live-looking pidfiles in instanceDir, collapsing
// repeated pids the same way the bash instance_pidfiles helper does: when two
// pidfiles name the same pid, the first one wins and the rest are deleted.
func PidFiles(instanceDir string) []string {
	matches, err := filepath.Glob(filepath.Join(instanceDir, "*.pid"))
	if err != nil {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	files := make([]string, 0, len(matches))
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		// bash's `cat` failure yields an empty pid but the file is still
		// listed; mirror that instead of silently dropping the pidfile.
		data, _ := os.ReadFile(path)
		pid := strings.TrimSpace(string(data))
		if pid != "" && seen[pid] {
			_ = os.Remove(path)
			continue
		}
		seen[pid] = true
		files = append(files, path)
	}
	return files
}

// InstanceRunning reports whether any pidfile in instanceDir belongs to a
// running daemon.
func InstanceRunning(instanceDir string) bool {
	for _, pidFile := range PidFiles(instanceDir) {
		name := strings.TrimSuffix(filepath.Base(pidFile), ".pid")
		if Running(name, pidFile) {
			return true
		}
	}
	return false
}

// memInfoPath is the host memory probe's only input. Production always reads
// /proc/meminfo; the live harness can override the path at build time (via
// -ldflags -X) when it has to share this host with another VM whose memory is
// unavailable to reclaim. The override is a link-time test seam, not a
// runtime setting: nothing in the running appliance can change the budget.
var memInfoPath = "/proc/meminfo"

// MemAvailableMB returns the available host memory in MiB, read from the
// MemAvailable line of the host's meminfo file. Errors name the path actually
// read, which matters when the link-time seam points at a fixture.
func MemAvailableMB() (int, error) {
	f, err := os.Open(memInfoPath)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", memInfoPath, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 || fields[0] != "MemAvailable:" {
			continue
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse MemAvailable: %w", err)
		}
		return int(kb / 1024), nil
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("read %s: %w", memInfoPath, err)
	}
	return 0, fmt.Errorf("MemAvailable missing from %s", memInfoPath)
}
