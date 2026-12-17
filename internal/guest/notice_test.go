package guest

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// TestRenderNotice pins the three-part render: the fixed standing notice, the
// injected forwarded-ports section (one line per mapping in declaration
// order; the LAN wording follows the toggle; an honest line when the LAN
// address is unknown), and the operator's editable text verbatim under a
// fixed heading. Each injected part omits itself when empty.
func TestRenderNotice(t *testing.T) {
	const mapLineLAN = "- VM port 3000 is reachable on the server at 192.0.2.5:20000 (and 127.0.0.1:20000 on the server itself).\n"
	const mapLineUnknown = "- VM port 3000 is forwarded to the server's LAN interface on port 20000; the appliance could not determine the LAN address — ask the user for it.\n"
	const mapLineLoop = "- VM port 3000 is reachable on the server at 127.0.0.1:20000 only (loopback; not reachable from the LAN).\n"
	fwd := []sandbox.ForwardPort{{Host: 20000, Guest: 3000}}

	if got := RenderNotice(NoticeContext{}); got != SandboxNoticeMd {
		t.Fatalf("RenderNotice(empty context) differs from the bare notice")
	}
	want := SandboxNoticeMd + "\n## Forwarded ports\n\n" + mapLineLoop
	if got := RenderNotice(NoticeContext{Forwards: fwd, LANIP: "192.0.2.5"}); got != want {
		t.Fatalf("LAN off render = %q, want %q", got, want)
	}
	want = SandboxNoticeMd + "\n## Forwarded ports\n\n" + mapLineLAN
	if got := RenderNotice(NoticeContext{Forwards: fwd, LAN: true, LANIP: "192.0.2.5"}); got != want {
		t.Fatalf("LAN on render = %q, want %q", got, want)
	}
	want = SandboxNoticeMd + "\n## Forwarded ports\n\n" + mapLineUnknown
	if got := RenderNotice(NoticeContext{Forwards: fwd, LAN: true}); got != want {
		t.Fatalf("LAN on with unknown IP render = %q, want %q", got, want)
	}
	// Declaration order preserved, one line per mapping.
	two := []sandbox.ForwardPort{{Host: 20000, Guest: 3000}, {Host: 20001, Guest: 5173}}
	want = SandboxNoticeMd + "\n## Forwarded ports\n\n" + mapLineLoop +
		"- VM port 5173 is reachable on the server at 127.0.0.1:20001 only (loopback; not reachable from the LAN).\n"
	if got := RenderNotice(NoticeContext{Forwards: two}); got != want {
		t.Fatalf("two-mapping render = %q, want %q", got, want)
	}
	// The user text rides verbatim under the fixed heading; blank text adds
	// nothing (byte-identical trailing newlines and all).
	const exact = "Be kind.\n\n"
	want = SandboxNoticeMd + "\n## The user's instructions\n\n" + exact
	if got := RenderNotice(NoticeContext{User: exact}); got != want {
		t.Fatalf("user render = %q, want %q", got, want)
	}
	if got := RenderNotice(NoticeContext{User: "  \n\t "}); got != SandboxNoticeMd {
		t.Fatalf("whitespace user text added a section: %q", got)
	}
	// The parts compose: mapping section, then user section.
	want = SandboxNoticeMd + "\n## Forwarded ports\n\n" + mapLineLAN +
		"\n## The user's instructions\n\nAlways answer in haiku."
	if got := RenderNotice(NoticeContext{Forwards: fwd, LAN: true, LANIP: "192.0.2.5", User: "Always answer in haiku."}); got != want {
		t.Fatalf("composed render = %q, want %q", got, want)
	}
}

// TestSandboxNoticeContent pins the load-bearing phrases: the notice must
// say the agent is in a sandbox VM, that policy is the user's via the panel,
// the port-forwarding flow with the all-interfaces caveat, the Internet
// access flow, and the no-self-reconfiguration rule.
func TestSandboxNoticeContent(t *testing.T) {
	for _, want := range []string{
		"agent-sandbox VM",
		"Port forwarding",
		"--host 0.0.0.0",
		"not reachable",
		"Internet access",
		"must not try to reconfigure",
		"panel settings",
		"workarounds",
	} {
		if !strings.Contains(SandboxNoticeMd, want) {
			t.Errorf("notice missing %q", want)
		}
	}
	// The LAN toggle supersedes the loopback-only claim, and the notice must
	// point the agent at the injected mapping section instead.
	if strings.Contains(SandboxNoticeMd, "at 127.0.0.1 on an appliance-assigned port") {
		t.Errorf("notice still claims loopback-only exposure")
	}
	if !strings.Contains(SandboxNoticeMd, "Forwarded ports") {
		t.Errorf("notice must point the agent at the injected mapping section")
	}
}

