package vm

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/build"
)

// startDaemon launches a host daemon with its output redirected to logPath and
// records its pid in pidFile, mirroring the bash `nohup ... >log 2>&1 & echo $!`.
func startDaemon(bin, logPath, pidFile string, args ...string) error {
	if logPath != "" {
		if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
			return fmt.Errorf("create log directory for %s: %w", bin, err)
		}
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("open log %s: %w", logPath, err)
	}
	defer log.Close()

	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", bin, err)
	}
	if pidFile != "" {
		if err := os.MkdirAll(filepath.Dir(pidFile), 0700); err != nil {
			return fmt.Errorf("create pidfile directory for %s: %w", bin, err)
		}
		data := []byte(strconv.Itoa(cmd.Process.Pid) + "\n")
		if err := os.WriteFile(pidFile, data, 0600); err != nil {
			return fmt.Errorf("write pidfile %s: %w", pidFile, err)
		}
	}
	return nil
}

// virtiofsdStart is a seam so tests can substitute a fake daemon without
// booting a real virtiofs server.
var virtiofsdStart = startDaemon

// findVirtiofsd is a seam for tests on hosts without virtiofsd installed.
var findVirtiofsd = FindVirtiofsd

// virtiofsdPoll is the socket wait interval; 50 polls of 100 ms match the
// bash start_virtiofsd timeout of five seconds.
var (
	virtiofsdPoll    = 100 * time.Millisecond
	virtiofsdTimeout = 5 * time.Second
)

// FindVirtiofsd delegates to the build package's single host-tool lookup.
func FindVirtiofsd() (string, bool) {
	path, err := build.FindVirtiofsd()
	return path, err == nil
}

// StartVirtiofsd exports the workdir to the guest over a vhost-user-fs socket.
// The uid/gid maps pin the guest's agent user (1001/1002) to the host user
// running this process, so shared files land with predictable ownership.
func StartVirtiofsd(p Paths, sharedDir string, ro bool, uid, gid int) error {
	if Running("virtiofsd", p.VirtiofsdPID) {
		return nil
	}
	if err := os.Remove(p.FSSock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale virtiofsd socket %s: %w", p.FSSock, err)
	}

	bin, ok := findVirtiofsd()
	if !ok {
		return errors.New("virtiofsd not found: install virtiofsd (or use the system package path)")
	}
	args := []string{
		"--socket-path=" + p.FSSock,
		"--shared-dir=" + sharedDir,
		"--sandbox", "namespace",
		fmt.Sprintf("--uid-map=:%d:%d:1:", uid, os.Getuid()),
		fmt.Sprintf("--gid-map=:%d:%d:1:", gid, os.Getgid()),
	}
	if ro {
		args = append(args, "--readonly")
	}
	if err := virtiofsdStart(bin, p.VirtiofsdLog, p.VirtiofsdPID, args...); err != nil {
		return err
	}

	deadline := time.Now().Add(virtiofsdTimeout)
	for {
		info, err := os.Stat(p.FSSock)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("ERROR: Timeout waiting for virtiofsd socket. See %s", p.VirtiofsdLog)
		}
		time.Sleep(virtiofsdPoll)
	}
}
