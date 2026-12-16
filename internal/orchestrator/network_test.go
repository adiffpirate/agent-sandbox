package orchestrator

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

type fwCall struct {
	user  string
	cmd   string
	quiet bool
}

type fwCopy struct {
	src, dest, mode string
}

// firewallRunner records every in-VM step; execFn can force bash-like failures.
type firewallRunner struct {
	execs  []fwCall
	copies []fwCopy
	execFn func(user, cmd string, quiet bool) (string, error)
}

func (r *firewallRunner) Exec(user, cmd string, quiet bool) (string, error) {
	r.execs = append(r.execs, fwCall{user, cmd, quiet})
	if r.execFn != nil {
		return r.execFn(user, cmd, quiet)
	}
	return "", nil
}

func (r *firewallRunner) StreamOut(user, cmd string, w io.Writer) error {
	r.execs = append(r.execs, fwCall{user, cmd + "|stream", true})
	return nil
}

func (r *firewallRunner) CopyToVM(src, dest, mode string) error {
	r.copies = append(r.copies, fwCopy{src, dest, mode})
	return nil
}

func (r *firewallRunner) ran(fragment string) bool {
	for _, call := range r.execs {
		if strings.Contains(call.cmd, fragment) {
			return true
		}
	}
	return false
}

func inactiveRunner() *firewallRunner {
	return &firewallRunner{execFn: func(_, cmd string, _ bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			return "inactive\n", nil
		}
		return "", nil
	}}
}

// TestSetupFirewallFailClosed: an inactive unit is fatal and carries both the
// local nft path and the fail-closed refusal phrase, so the caller aborts.
func TestSetupFirewallFailClosed(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	r := inactiveRunner()
	err := SetupVMFirewall(r, p, sandbox.PortsForSlot(0), nil, nil)
	if !errors.Is(err, ErrFirewallApply) {
		t.Fatalf("SetupVMFirewall error = %v, want ErrFirewallApply", err)
	}
	nftPath := filepath.Join(p.Dir, "firewall.nft")
	if !strings.Contains(err.Error(), nftPath) ||
		!strings.Contains(err.Error(), "Refusing to start the agent with no firewall in place.") {
		t.Fatalf("error does not name the ruleset or refuse startup: %v", err)
	}
	if !r.ran("systemctl is-active dns-proxy sandbox-firewall") {
		t.Fatal("active check was not executed")
	}

	// Run must not reach StartAgent when the firewall hook fails for sites.
	p, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	oldWrite, oldProxy := writeWhitelist, startHostProxy
	t.Cleanup(func() { writeWhitelist, startHostProxy = oldWrite, oldProxy })
	writeWhitelist = func(sandbox.Paths, []string) error { return nil }
	startHostProxy = func(sandbox.Paths, sandbox.Ports, func(string)) error { return nil }

	sb := &sandbox.Sandbox{
		ID: "inst-1", Ports: st.Ports,
		Settings: sandbox.Settings{Memory: "4G", NetworkMode: "sites", Domains: []string{"github.com"}},
	}
	setup, _ := NetworkFor(sb)
	if setup == nil {
		t.Fatal("sites mode has no setup closure")
	}
	st.Guest = inactiveRunner()
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error {
		s.agent++
		return nil
	}
	st.Network = func(r guest.Runner) error { return setup(r, st.Paths, st.Ports, st.Logf) }
	if err := Run(sb, st); !errors.Is(err, ErrFirewallApply) {
		t.Fatalf("Run error = %v, want ErrFirewallApply", err)
	}
	if s.agent != 0 {
		t.Fatalf("StartAgent hook ran %d times despite the firewall failure", s.agent)
	}
}

