// Package orchestrator assembles the host-side run and stop pipelines.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/hostdocker"
	"github.com/adiffpirate/agent-sandbox/internal/net"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
	"github.com/adiffpirate/agent-sandbox/internal/webpipe"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// Paths is the host-side file layout of one instance.
type Paths = sandbox.Paths

// PathsFor resolves the host-side layout of an instance under stateDir.
func PathsFor(stateDir, id string) Paths { return sandbox.PathsFor(stateDir, id) }

// ErrAlreadyRunning is returned when the instance's qemu pidfile belongs to a
// live qemu process; running two VMs on the same ports would be unsafe.
var ErrAlreadyRunning = errors.New("VM is already running")

// WebServices is the boot/stop slice of the host-global web container
// manager (webservices.Manager). Ruling R8: exactly ONE instance exists per
// daemon — constructed at daemon startup from the server config plus the
// daemon state dir, and threaded here via RunState, never re-built per
// sandbox boot. The interface exists so unit tests can stand in for it
// without docker.
type WebServices interface {
	Ensure(ctx context.Context) error
	Stop(ctx context.Context) error
	Ports() webservices.Ports
}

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
	// WebServices is the daemon-wide web container manager (see above); nil
	// means "this server cannot run the web pipe", and a web-on boot then
	// fails closed instead of booting a VM with a dangling 8444 forward.
	WebServices WebServices
}

// Pipeline seams. Production uses the real helpers; tests substitute recorders
// so no daemon, VM or SSH connection is needed. syncAddons/syncToRegistry let
// add-on tests observe the docker sync without ever exec-ing the CLI.
var (
	ensureOverlay  = vm.EnsureOverlay
	ensureUEFI     = vm.EnsureUEFICopies
	startVirtiofsd = vm.StartVirtiofsd
	startHAProxy   = net.StartHAProxy
	startRegistry  = net.StartRegistry
	startQEMU      = vm.StartQEMU
	startWebPipe   = webpipe.Start
	stopWebPipe    = webpipe.StopPort
	waitSSH        = guest.WaitSSH
	mountWorkdir   = guest.MountWorkdir
	configureVMEnv = guest.ConfigureVMEnv
	stopSleep      = time.Sleep
	syncAddons     = SyncAddonsForBoot
	syncToRegistry = hostdocker.SyncToRegistry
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
	// The server page's key arm (POST /api/server/model) is the canonical
	// home of the model credential: haproxy fronts cfg.ModelHost:ModelPort,
	// so the agent config must speak with the same key the endpoint expects.
	// The per-sandbox env file is created before any key exists and no route
	// copies the armed key into it, so the boot installs it here (in memory
	// only — a server-side key rotation then reaches every next boot with no
	// per-sandbox rewrite). A blank arm leaves an env-file key alone
	// (bash-era files carry their own).
	if st.Cfg != nil && st.Cfg.ModelKey != "" {
		env.LLMAPIKey = st.Cfg.ModelKey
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
			StopAll(p, ports, st.Logf)
		}
		return err
	}
	spawned = true
	if err := startVirtiofsd(p, sb.Folder, ro, guestUID, guestGID); err != nil {
		return fail(err)
	}
	guest.SetVirtiofsdLog(p.VirtiofsdLog)
	// The haproxy config and the LAN forward ports come from the shared
	// haproxyConfigFor helper, so boot and the startup legacy retirement can
	// never drift into publishing different configs for the same sandbox.
	conf, lanPorts := haproxyConfigFor(sb, ports, st.Cfg)
	if err := startHAProxy(p, ports, conf, lanPorts, st.Logf); err != nil {
		return fail(err)
	}
	if err := startRegistry(p, ports, st.Logf); err != nil {
		return fail(err)
	}

	// The web add-on (spec §6): the host containers must be live BEFORE the
	// VM boots (the guest agents reach the pipe through the 8444 guestfwd),
	// and the per-slot listener must own its port before qemu's guestfwd
	// points at it. Both failures unwind through fail() like any other —
	// fail-closed, the docker-absent sentence reaching the job verbatim.
	// The in-flight counter brackets the whole rest of Run (the pidfile only
	// appears at startQEMU): a concurrent stop's container reap must not fire
	// while a web boot is mid-flight (see WebBootInFlight).
	if sb.Settings.Addons["web"].Enabled {
		webBootsInFlight.Add(1)
		defer webBootsInFlight.Add(-1)
		if err := ensureWebBoot(sb, st, p, ports, emit); err != nil {
			return fail(err)
		}
	}

	// Network's single composed hook starts the host proxy for `sites` mode
	// and installs (or tears down) the in-VM firewall after SSH is up.
	if err := startQEMU(p, vm.QEMUArgv(p, ports, qemuConfig(sb, st.Cfg, restrict, ports))); err != nil {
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
	// Docker add-on images are staged into the sandbox's local registry after
	// the network and guest env are composed but before the agent starts:
	// the agent's first `docker` call must find them, and a sync failure
	// unwinds through fail() (StopAll) like any other late failure. The gate
	// is deliberate: a nil StartAgent marks the agentless temp boots of
	// backup/restore/golden-rebuild, which must never pay for — or fail on —
	// add-on sync while holding bootMu.
	if st.StartAgent != nil {
		if err := syncAddons(sb, ports, st.Logf); err != nil {
			return fail(err)
		}
		if err := st.StartAgent(st.Guest, ports, env); err != nil {
			return fail(err)
		}
	}
	return nil
}