// TestOpenCodeInstallsNotice pins the chain: the install writes the notice
// verbatim (base64-decoded) to the global AGENTS.md path, owned by agent.
func TestOpenCodeInstallsNotice(t *testing.T) {
	stubSleep(t)
	ports := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"2.2.7","urls":["http://10.0.2.15:19090"]}`)
	})
	r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			return "inactive\n", nil
		}
		return "", nil
	}}
	e := &sandbox.Env{OpenCodePassword: fixturePassword}
	if err := StartOpenCode(r, ports, "code", 124000, e, sandbox.Addon{}, NoticeContext{}); err != nil {
		t.Fatalf("StartOpenCode = %v", err)
	}
	var chain string
	for _, c := range r.calls {
		if strings.Contains(c.cmd, "base64 -d") {
			chain = c.cmd
		}
	}
	if chain == "" {
		t.Fatalf("no install chain ran: %+v", r.calls)
	}
	re := regexp.MustCompile(`printf '%s' '([^']+)' \| base64 -d > /home/agent/\.config/opencode/AGENTS\.md`)
	m := re.FindStringSubmatch(chain)
	if m == nil {
		t.Fatalf("install chain does not write the global AGENTS.md:\n%s", chain)
	}
	got, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatalf("AGENTS.md blob is not base64: %v", err)
	}
	if string(got) != SandboxNoticeMd {
		t.Fatalf("installed AGENTS.md differs from the notice:\n%s\n---\n%s", got, SandboxNoticeMd)
	}
	if !strings.Contains(chain, "chown agent:agent /home/agent/.config/opencode/AGENTS.md") {
		t.Fatalf("install chain does not own the notice file:\n%s", chain)
	}
}

// TestOpenCodeInstallsNoticeWithInstructions pins the user's global
// instructions riding into the same file: the blob is RenderNotice(text).
func TestOpenCodeInstallsNoticeWithInstructions(t *testing.T) {
	stubSleep(t)
	ports := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"2.2.7","urls":["http://10.0.2.15:19090"]}`)
	})
	r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			return "inactive\n", nil
		}
		return "", nil
	}}
	e := &sandbox.Env{OpenCodePassword: fixturePassword}
	const custom = "Always answer in haiku."
	if err := StartOpenCode(r, ports, "code", 124000, e, sandbox.Addon{}, NoticeContext{User: custom}); err != nil {
		t.Fatalf("StartOpenCode = %v", err)
	}
	var chain string
	for _, c := range r.calls {
		if strings.Contains(c.cmd, "base64 -d") {
			chain = c.cmd
		}
	}
	re := regexp.MustCompile(`printf '%s' '([^']+)' \| base64 -d > /home/agent/\.config/opencode/AGENTS\.md`)
	m := re.FindStringSubmatch(chain)
	if m == nil {
		t.Fatalf("install chain does not write the global AGENTS.md:\n%s", chain)
	}
	got, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatalf("AGENTS.md blob is not base64: %v", err)
	}
	if string(got) != RenderNotice(NoticeContext{User: custom}) {
		t.Fatalf("installed AGENTS.md differs from RenderNotice(%q):\n%s", custom, got)
	}
}

