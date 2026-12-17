// Package net starts the host-side network daemons used by a sandbox.
package net

import (
	"fmt"
	stdnet "net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// Paths is the host-side file layout of one instance.
type Paths = sandbox.Paths

// haproxyConfTemplate is the bash haproxy_config_text heredoc verbatim, with
// the four substituted values marked as tokens. The explanatory comment block
// is part of the config and must be preserved byte-for-byte.
const haproxyConfTemplate = `global
  log stdout format raw local0
  maxconn 256

defaults
  mode http
  log global
  log-format "[%tr] client=%ci:%cp server=%si:%sp method=%HM path=%HU http=%HV status=%ST req_size=%U resp_size=%B term=%tsc conn_retries=%rc srv_queue=%sq backend_queue=%bq actconn=%ac feconn=%fc beconn=%bc srvconn=%sc time_read_headers=%TR time_in_queue=%Tw time_tcp_connect=%Tc time_response=%Tr time_total=%Ta"
  option httpclose
  timeout connect 1s
  timeout client 1m
  timeout server 2m

frontend llm_in
  bind 0.0.0.0:{{LLM_PROXY}}
  default_backend llm_out

backend llm_out
  server llm {{LLM_HOST}}:{{LLM_PORT}}
  option accept-invalid-http-response

# The agent port is shared by both agents and republished by HAProxy. QEMU
# listens only on 127.0.0.1:{{AGENT_VM}}, while HAProxy publishes it on
# every host interface. Exactly one agent unit runs at a time, so the one
# backend is whichever 'run --agent' started (OpenCode behind Basic auth, or
# the Hermes web UI behind its own sign-in); with nothing running the check
# fails and connections are refused.
frontend agent_in
  mode tcp
  bind 0.0.0.0:{{AGENT_WEB}}
  default_backend agent_out

backend agent_out
  mode tcp
  server agent 127.0.0.1:{{AGENT_VM}} check
  timeout connect 2s
  timeout server 1h
`

// HAProxyConf renders the config for one sandbox's port family and local LLM.
// When the LAN toggle is on and forwards are declared, each forward also gets
// a tcp frontend: the family port bound on every host interface, relaying to
// the forward's internal loopback port (the agent-port pattern — slirp's own
// non-loopback hostfwd accepts but does not relay).
func HAProxyConf(ports sandbox.Ports, llmHost string, llmPort int, forwards []sandbox.ForwardPort, lan bool) string {
	replacer := strings.NewReplacer(
		"{{LLM_PROXY}}", strconv.Itoa(ports.LLMProxy),
		"{{LLM_HOST}}", llmHost,
		"{{LLM_PORT}}", strconv.Itoa(llmPort),
		"{{AGENT_WEB}}", strconv.Itoa(ports.AgentWeb),
		"{{AGENT_VM}}", strconv.Itoa(ports.AgentVM),
	)
	conf := replacer.Replace(haproxyConfTemplate)
	if !lan || len(forwards) == 0 {
		return conf
	}
	var b strings.Builder
	b.WriteString(conf)
	b.WriteString("\n# Declared port forwards republished on every host interface while\n" +
		"# the LAN toggle is on: QEMU slirp keeps its loopback bind on the internal\n" +
		"# port, and these frontends carry the LAN-side connection (the agent-port\n" +
		"# pattern above, one pair per forward).\n")
	for i, f := range forwards {
		// timeout client matches the backend: forwarded apps are raw TCP and
		// long-lived (the defaults' 1m client timeout would cut an idle
		// connection every minute once the toggle puts the family port on
		// haproxy).
		fmt.Fprintf(&b, "\nfrontend fwd_in_%d\n"+
			"  mode tcp\n"+
			"  bind 0.0.0.0:%d\n"+
			"  default_backend fwd_out_%d\n"+
			"  timeout client 1h\n\n"+
			"backend fwd_out_%d\n"+
			"  mode tcp\n"+
			"  server fwd 127.0.0.1:%d check\n"+
			"  timeout connect 2s\n"+
			"  timeout server 1h\n",
			i, f.Host, i, i, sandbox.ForwardInternalPort(f.Host))
	}
	return b.String()
}

// startDaemon mirrors bash's `nohup ... >log 2>&1 & echo $! >pidfile`.
func startDaemon(bin, logPath, pidFile string, args ...string) error {
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		return fmt.Errorf("create log directory for %s: %w", bin, err)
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
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0600); err != nil {
		return fmt.Errorf("write pidfile %s: %w", pidFile, err)
	}
	return nil
}

var (
	haproxyStart  = startDaemon
	registryStart = startDaemon
	listenPoll    = 200 * time.Millisecond
)

// portInUse mirrors `nc -z 127.0.0.1 <port>`: a successful TCP connect means
// somebody already owns the port.
func portInUse(port int) bool {
	conn, err := stdnet.DialTimeout("tcp", stdnet.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 150*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func waitListen(port int, timeout time.Duration, what, logPath string) error {
	addr := stdnet.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.Now().Add(timeout)
	for {
		conn, err := stdnet.DialTimeout("tcp", addr, 150*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("ERROR: Timeout waiting for %s. See %s", what, logPath)
		}
		time.Sleep(listenPoll)
	}
}

// StartHAProxy publishes the LLM and agent ports on all host interfaces, plus
// the LAN forward ports when the config republishes them. HAProxy is started
// in the foreground/debug mode used by bash (-db -d), and its pidfile is
// written from the shell's $! rather than by a -p flag.
func StartHAProxy(p Paths, ports sandbox.Ports, conf string, lanPorts []int, logf func(string)) error {
	if vm.Running("haproxy", p.HAProxyPID) {
		if logf != nil {
			logf("haproxy already running, skipping")
		}
		return nil
	}
	if portInUse(ports.LLMProxy) {
		return fmt.Errorf("ERROR: Port %d already in use", ports.LLMProxy)
	}
	if portInUse(ports.AgentWeb) {
		return fmt.Errorf("ERROR: Port %d already in use (HAProxy publishes the agent UI there)", ports.AgentWeb)
	}
	for _, port := range lanPorts {
		if portInUse(port) {
			return fmt.Errorf("ERROR: Port %d already in use (HAProxy publishes a LAN forward there)", port)
		}
	}
	if logf != nil {
		logf(fmt.Sprintf("Starting haproxy (LLM :%d, agent :%d)...", ports.LLMProxy, ports.AgentWeb))
	}
	if err := os.MkdirAll(filepath.Dir(p.HAProxyConf), 0700); err != nil {
		return fmt.Errorf("create haproxy config directory: %w", err)
	}
	if err := os.WriteFile(p.HAProxyConf, []byte(conf), 0600); err != nil {
		return fmt.Errorf("write haproxy config %s: %w", p.HAProxyConf, err)
	}
	if err := haproxyStart("haproxy", p.HAProxyLog, p.HAProxyPID, "-f", p.HAProxyConf, "-db", "-d"); err != nil {
		return err
	}
	return waitListen(ports.LLMProxy, 50*time.Second, "haproxy", p.HAProxyLog)
}
