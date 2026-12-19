package guest

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// opencodeSleep is the seam used by readiness tests; production waits between
// probes exactly as bash's wait_for_opencode does.
var opencodeSleep = time.Sleep

var (
	opencodeVersion = regexp.MustCompile(`"version"\s*:\s*"([^"]+)"`)
	opencodeURLs    = regexp.MustCompile(`"urls"\s*:\s*\[([^\]]*)\]`)
)

// webMCPTimeoutMS is the asb-web MCP timeout written into opencode.json (R2):
// 60000 ms, the webpipe's own request cap, so the MCP layer never kills a
// call that the pipe is still working on. The helper's upstream timeout is
// 55 s (webfetchmcp.go).
const webMCPTimeoutMS = 60000

// OpenCodeConfigJSON renders the byte-exact V2 config of bash's
// opencode_config_json. An empty apiKey becomes "local" (bash's ${3:-local}),
// and the output limit is half the context size (bash's $((context / 2))).
// webOn turns OpenCode's own cloud-provider search OFF with the literal
// `"websearch": false` (S0-proven accepted by the pinned 2.2.7 — the appliance
// has no cloud search key to hand the guest any more) and registers the
// asb-web local MCP server, whose command is the one-tool pipe helper. It
// also denies the built-in `webfetch` tool: in a sandbox the guest has no
// egress of its own (model-only) or a whitelist-gated one (sites), so the
// built-in reader can only ever fail opaquely or bypass the pipe — and the
// spec's anti-goal is that the guest NEVER dials the open web for agent
// browsing; only the pipe egresses. One web tool (the helper's `web`) is the
// whole surface. webOff renders neither key, byte-identical to the pre-web
// config.
//
// The permission deny rides AFTER the allow-all on purpose: V2 permissions
// are last-match-wins, so the broad allow stays first and the single deny is
// the exception that follows it.
//
// webMCPTimeoutMS is an INTEGER on purpose: the pinned binary normalizes it to
// the server's startup, catalog and execution budgets (S0 probe), and 60000 ms
// matches the webpipe's own whole-request cap so a full tor->direct->wayback
// ladder is never cut off mid-flight (the helper gives the pipe 55 s).
func OpenCodeConfigJSON(model string, contextSize int, apiKey string, webOn bool) string {
	if apiKey == "" {
		apiKey = "local"
	}
	web := ""
	if webOn {
		web = fmt.Sprintf(`  "websearch": false,
  "mcp": {
    "servers": {
      "asb-web": {
        "type": "local",
        "command": ["python3", %q],
        "timeout": %d
      }
    }
  },
`, webfetchMCPPath, webMCPTimeoutMS)
	}
	permissions := `[
    { "action": "*", "resource": "*", "effect": "allow" }
  ]`
	if webOn {
		permissions = `[
    { "action": "*", "resource": "*", "effect": "allow" },
    { "action": "webfetch", "resource": "*", "effect": "deny" }
  ]`
	}
	return fmt.Sprintf(`{
  "$schema": "https://opencode.ai/config.json",
  "model": "local/%s",
  "providers": {
    "local": {
      "name": "Local",
      "package": "@opencode/ai/providers/openai-compatible",
      "settings": {
        "baseURL": "http://10.0.2.100:11434/v1",
        "apiKey": "%s"
      },
      "models": {
        "%s": {
          "name": "%s",
          "capabilities": {
            "tools": true,
            "input": ["text", "image"],
            "output": ["text"]
          },
          "limit": {
            "context": %d,
            "output": %d
          }
        }
      }
    }
  },
%s  "permissions": %s
}
`, model, apiKey, model, model, contextSize, contextSize/2, web, permissions)
}

