// Package orchestrator assembles the host-side run and stop pipelines.
package orchestrator

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/net"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// Paths is the host-side file layout of one instance.
type Paths = sandbox.Paths

// PathsFor resolves the host-side layout of an instance under stateDir.
func PathsFor(stateDir, id string) Paths { return sandbox.PathsFor(stateDir, id) }

// ErrAlreadyRunning is returned when the instance's qemu pidfile belongs to a
// live qemu process; running two VMs on the same ports would be unsafe.
var ErrAlreadyRunning = errors.New("VM is already running")

// RunState carries the dependencies of one `run`. The two hooks are supplied
// by the agent/network tasks; a nil hook is skipped.
type RunState struct {
	Paths       sandbox.Paths
	Ports       sandbox.Ports
	Env         *sandbox.Env
	Cfg         *config.ServerConfig
	Guest       guest.Runner
	GoldenImage string
	Logf        func(string)
	Network     func(r guest.Runner) error
	StartAgent  func(r guest.Runner, ports sandbox.Ports, e *sandbox.Env) error
}

// Pipeline seams. Production uses the real helpers; tests substitute recorders
// so no daemon, VM or SSH connection is needed.
var (
	ensureOverlay  = vm.EnsureOverlay
	ensureUEFI     = vm.EnsureUEFICopies
	startVirtiofsd = vm.StartVirtiofsd
	startHAProxy   = net.StartHAProxy
	startRegistry  = net.StartRegistry
	startQEMU      = vm.StartQEMU
	waitSSH        = guest.WaitSSH
	mountWorkdir   = guest.MountWorkdir
	configureVMEnv = guest.ConfigureVMEnv
	stopSleep      = time.Sleep
)

const (
	guestUID = 1001
	guestGID = 1002
)

// Run brings one sandbox from a golden image to a running agent. Once the
// first daemon is spawned, any failure stops everything again: a partial start
// would leave ports held by orphaned helpers.
func Run(sb *sandbox.Sandbox, st RunState) error {
	emit := func(line string) {
		if st.Logf != nil {
			st.Logf(line)
		}
	}
	if st.GoldenImage == "" {
		return errors.New("Build the system image first.")
	}
	if _, err := os.Stat(st.GoldenImage); err != nil {
		return errors.New("Build the system image first.")
	}

	env := st.Env
	if env == nil {
		var err error
		env, err = sandbox.LoadEnv(st.Paths.EnvFile)
		if err != nil {
			return err
		}
	}
	if vm.Running("qemu", st.Paths.QEMUPID) {
		return ErrAlreadyRunning
	}

	p, ports := st.Paths, st.Ports
	stateDir := filepath.Dir(filepath.Dir(p.Dir))
	ro := sb.Settings.WorkdirRO
	restrict := sb.Settings.NetworkMode != "all"

	if err := ensureOverlay(st.GoldenImage, p.SessionImage); err != nil {
		return err
	}
	if err := ensureUEFI(stateDir, p, st.Logf); err != nil {
		return err
	}

	// From here on a failure must unwind every daemon already started.
	spawned := false
	fail := func(err error) error {
		if spawned {
			StopAll(p, st.Logf)
		}
		return err
	}
	spawned = true
	if err := startVirtiofsd(p, sb.Folder, ro, guestUID, guestGID); err != nil {
		return fail(err)
	}
	guest.SetVirtiofsdLog(p.VirtiofsdLog)
	if err := startHAProxy(p, ports, net.HAProxyConf(ports, llmHost(st.Cfg), llmPort(st.Cfg)), st.Logf); err != nil {
		return fail(err)
	}
	if err := startRegistry(p, ports, st.Logf); err != nil {
		return fail(err)
	}

	// Network's single composed hook starts the host proxy for `sites` mode
	// and installs (or tears down) the in-VM firewall after SSH is up.
	if err := startQEMU(p, vm.QEMUArgv(p, ports, qemuConfig(sb, st.Cfg, restrict))); err != nil {
		return fail(err)
	}
	if st.Guest == nil {
		return fail(errors.New("no guest runner configured"))
	}
	if err := waitSSH(st.Guest, st.Logf); err != nil {
		return fail(err)
	}
	// Disabling the other agent's autostart is the first step of StartAgent
	// (guest.DisableIdle + guest.EnsureAgentDown, Tasks 9 and 11).
	if err := mountWorkdir(st.Guest, ro); err != nil {
		return fail(err)
	}
	if err := configureVMEnv(st.Guest, onOff(restrict)); err != nil {
		return fail(err)
	}
	if st.Network != nil {
		if err := st.Network(st.Guest); err != nil {
			return fail(err)
		}
	} else {
		emit("No network policy hook configured; skipping firewall setup")
	}
	if st.StartAgent != nil {
		if err := st.StartAgent(st.Guest, ports, env); err != nil {
			return fail(err)
		}
	}
	return nil
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func llmHost(cfg *config.ServerConfig) string {
	if cfg != nil && cfg.ModelHost != "" {
		return cfg.ModelHost
	}
	return "127.0.0.1"
}

func llmPort(cfg *config.ServerConfig) int {
	if cfg != nil && cfg.ModelPort > 0 {
		return cfg.ModelPort
	}
	return 8080
}

func qemuConfig(sb *sandbox.Sandbox, cfg *config.ServerConfig, restrict bool) vm.RunConfig {
	name := "agent-sandbox"
	if sb != nil && sb.ID != "" {
		name += "-" + sb.ID
	}
	memory := "4G"
	threads := runtime.NumCPU() * 80 / 100
	if threads < 4 {
		threads = 4
	}
	if sb != nil && sb.Settings.Memory != "" {
		memory = sb.Settings.Memory
	}
	accel := "kvm"
	cpu := "host"
	if cfg != nil && cfg.Accel != "" {
		accel = cfg.Accel
	}
	if accel != "kvm" {
		cpu = "max"
	}
	return vm.RunConfig{
		VMName: name, Memory: memory, Threads: threads,
		Accel: accel, CPUModel: cpu, Restrict: restrict,
	}
}

// StopAll tears down every host daemon in bash stop_daemons order: host proxy
// first, then all pidfiles, and finally the virtiofs socket.
func StopAll(p Paths, logf func(string)) {
	emit := func(line string) {
		if logf != nil {
			logf(line)
		}
	}
	if _, err := os.Stat(p.HostProxyPID); err == nil {
		emit("Stopping host_proxy...")
		killPidFile(p.HostProxyPID)
		_ = os.Remove(p.HostProxyPID)
	}
	for _, pidFile := range vm.PidFiles(p.Dir) {
		name := strings.TrimSuffix(filepath.Base(pidFile), ".pid")
		emit("Stopping " + name + "...")
		killPidFile(pidFile)
		_ = os.Remove(pidFile)
		stopSleep(time.Second)
	}
	_ = os.Remove(p.FSSock)
}

func killPidFile(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
}
