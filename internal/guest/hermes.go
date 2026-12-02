package guest

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// hermesBuildInfoPath is where the golden image's build stamps the agent's PM
// interpreter and checkout; re-deriving those at run time would read PM
// internals the image, not this control plane, owns.
const hermesBuildInfoPath = "/etc/hermes/build-info"

// hermesSleep is the seam used by readiness tests; production waits between
// probes exactly as bash's wait_for_hermes does.
var hermesSleep = time.Sleep

// ErrNoBuildInfo means the system image was built without a Hermes agent
// record, so the web UI cannot be started with the interpreter it needs.
var ErrNoBuildInfo = errors.New("the golden image has no Hermes build record. Rebuild the system image.")

// ReadHermesBuildInfo reads the two keys with the same quiet sed calls as bash.
// The remote `|| true` keeps a missing file from looking like an SSH failure.
func ReadHermesBuildInfo(r Runner) (agentPython, agentDir string, err error) {
	read := func(key string) string {
		if r == nil {
			return ""
		}
		cmd := fmt.Sprintf("sed -n 's/^%s=//p' %s 2>/dev/null || true", key, hermesBuildInfoPath)
		out, execErr := r.Exec("root", cmd, true)
		if execErr != nil {
			return ""
		}
		return parsedValue(out)
	}
	agentPython = read("agent_python")
	agentDir = read("agent_dir")
	if agentPython == "" || agentDir == "" {
		return "", "", fmt.Errorf("ERROR: %s: %w", hermesBuildInfoPath, ErrNoBuildInfo)
	}
	return agentPython, agentDir, nil
}

// HermesConfigPatchPy renders the Python patch of bash's
// hermes_config_patch_text plus this daemon's web browse block. It updates
// the baked config.yaml in place: model routing points at the in-VM LLM
// proxy and the built-in memory stores are switched on. The web block is
// owned by the daemon: a non-empty webProvider sets web.backend,
// web.search_backend and web.extract_backend to the provider id (per-
// capability keys plus the shared one, so any hermes read path sees it); an
// empty one pops exactly those three keys, and the web block itself once it
// has gone empty (including a dangling empty or null block). Every other
// setting stays untouched.
func HermesConfigPatchPy(model, webProvider string) string {
	// The provider id lands in the python source as a JSON string literal:
	// json.Marshal supplies the quotes and every escape, and JSON's quoted
	// string syntax is a valid Python string literal, so the render is
	// unconditionally quote-safe instead of raw-interpolated. Belt — the
	// API already pins a stored provider to a catalog id (validateAddons);
	// this keeps any other caller from breaking the script (and the output
	// for the real ids, "" and the catalog rows, is byte-identical to the
	// old "%s" form). json.Marshal cannot fail for a plain string.
	provider, _ := json.Marshal(webProvider)
	return fmt.Sprintf(`import sys, yaml
path = sys.argv[1]
try:
    cfg = yaml.safe_load(open(path)) or {}
except (OSError, ValueError):
    cfg = {}
if not isinstance(cfg, dict):
    cfg = {}
model_cfg = cfg.get("model")
if not isinstance(model_cfg, dict):
    model_cfg = cfg["model"] = {}
model_cfg.update({"default": "%s", "provider": "custom",
                  "base_url": "http://10.0.2.100:11434/v1"})
mem = cfg.get("memory")
if not isinstance(mem, dict):
    mem = cfg["memory"] = {}
mem.setdefault("memory_enabled", True)
mem.setdefault("user_profile_enabled", True)
web = %s
if web:
    web_cfg = cfg.get("web")
    if not isinstance(web_cfg, dict):
        web_cfg = cfg["web"] = {}
    web_cfg.update({"backend": web, "search_backend": web,
                    "extract_backend": web})
else:
    web_cfg = cfg.get("web")
    if isinstance(web_cfg, dict):
        for owned in ("backend", "search_backend", "extract_backend"):
            web_cfg.pop(owned, None)
    if web_cfg is None or web_cfg == {}:
        cfg.pop("web", None)
yaml.safe_dump(cfg, open(path, "w"), sort_keys=False)
`, model, string(provider))
}

// HermesWebuiEnvText renders the root-owned env file of bash's
// hermes_webui_env_text. systemd reads the password before dropping
// privileges. It is the HERMES_PASSWORD of the host settings file; the web UI
// sign-in user is 'admin', as documented in that file's comment. An empty LLM
// key becomes "local" (bash's ${LLM_API_KEY:-local}).
func HermesWebuiEnvText(model, agentPython string, ports sandbox.Ports, e *sandbox.Env) string {
	pw, apiKey := "", ""
	if e != nil {
		pw, apiKey = e.HermesPassword, e.LLMAPIKey
	}
	if apiKey == "" {
		apiKey = "local"
	}
	return fmt.Sprintf(`HERMES_WEBUI_HOST=0.0.0.0
HERMES_WEBUI_PORT=%d
HERMES_WEBUI_PASSWORD=%s
HERMES_HOME=/home/agent/.hermes
HERMES_WEBUI_AGENT_DIR=/home/agent/.hermes/hermes-agent
HERMES_WEBUI_PYTHON=%s
HERMES_INFERENCE_MODEL=%s
OPENAI_API_KEY=%s
OPENAI_BASE_URL=http://10.0.2.100:11434/v1
`, ports.AgentVM, pw, agentPython, model, apiKey)
}

