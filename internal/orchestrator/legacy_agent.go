package orchestrator

// The self-update restarts the user unit with KillMode=process: a haproxy
// started by the OLD daemon keeps running with its OLD config — which, before
// the agent proxy took over, still published the raw unauthenticated agent
// frontend (frontend agent_in / bind 0.0.0.0:<AgentWeb>). The new daemon's
// authenticated proxy would fail to bind that port and the raw bypass would
// survive the update. RetireLegacyAgentFrontends below closes that gap at
// daemon startup, BEFORE the proxy manager syncs and BEFORE the panel serves:
// every registered sandbox whose haproxy pidfile is live AND whose
// haproxy.conf still carries the raw agent frontend gets that process stopped
// (SIGTERM -> SIGKILL) and haproxy restarted LLM-only with the CURRENT config.
// Any failure fails closed: run() must exit nonzero rather than serve with a
// possible raw legacy bypass alive.

import (
	"errors"
	stdnet "net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

var (
	// legacyTermGrace is how long retirement waits for a SIGTERM'd legacy
	// haproxy to exit before escalating to SIGKILL. A var so tests can
	// shorten it; production keeps the generous default.
	legacyTermGrace = 5 * time.Second
	// legacyKillGrace bounds the wait after the SIGKILL escalation.
	legacyKillGrace = 5 * time.Second
	// legacyPollInterval is the /proc liveness poll cadence.
	legacyPollInterval = 50 * time.Millisecond
	// legacyPortReleaseGap bounds the wait for the dead legacy process's
	// ports to stop accepting connections before the restart. A port still
	// held after the bound is not an error here: StartHAProxy's portInUse
	// reports the holder honestly as a restart failure.
	legacyPortReleaseGap = 2 * time.Second
)

// RetireLegacyAgentFrontends inspects every registered sandbox whose haproxy
// pidfile is live. If its haproxy.conf still contains the raw agent frontend
// (agent_in / agent_out / a bind on the AgentWeb port), it stops that haproxy
// (SIGTERM -> wait -> SIGKILL, confirmed gone via /proc) and restarts haproxy
// LLM-only with the current config — the same haproxyConfigFor the boot path
// uses, so the two can never drift. A live haproxy whose config cannot be read
// is also an error: it cannot be proven frontend-free, so the daemon must not
// serve alongside a possible raw bypass. Returns the IDs migrated and a map of
// per-sandbox errors. A stopped legacy process is never restarted with its
// old config; errors must make daemon startup fail closed (nonzero exit)
// rather than serve with a raw legacy bypass alive.
func RetireLegacyAgentFrontends(reg *sandbox.Registry, stateDir string, cfg *config.ServerConfig, logf func(string)) (migrated []string, errs map[string]error) {
	emit := func(line string) {
		if logf != nil {
			logf(line)
		}
	}
	errs = make(map[string]error)
	for _, sb := range reg.List() {
		p := sandbox.PathsFor(stateDir, sb.ID)
		// Only a LIVE haproxy pidfile is touched. Running deletes stale and
		// mismatched pidfiles and reports false, so a stopped sandbox — or a
		// pidfile whose pid belongs to something else — is never disturbed
		// and never signalled.
		if !vm.Running("haproxy", p.HAProxyPID) {
			continue
		}
		conf, readErr := os.ReadFile(p.HAProxyConf)
		if readErr != nil {
			// A LIVE haproxy whose config cannot be read cannot be proven
			// frontend-free — it could still be publishing the raw AgentWeb
			// port. Fail closed for this sandbox (run() then exits nonzero
			// before Sync/serve) instead of serving alongside a possible raw
			// bypass; the process itself is left untouched.
			errs[sb.ID] = errors.New("live haproxy config could not be read; the sandbox may still publish the raw agent port, so it must be stopped and inspected: " + readErr.Error())
			continue
		}
		if !legacyAgentFrontend(string(conf), sb.Ports) {
			continue // current LLM-only config: untouched
		}
		emit("retiring legacy haproxy agent frontend for sandbox " + sb.ID)
		if err := retireOneLegacyHAProxy(sb, p, cfg, emit); err != nil {
			errs[sb.ID] = err
			continue
		}
		migrated = append(migrated, sb.ID)
		emit("retired legacy haproxy agent frontend for sandbox " + sb.ID + " (restarted LLM-only)")
	}
	return migrated, errs
}

// retireOneLegacyHAProxy stops one live legacy haproxy and restarts it
// LLM-only. The process is confirmed dead before anything else happens; the
// fresh config is on disk BEFORE the start hook runs, so even a failing start
// leaves no raw frontend behind (the legacy process stays dead and the AgentWeb
// port stays free for the authenticated proxy).
func retireOneLegacyHAProxy(sb *sandbox.Sandbox, p sandbox.Paths, cfg *config.ServerConfig, emit func(string)) error {
	pid, err := readPidFile(p.HAProxyPID)
	if err != nil {
		return err
	}
	if err := stopLegacyProcess(pid); err != nil {
		return err
	}
	// The old process is confirmed dead: its pidfile is stale now.
	_ = os.Remove(p.HAProxyPID)

	conf, lanPorts := haproxyConfigFor(sb, sb.Ports, cfg)
	// Bounded wait for the dead process's ports to stop accepting, so the
	// restart never races the dying process.
	waitPortsReleased(append([]int{sb.Ports.AgentWeb, sb.Ports.LLMProxy}, lanPorts...))
	// Guarantee the old config never remains: overwrite it with the fresh
	// LLM-only config BEFORE the start hook, even if that hook then fails.
	if err := os.WriteFile(p.HAProxyConf, []byte(conf), 0600); err != nil {
		return errors.New("write fresh haproxy config: " + err.Error())
	}
	if err := startHAProxy(p, sb.Ports, conf, lanPorts, emit); err != nil {
		return err
	}
	return nil
}

// legacyAgentFrontend reports whether a haproxy config still publishes the RAW
// agent frontend the pre-proxy template carried: a frontend named agent_in, a
// backend named agent_out, or a bind on the sandbox's AgentWeb port. The
// current LLM-only config mentions the agent port only in a comment (never
// agent_in/agent_out and never an AgentWeb bind), so it never matches.
func legacyAgentFrontend(conf string, ports sandbox.Ports) bool {
	agentWebBind := "0.0.0.0:" + strconv.Itoa(ports.AgentWeb)
	for _, line := range strings.Split(conf, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "frontend":
			if fields[1] == "agent_in" {
				return true
			}
		case "backend":
			if fields[1] == "agent_out" {
				return true
			}
		case "bind":
			for _, f := range fields[1:] {
				if f == agentWebBind {
					return true
				}
			}
		}
	}
	return false
}

