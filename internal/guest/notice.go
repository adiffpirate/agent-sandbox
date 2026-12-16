package guest

import "strings"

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
  port under "Port forwarding" on the sandbox's page; the port then appears
  on the server at 127.0.0.1 on an appliance-assigned port (the panel shows
  the mapping). Two things to get right:
  - Bind your server to all interfaces (for example --host 0.0.0.0), never
    only 127.0.0.1 — a loopback-only listener inside this VM is not reachable
    through the forward.
  - Changing the forward list restarts the sandbox (the panel does it for
    them). Warn them before they save if work is in flight.
- **A site is blocked.** The user adds it under "Internet access" (the
  sandbox's network mode and site whitelist). Until then it is unreachable by
  design; the sandbox's own web tool (search, then page read) is the browsing
  path.
- **Anything else** — memory, assistant, model, password — the user edits it
  in the sandbox's panel settings.

When in doubt, describe what you need and let the user decide which panel
setting grants it.
`

// instructionsHeading opens the operator's optional section of the notice
// file. The appliance notice always comes first: it is the standing floor
// (sandbox awareness, panel-owned policy), and the user's text is additive.
const instructionsHeading = "\n## The user's global instructions\n\n"

// RenderNotice is the file both agents install at every boot: the standing
// notice alone when the operator set no instructions (byte-identical to
// SandboxNoticeMd), otherwise the notice with the operator's text under its
// heading. Trailing whitespace of the text is trimmed; blank text is the
// bare notice.
func RenderNotice(instructions string) string {
	text := strings.TrimSpace(instructions)
	if text == "" {
		return SandboxNoticeMd
	}
	return SandboxNoticeMd + instructionsHeading + text
}