// TestHermesInstallsNotice pins the Hermes side of the notice: the install
// chain writes the SAME notice text to /home/agent/AGENTS.md (the context
// file Hermes loads from the agent's working directory — the hermes-webui
// unit's WorkingDirectory), base64-decoded and owned by agent: one constant,
// two doors. SOUL.md stays the user's: the appliance never writes it.
func TestHermesInstallsNotice(t *testing.T) {
	stubHermesSleep(t)
	ports := healthServer(t, nil)
	r := &hermesRunner{reply: hermesReply}
	if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}, NoticeContext{}); err != nil {
		t.Fatalf("StartHermes = %v", err)
	}
	var chain string
	for _, c := range r.calls {
		if strings.Contains(c.cmd, "base64 -d") {
			chain = c.cmd
		}
	}
	if chain == "" {
		t.Fatalf("no install chain ran: %+v", r.calls)
	}
	re := regexp.MustCompile(`printf '%s' '([^']+)' \| base64 -d > /home/agent/AGENTS\.md`)
	m := re.FindStringSubmatch(chain)
	if m == nil {
		t.Fatalf("install chain does not write /home/agent/AGENTS.md:\n%s", chain)
	}
	got, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatalf("AGENTS.md blob is not base64: %v", err)
	}
	if string(got) != SandboxNoticeMd {
		t.Fatalf("installed AGENTS.md differs from the notice:\n%s\n---\n%s", got, SandboxNoticeMd)
	}
	if !strings.Contains(chain, "chown agent:agent /home/agent/AGENTS.md") {
		t.Fatalf("install chain does not own the notice file:\n%s", chain)
	}
	if strings.Contains(chain, "SOUL.md") {
		t.Fatalf("the install chain must not touch SOUL.md (the user's persona file):\n%s", chain)
	}
}

// TestHermesInstallsNoticeWithInstructions pins the user's global
// instructions riding into Hermes' context file too: the blob is
// RenderNotice(text) — one constant, two doors, one edit surface.
func TestHermesInstallsNoticeWithInstructions(t *testing.T) {
	stubHermesSleep(t)
	ports := healthServer(t, nil)
	r := &hermesRunner{reply: hermesReply}
	const custom = "Keep answers under 20 lines."
	if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}, NoticeContext{User: custom}); err != nil {
		t.Fatalf("StartHermes = %v", err)
	}
	var chain string
	for _, c := range r.calls {
		if strings.Contains(c.cmd, "base64 -d") {
			chain = c.cmd
		}
	}
	re := regexp.MustCompile(`printf '%s' '([^']+)' \| base64 -d > /home/agent/AGENTS\.md`)
	m := re.FindStringSubmatch(chain)
	if m == nil {
		t.Fatalf("install chain does not write /home/agent/AGENTS.md:\n%s", chain)
	}
	got, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatalf("AGENTS.md blob is not base64: %v", err)
	}
	if string(got) != RenderNotice(NoticeContext{User: custom}) {
		t.Fatalf("installed AGENTS.md differs from RenderNotice(%q):\n%s", custom, got)
	}
}

// TestOpenCodeInstallsNoticeWithForwards pins the injected mapping reaching
// the guest: when the boot context carries resolved forwards, the installed
// AGENTS.md carries the mapping lines — the agent can quote the host port and
// LAN address to the user without asking.
func TestOpenCodeInstallsNoticeWithForwards(t *testing.T) {
	stubSleep(t)
	ports := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"2.2.7","urls":["http://10.0.2.15:19090"]}`)
	})
	r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			return "inactive\n", nil
		}
		return "", nil
	}}
	e := &sandbox.Env{OpenCodePassword: fixturePassword}
	ctx := NoticeContext{
		Forwards: []sandbox.ForwardPort{{Host: 20000, Guest: 3000}},
		LAN:      true,
		LANIP:    "192.0.2.5",
	}
	if err := StartOpenCode(r, ports, "code", 124000, e, sandbox.Addon{}, ctx); err != nil {
		t.Fatalf("StartOpenCode = %v", err)
	}
	var chain string
	for _, c := range r.calls {
		if strings.Contains(c.cmd, "base64 -d") {
			chain = c.cmd
		}
	}
	re := regexp.MustCompile(`printf '%s' '([^']+)' \| base64 -d > /home/agent/\.config/opencode/AGENTS\.md`)
	m := re.FindStringSubmatch(chain)
	if m == nil {
		t.Fatalf("install chain does not write the global AGENTS.md:\n%s", chain)
	}
	got, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatalf("AGENTS.md blob is not base64: %v", err)
	}
	if string(got) != RenderNotice(ctx) {
		t.Fatalf("installed AGENTS.md differs from RenderNotice(ctx):\n%s", got)
	}
	if !strings.Contains(string(got), "192.0.2.5:20000") {
		t.Fatalf("installed AGENTS.md lacks the LAN mapping line:\n%s", got)
	}
}