// readPidFile reads a valid pid out of a pidfile.
func readPidFile(pidFile string) (int, error) {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, errors.New("read haproxy pidfile: " + err.Error())
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, errors.New("haproxy pidfile holds no valid pid")
	}
	return pid, nil
}

// stopLegacyProcess stops the legacy haproxy by pid: SIGTERM, a bounded wait
// for the process to actually disappear, SIGKILL after legacyTermGrace, then
// another bounded wait. Liveness is read from /proc/<pid>/cmdline — never a
// bare kill(pid, 0) — and a zombie (empty cmdline) or a pid reused by a
// process that is no longer haproxy reads as gone, so a reused pid is never
// signalled. It never returns nil while the process could still hold
// AgentWeb; a process that survives SIGKILL is an error, and the caller must
// then fail closed instead of restarting anything.
func stopLegacyProcess(pid int) error {
	cmdlinePath := filepath.Join("/proc", strconv.Itoa(pid), "cmdline")
	alive := func() bool {
		data, err := os.ReadFile(cmdlinePath)
		if err != nil || len(data) == 0 {
			return false // gone, or a zombie whose cmdline is already empty
		}
		return strings.Contains(string(data), "haproxy")
	}
	// Re-check identity right before signalling: the pidfile was verified
	// live moments ago, but a pid that exited (or was reused) in between must
	// never be signalled.
	if !alive() {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return errors.New("SIGTERM legacy haproxy pid " + strconv.Itoa(pid) + ": " + err.Error())
	}
	if waitForExit(alive, legacyTermGrace) {
		return nil
	}
	// Still alive after the grace: escalate — after one more identity check.
	if !alive() {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return errors.New("SIGKILL legacy haproxy pid " + strconv.Itoa(pid) + ": " + err.Error())
	}
	if !waitForExit(alive, legacyKillGrace) {
		return errors.New("legacy haproxy pid " + strconv.Itoa(pid) + " survived SIGKILL")
	}
	return nil
}

// waitForExit polls alive until it reports false (the process is gone) or the
// grace period passes. It returns whether the process exited in time.
func waitForExit(alive func() bool, grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	for {
		if !alive() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(legacyPollInterval)
	}
}

// waitPortsReleased polls the ports a dead legacy process held until they stop
// accepting connections, bounded by legacyPortReleaseGap. A port still held
// after the bound is left to StartHAProxy's portInUse to report honestly.
func waitPortsReleased(ports []int) {
	deadline := time.Now().Add(legacyPortReleaseGap)
	for {
		held := false
		for _, port := range ports {
			conn, err := stdnet.DialTimeout("tcp", stdnet.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 100*time.Millisecond)
			if err == nil {
				_ = conn.Close()
				held = true
			}
		}
		if !held || !time.Now().Before(deadline) {
			return
		}
		time.Sleep(legacyPollInterval)
	}
}