// OpenCodeUnit renders the systemd unit of bash's opencode_unit_text. The port
// is the in-guest agent port (AGENT_VM_PORT, 19090 for slot 0), reached from
// the host through QEMU's loopback AgentVM hostfwd — not the host's AgentWeb
// port, which is the daemon's session-gated agentproxy listener.
func OpenCodeUnit(agentWebGuestPort int) string {
	return fmt.Sprintf(`[Unit]
Description=OpenCode V2 server (agent-sandbox)
After=network-online.target docker.service
Wants=docker.service

[Service]
Type=simple
User=agent
Group=agent
WorkingDirectory=/home/agent/workdir
Environment=HOME=/home/agent
EnvironmentFile=/etc/opencode/server.env
ExecStart=/usr/local/bin/opencode serve --hostname 0.0.0.0 --port %d
Restart=always
RestartSec=2
StandardOutput=append:/home/agent/.local/state/opencode/opencode.log
StandardError=append:/home/agent/.local/state/opencode/opencode.err
# Hardening knobs. Drop ProtectSystem if a session needs to write outside
# HOME and the workdir (for example apt-get or npm install -g).
ProtectSystem=full
ProtectKernelTunables=yes
ProtectKernelLogs=yes
PrivateTmp=yes
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
`, agentWebGuestPort)
}

// OpenCodeEnvText is the root-owned env file systemd reads before dropping
// privileges. Password first, then the free-model opt-out, as in bash.
func OpenCodeEnvText(pw string) string {
	return fmt.Sprintf("OPENCODE_PASSWORD=%s\nOPENCODE_DISABLE_FREE_MODELS=1\n", sandbox.SystemdEnvValue(pw))
}

// installChain mirrors the single non-echoed root Exec in bash's
// start_opencode. Newlines are removed by Runner.Exec just as bash's _ssh does;
// the placeholders keep the base64 blobs distinct and unescaped. __WEB_STEP__
// carries the web browse half of the boot: with the add-on on it writes the
// asb-webfetch helper at 0755, with it off it removes any leftover helper, so
// an off boot never leaves a page-read tool behind.
const installChain = `mkdir -p /home/agent/.config/opencode /home/agent/.local/state/opencode /home/agent/.local/share/opencode
&& chown agent:agent /home/agent/.config /home/agent/.local /home/agent/.config/opencode /home/agent/.local/state /home/agent/.local/share /home/agent/.local/state/opencode /home/agent/.local/share/opencode
&& printf '%s' '__CONFIG_B64__' | base64 -d > /home/agent/.config/opencode/opencode.json
&& chown agent:agent /home/agent/.config/opencode/opencode.json
&& printf '%s' '__NOTICE_B64__' | base64 -d > /home/agent/.config/opencode/AGENTS.md
&& chown agent:agent /home/agent/.config/opencode/AGENTS.md
__WEB_STEP__
&& install -d -m 0755 /etc/opencode
&& ( umask 077; printf '%s' '__ENV_B64__' | base64 -d > /etc/opencode/server.env )
&& chmod 0600 /etc/opencode/server.env
&& printf '%s' '__UNIT_B64__' | base64 -d > /etc/systemd/system/opencode.service
&& chmod 0644 /etc/systemd/system/opencode.service
&& systemctl daemon-reload
&& systemctl enable opencode
&& systemctl restart opencode
&& sync`