func TestSetupFirewallCopiesFiveArtifacts(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	ports := sandbox.PortsForSlot(0)
	r := &firewallRunner{}
	if err := SetupVMFirewall(r, p, ports, nil, nil); err != nil {
		t.Fatal(err)
	}
	want := []fwCopy{
		{filepath.Join(p.Dir, "dns_proxy.py"), "/usr/local/bin/dns_proxy.py", "0755"},
		{filepath.Join(p.Dir, "dns-proxy.service"), "/etc/systemd/system/dns-proxy.service", "0644"},
		{filepath.Join(p.Dir, "sandbox-firewall.service"), "/etc/systemd/system/sandbox-firewall.service", "0644"},
		{filepath.Join(p.Dir, "firewall.nft"), "/etc/sandbox/firewall.nft", "0644"},
		{filepath.Join(p.Dir, "agent-sandbox-firewall.sh"), "/usr/local/bin/agent-sandbox-firewall.sh", "0755"},
	}
	if !reflect.DeepEqual(r.copies, want) {
		t.Fatalf("copy calls = %+v, want %+v", r.copies, want)
	}
	if !r.ran("install -d -m 0755 /etc/sandbox") {
		t.Fatal("/etc/sandbox was not created in the VM")
	}
	wantApply := "systemctl daemon-reload && systemctl restart sandbox-firewall && systemctl restart dns-proxy && systemctl is-active dns-proxy sandbox-firewall"
	if !r.ran(wantApply) {
		t.Fatalf("systemctl apply chain not executed: %+v", r.execs)
	}
	for _, name := range []string{"dns_proxy.py", "dns-proxy.service", "sandbox-firewall.service", "firewall.nft", "agent-sandbox-firewall.sh"} {
		if _, err := os.Stat(filepath.Join(p.Dir, name)); err != nil {
			t.Errorf("local artifact %s was not written: %v", name, err)
		}
	}
}

func TestTeardownSkipsWhenNoScript(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	r := &firewallRunner{execFn: func(_, cmd string, _ bool) (string, error) {
		if strings.Contains(cmd, "test -x /usr/local/bin/agent-sandbox-firewall.sh") {
			return "", errors.New("No such file or directory")
		}
		return "", nil
	}}
	TeardownVMFirewall(r, p, nil)
	if r.ran("agent-sandbox-firewall.sh remove") {
		t.Fatal("remove ran even though the remote script is absent")
	}
	if len(r.copies) != 0 {
		t.Fatalf("script was copied although the remote script is absent: %+v", r.copies)
	}
}

func TestTeardownRefreshesScriptAndIgnoresWarnings(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	r := &firewallRunner{execFn: func(_, cmd string, _ bool) (string, error) {
		if strings.Contains(cmd, "test -x /usr/local/bin/agent-sandbox-firewall.sh") {
			return "", nil
		}
		if strings.Contains(cmd, "agent-sandbox-firewall.sh remove") {
			return "", errors.New("policy removal reported an error")
		}
		return "", nil
	}}
	TeardownVMFirewall(r, p, nil)
	if !r.ran("agent-sandbox-firewall.sh remove") {
		t.Fatal("remove did not run for an installed script")
	}
	if len(r.copies) != 1 || r.copies[0].dest != "/usr/local/bin/agent-sandbox-firewall.sh" || r.copies[0].mode != "0755" {
		t.Fatalf("stale guest script was not refreshed: %+v", r.copies)
	}
}