// webEnsureTimeout bounds one boot's container convergence. The first web-on
// boot pulls ~400 MB (the digest-pinned SearXNG image), and bootMu already
// serializes boots, so the budget is generous — a wedged pull unbounded would
// hold every later boot too. It is a var so hang tests can shrink it.
var webEnsureTimeout = 10 * time.Minute

// webBootsInFlight counts web-enabled Runs from just before their Ensure
// until the Run returns (success or fail-unwind; the defer covers both). It
// closes the reap-vs-boot race: between Ensure and startQEMU the booting
// sandbox is registered but has no qemu pidfile, so a concurrent stop's
// last-web-box probe would read "no running web box" and Manager.Stop would
// kill the containers the boot just converged. stopWebIfIdle skips its reap
// while this is nonzero — skipping is safe because the boot itself Ensures
// and that sandbox's own future stop reaps.
var webBootsInFlight atomic.Int32

// WebBootInFlight reports whether a web-enabled boot is inside that window.
func WebBootInFlight() bool { return webBootsInFlight.Load() > 0 }

// ensureWebBoot converges the host web containers (Manager.Ensure, logged
// "Ensuring web services..." first) and then starts this slot's webpipe
// listener. The upstream URLs are built from the Manager's ports so the pipe
// always faces the ports the containers are published on. Errors return
// verbatim for the fail() unwind.
func ensureWebBoot(sb *sandbox.Sandbox, st RunState, p sandbox.Paths, ports sandbox.Ports, emit func(string)) error {
	if st.WebServices == nil {
		return errors.New("the web add-on is on, but this server has no web services manager to run the containers")
	}
	emit("Ensuring web services...")
	ctx, cancel := context.WithTimeout(context.Background(), webEnsureTimeout)
	defer cancel()
	if err := st.WebServices.Ensure(ctx); err != nil {
		return err
	}
	svc := st.WebServices.Ports()
	return startWebPipe(p, ports, webPipeConfig(sb, svc, st.Logf), st.Logf)
}

// SyncAddonsForBoot stages the Docker add-on's selected images into the
// sandbox's local OCI registry (the hostdocker.SyncToRegistry pair of tag+
// push calls). It is a no-op unless the add-on is enabled with images
// selected; images already tagged for a loopback registry are skipped —
// they are mirrors left by an earlier sync (the bash sync_docker grep of
// 127.0.0.1). Images sync one at a time, each bounded by addonSyncTimeout,
// and a docker CLI complaint about a missing image gains the honest hint
// that the image must be pulled on this server first.
func SyncAddonsForBoot(sb *sandbox.Sandbox, ports sandbox.Ports, logf func(string)) error {
	if sb == nil {
		return nil
	}
	addon, ok := sb.Settings.Addons["docker"]
	if !ok || !addon.Enabled || len(addon.Images) == 0 {
		return nil
	}
	for _, image := range addon.Images {
		if strings.HasPrefix(image, "127.0.0.1:") || strings.HasPrefix(image, "127.0.0.1/") {
			continue
		}
		if logf != nil {
			logf("Syncing docker image " + image)
		}
		if err := syncToRegistryBounded(image, ports.Registry, logf); err != nil {
			msg := strings.ToLower(err.Error())
			if strings.Contains(msg, "no such image") || strings.Contains(msg, "not found") {
				return fmt.Errorf("image %s is not on this server — pull it on This server first: %w", image, err)
			}
			return fmt.Errorf("docker add-on sync of %s: %w", image, err)
		}
	}
	return nil
}