// HermesUnit renders the systemd unit of bash's hermes_unit_text. ExecStart
// uses the interpreter stamped into the image's build-info, not a guessed
// in-tree venv.
func HermesUnit(agentPython string) string {
	return fmt.Sprintf(`[Unit]
Description=Hermes Agent web UI (agent-sandbox)
After=network-online.target docker.service
Wants=docker.service

[Service]
Type=simple
User=agent
Group=agent
WorkingDirectory=/home/agent
Environment=HOME=/home/agent
EnvironmentFile=/etc/hermes/webui.env
ExecStart=%s /opt/hermes-webui/server.py
Restart=always
RestartSec=2
StandardOutput=append:/home/agent/.local/state/hermes-webui/webui.log
StandardError=append:/home/agent/.local/state/hermes-webui/webui.err
# Same hardening set as opencode.service; see the note there.
ProtectSystem=full
ProtectKernelTunables=yes
ProtectKernelLogs=yes
PrivateTmp=yes
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
`, agentPython)
}

// hermesInstallChain mirrors the single non-echoed root Exec in bash's
// start_hermes. Newlines are removed by Runner.Exec just as bash's _ssh does;
// the placeholders keep the three base64 blobs and the interpreter distinct.
const hermesInstallChain = `install -d -m 0755 /etc/hermes
&& ( umask 077; printf '%s' '__ENV_B64__' | base64 -d > /etc/hermes/webui.env )
&& chmod 0600 /etc/hermes/webui.env
&& mkdir -p /home/agent/.local/state/hermes-webui
&& chown -R agent:agent /home/agent/.local /home/agent/.local/state /home/agent/.local/state/hermes-webui
&& printf '%s' '__CONFIG_B64__' | base64 -d | '__AGENT_PYTHON__' - '/home/agent/.hermes/config.yaml'
&& chown agent:agent /home/agent/.hermes/config.yaml
&& printf '%s' '__UNIT_B64__' | base64 -d > /etc/systemd/system/hermes-webui.service
&& chmod 0644 /etc/systemd/system/hermes-webui.service
&& systemctl daemon-reload
&& systemctl enable hermes-webui
&& systemctl restart hermes-webui
&& sync`

// StartHermes is the orchestrator's StartAgent payload. It reads the image's
// build record first, releases and verifies the other agent, installs Hermes
// in one quiet Exec chain (the env and credentials are base64-encoded, never
// passed to an echoed command), then waits for the service to answer. The
// config patch is piped to the agent's own Python (as root, no script left on
// disk) with the baked config.yaml as argv[1], exactly as in bash. The web
// add-on drives the config.yaml web block: enabled embeds the provider id,
// anything else (missing, disabled, or an enabled add-on without a provider)
// renders the off script that pops the keys — a disabled add-on never leaves
// a working web tool behind.
func StartHermes(r Runner, ports sandbox.Ports, model string, e *sandbox.Env, web sandbox.Addon) error {
	agentPython, _, err := ReadHermesBuildInfo(r)
	if err != nil {
		return err
	}
	DisableIdle(r, "opencode")
	if err := EnsureAgentDown(r, "opencode"); err != nil {
		return err
	}
	webProvider := ""
	if web.Enabled {
		webProvider = web.Provider
	}
	encode := func(s string) string {
		return base64.StdEncoding.EncodeToString([]byte(s))
	}
	cmd := strings.NewReplacer(
		"__ENV_B64__", encode(HermesWebuiEnvText(model, agentPython, ports, e)),
		"__CONFIG_B64__", encode(HermesConfigPatchPy(model, webProvider)),
		"__AGENT_PYTHON__", agentPython,
		"__UNIT_B64__", encode(HermesUnit(agentPython)),
	).Replace(hermesInstallChain)
	if _, err := r.Exec("root", cmd, true); err != nil {
		return fmt.Errorf("ERROR: could not install the Hermes web UI service in the VM: %w", err)
	}
	return WaitHermes(ports)
}

// WaitHermes polls the unauthenticated /health endpoint at most 30 times,
// 2.5 s apart (3 s per request), as bash's wait_for_hermes does. On failure it
// names the unit and guest log paths needed for diagnosis.
func WaitHermes(ports sandbox.Ports) error {
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/health", ports.AgentWeb)
	client := &http.Client{Timeout: 3 * time.Second}
	var lastErr error
	for try := 0; try < 30; try++ {
		resp, err := client.Get(endpoint)
		if err != nil {
			lastErr = err
		} else {
			_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && readErr == nil {
				return nil
			}
			if resp.StatusCode != http.StatusOK {
				lastErr = fmt.Errorf("GET %s: %s", endpoint, resp.Status)
			}
			if readErr != nil {
				lastErr = readErr
			}
		}
		if try < 29 {
			hermesSleep(2500 * time.Millisecond)
		}
	}
	msg := fmt.Sprintf("ERROR: the Hermes web UI did not answer on port %d; check 'systemctl status hermes-webui', 'journalctl -u hermes-webui -n 40 --no-pager' and /home/agent/.local/state/hermes-webui/webui.log, /home/agent/.local/state/hermes-webui/webui.err", ports.AgentWeb)
	if lastErr != nil {
		return fmt.Errorf("%s: %w", msg, lastErr)
	}
	return errors.New(msg)
}