func TestNetworkForModes(t *testing.T) {
	oldWrite, oldProxy := writeWhitelist, startHostProxy
	t.Cleanup(func() { writeWhitelist, startHostProxy = oldWrite, oldProxy })
	var events []string
	writeWhitelist = func(p sandbox.Paths, domains []string) error {
		events = append(events, "whitelist:"+strings.Join(domains, ","))
		return nil
	}
	startHostProxy = func(sandbox.Paths, sandbox.Ports, func(string)) error {
		events = append(events, "hostproxy")
		return nil
	}

	sites := &sandbox.Sandbox{ID: "sites", Settings: sandbox.Settings{
		NetworkMode: "sites", Domains: []string{"github.com", "pypi.org"},
	}}
	setup, teardown := NetworkFor(sites)
	if setup == nil || teardown == nil {
		t.Fatalf("sites mode returned setup=%v teardown=%v, want both", setup != nil, teardown != nil)
	}
	p := sandbox.PathsFor(t.TempDir(), "sites")
	r := &firewallRunner{}
	if err := setup(r, p, sandbox.PortsForSlot(0), nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"whitelist:github.com,pypi.org", "hostproxy"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("setup order = %v, want %v", events, want)
	}
	if !r.ran("systemctl is-active dns-proxy sandbox-firewall") {
		t.Fatal("sites setup did not apply the guest firewall")
	}
	events = nil
	// No installed guest script: teardown only probes, it never removes.
	r = &firewallRunner{execFn: func(_, cmd string, _ bool) (string, error) {
		if strings.Contains(cmd, "test -x /usr/local/bin/agent-sandbox-firewall.sh") {
			return "", errors.New("No such file or directory")
		}
		return "", nil
	}}
	if err := teardown(r, p, nil); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 || r.ran("agent-sandbox-firewall.sh remove") {
		t.Fatalf("sites teardown unexpectedly started a daemon or removed a policy: %v, %+v", events, r.execs)
	}

	for _, mode := range []string{"model-only", "all"} {
		t.Run(mode, func(t *testing.T) {
			sb := &sandbox.Sandbox{ID: mode, Settings: sandbox.Settings{
				NetworkMode: mode, Domains: []string{"github.com"},
			}}
			setup, teardown := NetworkFor(sb)
			if setup != nil {
				t.Fatal("non-sites mode returned a setup closure")
			}
			if teardown == nil {
				t.Fatal("non-sites mode has no teardown closure")
			}
			events = nil
			r := &firewallRunner{}
			if err := teardown(r, sandbox.PathsFor(t.TempDir(), mode), nil); err != nil {
				t.Fatal(err)
			}
			if len(events) != 0 {
				t.Fatalf("teardown started host-side daemons: %v", events)
			}
			if !r.ran("test -x /usr/local/bin/agent-sandbox-firewall.sh") {
				t.Fatal("teardown did not probe the installed guest script")
			}
		})
	}
}

// TestSetupVMFirewallForwards pins the threading: declared guest ports reach
// the rendered /etc/sandbox/firewall.nft as slirp-gateway accepts.
func TestSetupVMFirewallForwards(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	r := &firewallRunner{}
	if err := SetupVMFirewall(r, p, sandbox.PortsForSlot(0), []int{3000, 5173}, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(p.Dir, "firewall.nft"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ip saddr 10.0.2.2 tcp dport 3000 accept",
		"ip saddr 10.0.2.2 tcp dport 5173 accept",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("firewall.nft missing %q:\n%s", want, data)
		}
	}
}

// TestNetworkForForwardsSites pins the closure capture: a sites sandbox with
// declared forwards renders them into the ruleset its setup installs.
func TestNetworkForForwardsSites(t *testing.T) {
	oldWrite, oldProxy := writeWhitelist, startHostProxy
	t.Cleanup(func() { writeWhitelist, startHostProxy = oldWrite, oldProxy })
	writeWhitelist = func(sandbox.Paths, []string) error { return nil }
	startHostProxy = func(sandbox.Paths, sandbox.Ports, func(string)) error { return nil }

	sb := &sandbox.Sandbox{ID: "fwd", Settings: sandbox.Settings{
		NetworkMode: "sites", Domains: []string{"github.com"}, Forwards: []int{3000},
	}}
	setup, _ := NetworkFor(sb)
	if setup == nil {
		t.Fatal("sites mode has no setup closure")
	}
	p := sandbox.PathsFor(t.TempDir(), "fwd")
	r := &firewallRunner{}
	if err := setup(r, p, sandbox.PortsForSlot(0), nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(p.Dir, "firewall.nft"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "ip saddr 10.0.2.2 tcp dport 3000 accept") {
		t.Fatalf("sites setup did not render the declared forward:\n%s", data)
	}
}