// addonSyncTimeout bounds one image's tag+push pair. bootMu serializes every
// boot of the appliance, and a wedged dockerd can make `docker push` never
// return: an unbounded sync would hold bootMu forever and wedge every later
// boot too. 5 minutes is generous for the local push this pair is. It is a
// var so hang tests can shrink it.
var addonSyncTimeout = 5 * time.Minute

// syncToRegistryBounded runs one image sync under a deadline. The real seam
// kills the docker CLI when ctx expires, but a process stuck in a syscall —
// or a seam that ignores cancellation outright — can still never return, so
// the select does not trust the seam to honour ctx: it bounds the wait
// itself. The stranded goroutine unblocks as soon as the docker CLI exits.
func syncToRegistryBounded(image string, registryPort int, logf func(string)) error {
	ctx, cancel := context.WithTimeout(context.Background(), addonSyncTimeout)
	defer cancel()
	// Read the seam value before spawning: a sync stranded past the deadline
	// must never touch the seam variable again after this point.
	seam := syncToRegistry
	done := make(chan error, 1)
	go func() { done <- seam(ctx, image, registryPort, logf) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("docker image sync timed out for %s after %s", image, addonSyncTimeout)
	}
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

// haproxyConfigFor renders one sandbox's haproxy config and the LAN forward
// host ports it republishes. Run (boot) and RetireLegacyAgentFrontends
// (startup retirement) both go through this, so the restarted LLM-only config
// can never drift from the config boot would install (task 1.9).
func haproxyConfigFor(sb *sandbox.Sandbox, ports sandbox.Ports, cfg *config.ServerConfig) (conf string, lanPorts []int) {
	// LAN forwards (amendment 5): with the toggle on, haproxy republishes
	// the family ports on every interface while slirp stays loopback-only on
	// the internal ports; the portInUse guards in StartHAProxy cover them.
	forwardsLAN := sb != nil && sb.Settings.ForwardsLAN
	var lanForwards []sandbox.ForwardPort
	if forwardsLAN {
		lanForwards = sandbox.ForwardHostPorts(ports, sb.Settings.Forwards)
	}
	for _, f := range lanForwards {
		lanPorts = append(lanPorts, f.Host)
	}
	return net.HAProxyConf(ports, llmHost(cfg), llmPort(cfg), lanForwards, forwardsLAN), lanPorts
}

func qemuConfig(sb *sandbox.Sandbox, cfg *config.ServerConfig, restrict bool, ports sandbox.Ports) vm.RunConfig {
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
	// The web add-on's 8444 guestfwd is conditional: off means the netdev is
	// byte-identical to the pre-web fixture (pinned by TestQEMUArgvFixture).
	webPipe := 0
	if sb != nil && sb.Settings.Addons["web"].Enabled {
		webPipe = ports.WebPipe
	}
	// Declared port forwards resolve through the slot's reserved family
	// (sandbox.Settings.Forwards); a nil sandbox carries none.
	var forwards []sandbox.ForwardPort
	forwardsLAN := false
	if sb != nil {
		forwards = sandbox.ForwardHostPorts(ports, sb.Settings.Forwards)
		forwardsLAN = sb.Settings.ForwardsLAN
	}
	return vm.RunConfig{
		VMName: name, Memory: memory, Threads: threads,
		Accel: accel, CPUModel: cpu, Restrict: restrict, WebPipe: webPipe,
		Forwards:    forwards,
		ForwardsLAN: forwardsLAN,
	}
}

// StopAll tears down every host daemon in bash stop_daemons order: the web
// pipe listener first (it can only be reached while its VM's 8444 guestfwd
// lives), then the host proxy, then all pidfiles, and finally the virtiofs
// socket. The webpipe stop is unconditional on the add-on: StopPort answers
// false when the slot has no listener, and no log line claims a stop that
// never happened.
func StopAll(p Paths, ports sandbox.Ports, logf func(string)) {
	emit := func(line string) {
		if logf != nil {
			logf(line)
		}
	}
	if stopWebPipe(ports.WebPipe) {
		emit("Stopping web pipe...")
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
