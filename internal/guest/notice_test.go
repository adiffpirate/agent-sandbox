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

// TestRenderNotice pins the additive user-instructions render: blank (or
// whitespace) is the notice alone, byte-identical; text rides under its own
// heading with trailing whitespace trimmed.
func TestRenderNotice(t *testing.T) {
	if got := RenderNotice(""); got != SandboxNoticeMd {
		t.Fatalf("RenderNotice(\"\") differs from the bare notice")
	}
	if got := RenderNotice("  \n\t "); got != SandboxNoticeMd {
		t.Fatalf("RenderNotice(whitespace) differs from the bare notice")
	}
	got := RenderNotice("Always answer in haiku.")
	want := SandboxNoticeMd + "\n## The user's global instructions\n\nAlways answer in haiku."
	if got != want {
		t.Fatalf("RenderNotice(text) =\n%s\nwant\n%s", got, want)
	}
	if got := RenderNotice("Be kind.  \n\n"); !strings.HasSuffix(got, "## The user's global instructions\n\nBe kind.") {
		t.Fatalf("RenderNotice did not trim the text's trailing whitespace:\n%s", got)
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
	if err := StartOpenCode(r, ports, "code", 124000, e, sandbox.Addon{}, ""); err != nil {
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
	if err := StartOpenCode(r, ports, "code", 124000, e, sandbox.Addon{}, custom); err != nil {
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
	if string(got) != RenderNotice(custom) {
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
	if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}, ""); err != nil {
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
	if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}, custom); err != nil {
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
	if string(got) != RenderNotice(custom) {
		t.Fatalf("installed AGENTS.md differs from RenderNotice(%q):\n%s", custom, got)
	}
}
