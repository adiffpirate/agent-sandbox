package vm

import (
	"errors"
	"fmt"
	"os/exec"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// WebPipeGuestPort is the fixed in-guest endpoint the web pipe is reached
// through (QEMU guestfwd maps it to the host-side per-slot listener). The
// guest agents are pinned to this port; it never moves with the slot.
const WebPipeGuestPort = 8444

// RunConfig is the host-side VM configuration collected from the instance
// settings and the server config.
type RunConfig struct {
	VMName   string
	Memory   string
	Threads  int
	Accel    string
	CPUModel string
	Restrict bool
	WebPipe  int // host-side webpipe port; 0 = no web guestfwd segment
	// Forwards are the sandbox's declared port forwards, resolved onto the
	// slot's reserved host family. The netdev forward table is frozen at
	// boot: an empty list renders the pre-forwards netdev byte-identically.
	Forwards []sandbox.ForwardPort
	// ForwardsLAN is the operator's LAN toggle: on, slirp moves the declared
	// forwards to their internal loopback ports and haproxy republishes the
	// family ports on every interface; off, slirp owns the family ports on
	// loopback. The fixed control pair never rides it.
	ForwardsLAN bool
}

// QEMUArgv builds the complete qemu command line in the exact order used by
// the bash start_qemu function, including argv[0].
func QEMUArgv(p Paths, ports sandbox.Ports, cfg RunConfig) []string {
	restrict := "off"
	if cfg.Restrict {
		restrict = "on"
	}
	netdev := fmt.Sprintf("user,id=host,restrict=%s,"+
		"hostfwd=tcp:127.0.0.1:%d-:22,"+
		"hostfwd=tcp:127.0.0.1:%d-:%d",
		restrict, ports.SSH, ports.AgentVM, ports.AgentVM)
	// Declared forwards ride between the fixed hostfwd pair and the
	// guestfwds, and the bind is ALWAYS loopback: slirp's non-loopback
	// hostfwd accepts connections but does not relay them, so LAN exposure
	// never rides it. With the toggle off slirp owns the family port; with
	// it on slirp moves to the internal port (family+1000) and haproxy
	// republishes the family port on every interface. The agent port is not
	// among them: the authenticated agent proxy (internal/agentproxy) owns
	// the AgentWeb bind. The fixed control pair never moves either way.
	for _, f := range cfg.Forwards {
		port := f.Host
		if cfg.ForwardsLAN {
			port = sandbox.ForwardInternalPort(f.Host)
		}
		netdev += fmt.Sprintf(",hostfwd=tcp:127.0.0.1:%d-:%d", port, f.Guest)
	}
	netdev += fmt.Sprintf(",guestfwd=tcp:10.0.2.100:11434-cmd:socat - TCP:127.0.0.1:%d,"+
		"guestfwd=tcp:10.0.2.100:5000-cmd:socat - TCP:127.0.0.1:%d,"+
		"guestfwd=tcp:10.0.2.100:%d-cmd:socat - TCP:127.0.0.1:%d",
		ports.LLMProxy, ports.Registry, ports.HostProxy, ports.HostProxy)
	if cfg.WebPipe != 0 {
		netdev += fmt.Sprintf(",guestfwd=tcp:10.0.2.100:%d-cmd:socat - TCP:127.0.0.1:%d",
			WebPipeGuestPort, cfg.WebPipe)
	}

	argv := []string{
		"qemu-system-x86_64",
		"-name", cfg.VMName,
		"-accel", cfg.Accel,
		"-cpu", cfg.CPUModel, "-smp", fmt.Sprint(cfg.Threads), "-m", cfg.Memory,
		"-display", "none", "-monitor", "none", "-serial", "file:" + p.QEMULog,
		"-daemonize", "-pidfile", p.QEMUPID,
	}
	argv = append(argv, PFlashArgs(p)...)
	argv = append(argv,
		"-drive", "file="+p.SessionImage+",if=virtio,format=qcow2",
		"-device", "virtio-net-pci,netdev=host",
		"-netdev", netdev,
		"-object", "memory-backend-memfd,id=mem,size="+cfg.Memory+",share=on",
		"-numa", "node,memdev=mem",
		"-chardev", "socket,id=fs0,path="+p.FSSock,
		"-device", "vhost-user-fs-pci,chardev=fs0,tag=workdir",
	)
	return argv
}

// qemuCommand is the process seam used by StartQEMU; tests replace it with a
// recorder so no virtual machine is ever booted by the suite.
var qemuCommand = func(p Paths, argv []string) error {
	if len(argv) == 0 {
		return errors.New("empty QEMU command line")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = p.Dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	code := 1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	return fmt.Errorf("ERROR: QEMU failed to start (exit %d). Console log: %s: %w (%s)", code, p.QEMULog, err, out)
}

// StartQEMU runs qemu from the instance directory, as the bash subshell does,
// so anything qemu leaves at a relative path stays out of the shared workdir.
func StartQEMU(p Paths, argv []string) error {
	return qemuCommand(p, argv)
}