// StartOpenCode is the orchestrator's StartAgent payload. It releases the
// other agent's unit first, installs OpenCode in one quiet Exec chain (the
// config and credentials are base64-encoded, never passed to an echoed
// command), and waits for the service to answer. The web add-on drives the
// websearch/mcp keys in opencode.json and the asb-web helper on disk: an
// enabled row writes the helper and the MCP block, anything else (missing or
// disabled) renders the clean config and removes the helper — mirroring the
// hermes side. No provider id enters this path any more: the helper speaks to
// the appliance's own pipe, and admission is the pipe's decision. The global
// instruction file is RenderNotice: the standing notice, the injected forward
// mapping when the box has forwards, plus the operator's text when they set
// any. The context arrives from the boot path (settings + host LAN address).
func StartOpenCode(r Runner, ports sandbox.Ports, model string, ctxSize int, e *sandbox.Env, web sandbox.Addon, notice NoticeContext) error {
	DisableIdle(r, "hermes-webui")
	if err := EnsureAgentDown(r, "hermes-webui"); err != nil {
		return err
	}
	apiKey, pw := "", ""
	if e != nil {
		apiKey, pw = e.LLMAPIKey, e.OpenCodePassword
	}
	encode := func(s string) string {
		return base64.StdEncoding.EncodeToString([]byte(s))
	}
	webStep := "&& rm -f " + webfetchMCPPath
	if web.Enabled {
		helper := encode(WebfetchMCPPy())
		webStep = fmt.Sprintf("&& printf '%%s' '%s' | base64 -d > %s\n&& chmod 0755 %s", helper, webfetchMCPPath, webfetchMCPPath)
	}
	cmd := strings.NewReplacer(
		"__CONFIG_B64__", encode(OpenCodeConfigJSON(model, ctxSize, apiKey, web.Enabled)),
		"__ENV_B64__", encode(OpenCodeEnvText(pw)),
		"__UNIT_B64__", encode(OpenCodeUnit(ports.AgentVM)),
		"__NOTICE_B64__", encode(RenderNotice(notice)),
		"__WEB_STEP__", webStep,
	).Replace(installChain)
	if _, err := r.Exec("root", cmd, true); err != nil {
		return fmt.Errorf("ERROR: could not install the OpenCode service in the VM: %w", err)
	}
	_, err := WaitOpenCode(ports, pw)
	return err
}

// WaitOpenCode polls the Basic-auth-protected /api/info until it reports a
// version (at most 24 times, 2.5 s apart, 3 s per request), then returns the
// in-guest URL the server advertises. The non-loopback URL is what an in-guest
// CLI must use; with none advertised, bash's vm.address default applies.
func WaitOpenCode(ports sandbox.Ports, pw string) (string, error) {
	// AgentVM is the loopback QEMU hostfwd straight to the guest agent — the
	// real upstream of this probe. AgentWeb is the daemon's session-gated
	// Homebase proxy: it answers 401 without a household session, so it must
	// never be probed directly here.
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/info", ports.AgentVM)
	client := &http.Client{Timeout: 3 * time.Second}
	var lastErr error
	for try := 0; try < 24; try++ {
		info, err := fetchOpenCodeInfo(client, endpoint, pw)
		if err != nil {
			lastErr = err
		}
		if match := opencodeVersion.FindStringSubmatch(info); match != nil {
			return openCodeGuestURL(info, ports.AgentVM), nil
		}
		if try < 23 {
			opencodeSleep(2500 * time.Millisecond)
		}
	}
	msg := fmt.Sprintf("ERROR: OpenCode did not answer on the guest agent port %d; check 'systemctl status opencode' and /home/agent/.local/state/opencode/opencode.log", ports.AgentVM)
	if lastErr != nil {
		return "", fmt.Errorf("%s: %w", msg, lastErr)
	}
	return "", errors.New(msg)
}

func fetchOpenCodeInfo(client *http.Client, endpoint, pw string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth("opencode", pw)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	// Bash's curl -s has no -f: a 401 body is still scanned for "version",
	// so keep the body alongside the status error and let the caller decide.
	if resp.StatusCode != http.StatusOK {
		return string(body), fmt.Errorf("GET %s: %s", endpoint, resp.Status)
	}
	return string(body), nil
}

func openCodeGuestURL(info string, agentVMPort int) string {
	match := opencodeURLs.FindStringSubmatch(info)
	if match == nil {
		return fmt.Sprintf("http://vm.address:%d", agentVMPort)
	}
	var fallback string
	for _, raw := range strings.Split(match[1], ",") {
		u := strings.Trim(strings.TrimSpace(raw), `"`)
		if u == "" {
			continue
		}
		if fallback == "" {
			fallback = u
		}
		if !strings.HasPrefix(u, "http://127") {
			return u
		}
	}
	if fallback != "" {
		return fallback
	}
	return fmt.Sprintf("http://vm.address:%d", agentVMPort)
}
