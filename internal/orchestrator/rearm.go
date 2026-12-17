package orchestrator

// The web pipe is the ONE per-slot listener that lives inside the daemon
// process: qemu, virtiofsd, haproxy (the model bridge) and the host proxy are
// separate processes with tracked pids and survive a daemon restart, but the
// pipe's listener dies with it — and the running VM's QEMU guestfwd segment
// keeps pointing at the dead host port, so the guest helper answers "the web
// pipe is unreachable" for a box the panel still shows as running. That is
// most likely on the self-update path, which swaps the binary and restarts
// the user unit while the boxes keep running. RearmWebPipes below closes the
// gap at daemon startup.

import (
	"fmt"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/webpipe"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// webPipeConfig builds the pipe's upstream URLs and admission settings from
// the daemon-wide container ports and the sandbox's stored settings. The boot
// chain and the startup re-arm both go through this, so the two can never
// drift into serving different admission rules for the same box.
func webPipeConfig(sb *sandbox.Sandbox, svc webservices.Ports, logf func(string)) webpipe.Config {
	return webpipe.Config{
		SearxngURL:  fmt.Sprintf("http://127.0.0.1:%d", svc.Searxng),
		TorProxyURL: fmt.Sprintf("socks5h://127.0.0.1:%d", svc.Tor),
		ReaderURL:   fmt.Sprintf("http://127.0.0.1:%d", svc.Reader),
		Mode:        sb.Settings.NetworkMode,
		Domains:     sb.Settings.Domains,
		Logf:        logf,
	}
}

// RearmWebPipes re-arms the in-process pipe listener for every registered
// sandbox whose VM is still running with the web add-on on. It runs once at
// daemon startup, before the panel serves. Fail-soft by design: a box whose
// port is already taken is logged verbatim and skipped — the panel must never
// die on re-arm. Containers are NOT re-Ensured here: they are separate
// processes (docker) that survive the daemon's restart, and a box whose VM is
// down is skipped because its next boot Ensures and starts the pipe anyway.
// Returns the number of pipes re-armed.
func RearmWebPipes(reg *sandbox.Registry, stateDir string, svc webservices.Ports, logf func(string)) int {
	armed := 0
	for _, sb := range reg.List() {
		addon, ok := sb.Settings.Addons["web"]
		if !ok || !addon.Enabled {
			continue
		}
		p := sandbox.PathsFor(stateDir, sb.ID)
		if !instanceRunning(p.Dir) {
			continue // VM down: the next boot starts the pipe as usual
		}
		if err := startWebPipe(p, sb.Ports, webPipeConfig(sb, svc, logf), logf); err != nil {
			logf("web pipe re-arm failed for sandbox " + sb.ID + ": " + err.Error())
			continue
		}
		armed++
		logf(fmt.Sprintf("web pipe re-armed on 127.0.0.1:%d for running sandbox %s", sb.Ports.WebPipe, sb.ID))
	}
	return armed
}
