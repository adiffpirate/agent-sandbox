package guest

import (
	"fmt"
	"strings"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// SandboxNoticeMd is the standing notice installed into BOTH guest agents at
// every boot (OpenCode: ~/.config/opencode/AGENTS.md, the documented global-
// rules file, combined with any project AGENTS.md; Hermes: /home/agent/
// AGENTS.md, the documented project-context file Hermes loads from the
// agent's working directory — the hermes-webui unit's WorkingDirectory). It
// tells the model it runs inside a sandbox VM whose policy the USER changes
// via the panel. It never claims enforcement — enforcement is the boot-time
// netdev plus the in-guest firewall; the notice only keeps the agent from
// pretending it can change policy from inside, and points it at the right
// panel surface.
//
// Hermes' SOUL.md is deliberately NOT touched: it is the user's persona file
// and changes a lot; the appliance never overwrites it (operator ruling,
// 2026-12-16). The notice file is appliance-owned and rewritten at every
// boot: a user's own edits to either AGENTS.md do not survive a restart. It
// carries no secrets and interpolates no user input; keep it that way.
const SandboxNoticeMd = `# You are running inside an agent-sandbox VM

You are an assistant running inside a disposable sandbox VM managed by
agent-sandbox, an appliance on the user's server. Work freely inside this VM
— build, run, install, break — but it is disposable: changes outside your
shared project folder do not survive a reset, and the VM's working state
starts over from the appliance's images on a reset.

## Configuration is the user's job, via the panel

The appliance's policy lives on the HOST, in the sandbox's panel settings.
You cannot change any of it from inside this VM, and you must not try to reconfigure
the VM's firewall, DNS or networking from within. When the user wants something
changed, tell them exactly which panel setting to edit — do not attempt workarounds.

- **Reach an app you started from the user's server.** The user adds your
  port under "Port forwarding" on the sandbox's page; the resolved mapping
  — VM port to server port, and whether it is exposed on the LAN — is listed
  under "Forwarded ports" below. Quote it when you tell the user how to
  reach your app. Two things to get right:
  - Bind your server to all interfaces (for example --host 0.0.0.0), never
    only 127.0.0.1 — a loopback-only listener inside this VM is not reachable
    through the forward.
  - Changing the forward list or the LAN toggle restarts the sandbox (the
    panel does it for them). Warn them before they save if work is in flight.
- **A site is blocked.** The user adds it under "Internet access" (the
  sandbox's network mode and site whitelist). Until then it is unreachable by
  design; the sandbox's own web tool (search, then page read) is the browsing
  path.
- **Anything else** — memory, assistant, model, password — the user edits it
  in the sandbox's panel settings.

When in doubt, describe what you need and let the user decide which panel
setting grants it.
`

// NoticeContext is everything the instruction file carries beyond the
// operator's editable text: the resolved forward mappings, the LAN toggle,
// and the host's LAN address as the daemon sees it.
type NoticeContext struct {
	// Forwards are the sandbox's declared forwards resolved onto the host
	// family, in declaration order.
	Forwards []sandbox.ForwardPort
	// LAN is the operator's toggle: on, the forwards bind every host
	// interface and the mapping line says so.
	LAN bool
	// LANIP is the host's LAN IPv4; empty when the appliance could not
	// determine one (the mapping line then says so honestly).
	LANIP string
	// User is the operator's editable instruction text, verbatim.
	User string
}

// RenderNotice is the file both agents install at every boot, in three parts:
// the fixed standing notice (appliance-owned — the panel shows it read-only,
// because it carries the injected section below), the injected forwarded-ports
// section (the resolved mapping the agent needs to tell the user how to reach
// an app), and the operator's editable text verbatim under a fixed heading.
// Each injected part omits itself when empty, so an untouched sandbox receives
// the bare notice.
func RenderNotice(n NoticeContext) string {
	var b strings.Builder
	b.WriteString(SandboxNoticeMd)
	if len(n.Forwards) > 0 {
		b.WriteString("\n## Forwarded ports\n\n")
		for _, f := range n.Forwards {
			switch {
			case n.LAN && n.LANIP != "":
				fmt.Fprintf(&b, "- VM port %d is reachable on the server at %s:%d (and 127.0.0.1:%d on the server itself).\n",
					f.Guest, n.LANIP, f.Host, f.Host)
			case n.LAN:
				fmt.Fprintf(&b, "- VM port %d is forwarded to the server's LAN interface on port %d; the appliance could not determine the LAN address — ask the user for it.\n",
					f.Guest, f.Host)
			default:
				fmt.Fprintf(&b, "- VM port %d is reachable on the server at 127.0.0.1:%d only (loopback; not reachable from the LAN).\n",
					f.Guest, f.Host)
			}
		}
	}
	if strings.TrimSpace(n.User) != "" {
		b.WriteString("\n## The user's instructions\n\n")
		b.WriteString(n.User)
	}
	return b.String()
}
