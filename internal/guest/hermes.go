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
// owned by the daemon: webOn sets web.backend, web.search_backend and
// web.extract_backend to this appliance's own plugin id (per-capability keys
// plus the shared one, so any hermes read path sees it) and adds that id to
// the plugins.enabled allow-list hermes requires to load a user plugin at
// all; webOff pops exactly those three web keys, the web block itself once it
// has gone empty (including a dangling empty or null block), and the id from
// plugins.enabled — every other key, and every other enabled plugin, stays
// exactly where the user put it.
func HermesConfigPatchPy(model string, webOn bool) string {
	// Both the plugin id and the off sentinel land in the python source as
	// JSON string literals: json.Marshal supplies the quotes and every
	// escape, and JSON's quoted string syntax is a valid Python string
	// literal, so the render is unconditionally quote-safe instead of
	// raw-interpolated (the belt the provider era needed — an id from
	// settings could carry a quote and a backslash; the raw-interpolation
	// cut would end the literal early and die on a python SyntaxError).
	// json.Marshal cannot fail for a plain string.
	webID := ""
	if webOn {
		webID = hermesPluginName
	}
	web, _ := json.Marshal(webID)
	plugin, _ := json.Marshal(hermesPluginName)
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
plugin = %s
if web:
    web_cfg = cfg.get("web")
    if not isinstance(web_cfg, dict):
        web_cfg = cfg["web"] = {}
    web_cfg.update({"backend": web, "search_backend": web,
                    "extract_backend": web})
    plugins = cfg.get("plugins")
    if not isinstance(plugins, dict):
        plugins = cfg["plugins"] = {}
    enabled = plugins.get("enabled")
    if not isinstance(enabled, list):
        enabled = plugins["enabled"] = []
    if web not in enabled:
        enabled.append(web)
else:
    web_cfg = cfg.get("web")
    if isinstance(web_cfg, dict):
        for owned in ("backend", "search_backend", "extract_backend"):
            web_cfg.pop(owned, None)
    if web_cfg is None or web_cfg == {}:
        cfg.pop("web", None)
    plugins = cfg.get("plugins")
    if isinstance(plugins, dict):
        enabled = plugins.get("enabled")
        if isinstance(enabled, list):
            plugins["enabled"] = [one for one in enabled if one != plugin]
yaml.safe_dump(cfg, open(path, "w"), sort_keys=False)
`, model, string(web), string(plugin))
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

// The asb web backend, as the boot installs it. Hermes discovers a user
// plugin as a flat directory holding plugin.yaml plus __init__.py
// (hermes_cli/plugins_loader.py loads that ONE file as hermes_plugins.<dir>),
// opts it in through the plugins.enabled allow-list, and routes to it by
// web.search_backend / web.extract_backend / web.backend — so the daemon
// writes the two files, patches those keys, and removes the whole directory
// when the add-on is off.
const (
	hermesPluginName   = "asb"
	hermesPluginDir    = "/home/agent/.hermes/plugins/asb"
	hermesAgentEnvPath = "/home/agent/.hermes/.env"
	// webPipeURLEnvName is the endpoint the plugin reads through hermes' own
	// get_provider_env (os.environ, then this agent-owned .env). It never
	// lands in /etc/hermes/webui.env: that file is the web UI's, and the web
	// half of the boot stays in the plugin dir, config.yaml and this .env.
	webPipeURLEnvName = "ASB_WEB_URL"
)

// webPipeURLEnvText is the .env line naming the pinned in-guest pipe
// endpoint, spelled for printf (the trailing backslash-n is its own).
const webPipeURLEnvText = webPipeURLEnvName + "=" + webPipeGuestURL + `\n`

// HermesAsbPluginYAML is the plugin.yaml of the flat user plugin: kind
// backend plus hermes' own web backend declaration, no dependencies to
// install (the plugin below is stdlib-only).
const HermesAsbPluginYAML = `name: asb
version: 1.0.0
description: "AgentSandbox web pipe — search + page read via the appliance's SearXNG/reader services."
author: agent-sandbox
kind: backend
provides_web_providers:
  - asb
`

// HermesAsbPluginPy is the plugin's __init__.py: the provider class lives in
// THIS file, because the loader imports one file per plugin directory
// (hermes_plugins.<dir> from __init__.py) and a second module would be an
// import that has to resolve across the loader's namespace — the single-file
// shape removes that gamble.
//
// The class implements the pinned v0.23.5 WebSearchProvider ABC (abstract
// name/is_available, supports_extract must be overridden to True, search
// answers {"success","data":{"web":[titled rows]}}, extract answers one row
// per URL with an "error" key on failure). The wire shapes are copied here on
// purpose: importing plugins.web._common would tie an appliance-owned file to
// hermes' bundle internals.
const HermesAsbPluginPy = `"""asb: the agent-sandbox web pipe as this Hermes' web backend.

One backend, both capabilities. web_search goes to the appliance's own pipe
(GET /search, answered by this sandbox's SearXNG); a page read goes to the
same pipe (POST /fetch), which admits the URL first — the guest holds no URL
guard of its own. Stdlib only: the pipe, not this plugin, decides what may be
fetched.

Env: ASB_WEB_URL, the pinned in-guest endpoint of this sandbox's pipe. The
boot writes it into ~/.hermes/.env; with no such line (a web-off boot) the
backend reports itself unavailable and hermes never routes to it.
"""

from __future__ import annotations

import json
import logging
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, List, Optional

from agent.web_search_provider import WebSearchProvider, get_provider_env

logger = logging.getLogger(__name__)

ENV_VAR = "ASB_WEB_URL"
SEARCH_PATH = "/search"
FETCH_PATH = "/fetch"

# The pipe caps one request (its tor->direct->wayback ladder) at 60 s; this
# client gives up a little earlier so a stuck pipe lands as an honest error
# row instead of a hung tool call.
PIPE_TIMEOUT = 55


def pipe_base() -> str:
    """The pipe endpoint, or "" when this Hermes was never booted with web.

    It never raises: hermes calls is_available on every tools view, and the
    config layer's secret-scope errors must read as "no endpoint configured"
    (the same outcome as any provider whose key is missing), not as a crash in
    a paint path.
    """
    try:
        return get_provider_env(ENV_VAR).rstrip("/")
    except Exception:
        return ""


# --- Wire shapes: self-contained copies of the bundle's _common helpers.
# The pinned contract is the dict, not the import.
def search_ok(web_results: List[Dict[str, Any]]) -> Dict[str, Any]:
    return {"success": True, "data": {"web": web_results}}


def search_fail(error: str) -> Dict[str, Any]:
    return {"success": False, "error": error}


def title_hit(title: str, url: str, description: str, position: int) -> Dict[str, Any]:
    """Title-first row: the historical wire shape of the bundle's
    metasearch providers, key order included."""
    return {"title": title, "url": url, "description": description, "position": position}


def document(url: str, title: str, content: str) -> Dict[str, Any]:
    """Successful extract entry; raw_content mirrors content."""
    return {
        "url": url, "title": title, "content": content, "raw_content": content,
        "metadata": {"sourceURL": url, "title": title},
    }


def page_error(url: str, error: str) -> Dict[str, Any]:
    return {"url": url, "title": "", "content": "", "error": error}


def pipe_reply(url: str, payload: Optional[Dict[str, Any]], label: str):
    """One pipe call: (reply, None) on success, (None, message) on failure.

    The pipe answers HTTP 200 with either its payload or {"error": ...}, so an
    admission refusal's own sentence is what reaches the model — the verdict is
    the pipe's, and this plugin must not reword or second-guess it. A
    transport fault is worded here too: per the ABC, extract never raises.
    """
    body = None
    headers = {"Accept": "application/json"}
    if payload is not None:
        body = json.dumps(payload).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=body, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=PIPE_TIMEOUT) as resp:
            raw = resp.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as exc:
        logger.warning("asb %s: HTTP %s", label, exc.code)
        return None, "the web pipe answered HTTP %s" % (exc.code,)
    except Exception as exc:
        logger.warning("asb %s: %s", label, exc)
        return None, "the web pipe is unreachable: %s" % (exc,)
    try:
        reply = json.loads(raw)
    except ValueError:
        return None, "the web pipe answered unparseable JSON"
    if not isinstance(reply, dict):
        return None, "the web pipe answered a reply that is not an object"
    if reply.get("error"):
        return None, str(reply.get("error"))
    return reply, None


class AsbPipeProvider(WebSearchProvider):
    """Search + page read through the appliance's self-hosted web pipe."""

    NAME = "asb"
    DISPLAY_NAME = "Web pipe (self-hosted)"
    KEY_ENV = ENV_VAR

    name = property(lambda self: self.NAME)
    display_name = property(lambda self: self.DISPLAY_NAME)

    def is_available(self) -> bool:
        """Cheap check, no network: hermes paints it on every tools view."""
        return bool(pipe_base())

    def supports_search(self) -> bool:
        return True

    def supports_extract(self) -> bool:
        return True

    def search(self, query: str, limit: int = 5) -> Dict[str, Any]:
        base = pipe_base()
        if not base:
            return search_fail("%s is not set" % ENV_VAR)
        url = base + SEARCH_PATH + "?" + urllib.parse.urlencode({"q": query})
        reply, failure = pipe_reply(url, None, "search")
        if failure is not None:
            return search_fail(failure)
        rows = reply.get("results")
        rows = [row for row in rows if isinstance(row, dict)] if isinstance(rows, list) else []
        try:
            cap = max(1, int(limit))
        except (TypeError, ValueError):
            cap = 5
        # The pipe's own order is kept: it is the order the fetch ledger was
        # recorded in, and the pipe already caps what the guest may see.
        web_results = [
            title_hit(str(row.get("title", "")), str(row.get("url", "")),
                      str(row.get("content", "")), i + 1)
            for i, row in enumerate(rows[:cap])
        ]
        logger.info("asb search '%s': %d results", query, len(web_results))
        return search_ok(web_results)

    def extract(self, urls: List[str], **kwargs: Any) -> List[Dict[str, Any]]:
        """One POST /fetch per URL, the pipe's admission verdict riding in the
        same body-driven contract. Unknown kwargs (format, include_raw,
        max_chars) are ignored on purpose: the pipe does its own extraction."""
        base = pipe_base()
        out: List[Dict[str, Any]] = []
        for url in urls or []:
            if not base:
                out.append(page_error(url, "%s is not set" % ENV_VAR))
                continue
            reply, failure = pipe_reply(base + FETCH_PATH, {"url": url}, "fetch")
            if failure is not None:
                out.append(page_error(url, failure))
                continue
            title = str(reply.get("title") or "") or url
            text = str(reply.get("text") or "")
            if reply.get("stale"):
                text = "[archive snapshot: the live page was not reachable]\n" + text
            out.append(document(url, title, text))
        return out


def _read_page_tool(args: Any = None, **kwargs: Any) -> str:
    """The pipe's page read, exposed as a dedicated tool. One document()/
    page_error() row, JSON-stringified — the tool wrapper has no exception
    path, so this never raises.

    Calling convention is the bundle's plugin contract (pinned at v0.23.5,
    tools/registry.py: handler(args, **context_kwargs)) — the model's
    arguments arrive as one positional dict, NOT as keywords; the found live
    by the real-model smoke: a url= keyword signature bound the dict to url
    and the pipe received its repr. Accepts the dict positionally (the
    contract), a bare URL string, or a url= keyword (direct calls, e.g.
    tests) alike.
    """
    if isinstance(args, dict):
        target = str(args.get("url", "")).strip()
    elif isinstance(args, str):
        target = args.strip()
    else:
        target = ""
    if not target:
        target = str(kwargs.get("url", "")).strip()
    if not target:
        return json.dumps(page_error(str(args or ""), "url is required"), ensure_ascii=False)
    row = AsbPipeProvider().extract([target])[0]
    return json.dumps(row, ensure_ascii=False)


def register(ctx) -> None:
    ctx.register_web_search_provider(AsbPipeProvider())
    # The dedicated page reader. Hermes core's built-in extractor runs its own
    # URL guard (async_is_safe_url) BEFORE routing to any backend: on a
    # model-only or sites-restricted sandbox the guest has no network that can
    # resolve a public name, so the guard fail-closes ("Blocked: URL targets a
    # private or internal network address" — found live by the real-model
    # smoke) and never reaches this provider. This tool skips that check:
    # authorization is the pipe's admission (§6), not a local resolution
    # attempt. check_fn hides the tool entirely when the pipe is not
    # configured (web-off boots).
    ctx.register_tool(
        name="asb_web_read",
        toolset="web",
        schema={
            "type": "object",
            "properties": {
                "url": {
                    "type": "string",
                    "description": (
                        "The page to read. It must have appeared in this "
                        "sandbox's recent web_search results (or be one of "
                        "the user's whitelisted sites)."
                    ),
                },
            },
            "required": ["url"],
        },
        handler=_read_page_tool,
        check_fn=lambda: bool(pipe_base()),
        description=(
            "Read the full text of a web page through the appliance's "
            "self-hosted privacy pipe (Tor-first fetch). Only pages returned "
            "by this sandbox's recent web_search (or the user's whitelisted "
            "sites) can be read. On these appliances this is the page reader "
            "that works: the built-in web extractor has no network of its own "
            "and refuses pages from sandboxes without full internet."
        ),
    )
`

// b64Write is the house idiom for putting a generated guest file on disk from
// an Exec chain: the payload rides base64-encoded (never echoed, never
// shell-escaped) under a 077 umask, and the mode/owner are set after.
func b64Write(marker, path string) string {
	return fmt.Sprintf(" && ( umask 077; printf '%%s' '%s' | base64 -d > %s )", marker, path)
}

// hermesWebOnStep writes the two plugin files (before the service restart
// below, so the first boot of the unit already sees the backend), and upserts
// the pipe endpoint into the agent's own .env: touch-tolerant, grep-guarded
// so a re-boot never grows the file, and chowned to the agent afterwards
// because the write above runs as root.
var hermesWebOnStep = " && mkdir -p " + hermesPluginDir +
	b64Write("__PLUGIN_YAML_B64__", hermesPluginDir+"/plugin.yaml") +
	b64Write("__PLUGIN_PY_B64__", hermesPluginDir+"/__init__.py") +
	" && chmod 0644 " + hermesPluginDir + "/plugin.yaml " + hermesPluginDir + "/__init__.py" +
	" && chown -R agent:agent " + hermesPluginDir +
	" && ( touch " + hermesAgentEnvPath +
	" && grep -q '^" + webPipeURLEnvName + "=' " + hermesAgentEnvPath +
	" || printf '" + webPipeURLEnvText + "' >> " + hermesAgentEnvPath +
	" ) && chown agent:agent " + hermesAgentEnvPath

// hermesWebOffStep is off-means-off for the plugin half of the boot: the
// plugin directory is gone (so hermes cannot route to a dead endpoint) and
// the endpoint line is out of the agent's .env. The delete is failure-
// tolerant on purpose — a guest that never had web on has no .env line to
// delete, and rm -rf before it has already removed everything this daemon
// owns there — and the test -f guard keeps that case quiet.
var hermesWebOffStep = " && rm -rf " + hermesPluginDir +
	" && test -f " + hermesAgentEnvPath +
	" && sed -i '/^" + webPipeURLEnvName + "=/d' " + hermesAgentEnvPath + " || true"

// hermesInstallChain mirrors the single non-echoed root Exec in bash's
// start_hermes. Newlines are removed by Runner.Exec just as bash's _ssh does;
// the placeholders keep the base64 blobs and the interpreter distinct.
// __WEB_STEP__ carries the web browse half: with the add-on on it writes the
// asb plugin and the .env endpoint, with it off it removes both, so an off
// boot never leaves a working web tool behind.
const hermesInstallChain = `install -d -m 0755 /etc/hermes
&& ( umask 077; printf '%s' '__ENV_B64__' | base64 -d > /etc/hermes/webui.env )
&& chmod 0600 /etc/hermes/webui.env
&& mkdir -p /home/agent/.local/state/hermes-webui
&& chown -R agent:agent /home/agent/.local /home/agent/.local/state /home/agent/.local/state/hermes-webui
&& printf '%s' '__CONFIG_B64__' | base64 -d | '__AGENT_PYTHON__' - '/home/agent/.hermes/config.yaml'
&& chown agent:agent /home/agent/.hermes/config.yaml
__WEB_STEP__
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
// add-on drives the config.yaml web block plus the asb plugin dir and its
// endpoint line: an enabled row installs them, anything else (missing or
// disabled) renders the popping script and removes them — a disabled add-on
// never leaves a working web tool behind. No provider id enters this path:
// the plugin is the appliance's own, and admission lives in the pipe.
func StartHermes(r Runner, ports sandbox.Ports, model string, e *sandbox.Env, web sandbox.Addon) error {
	agentPython, _, err := ReadHermesBuildInfo(r)
	if err != nil {
		return err
	}
	DisableIdle(r, "opencode")
	if err := EnsureAgentDown(r, "opencode"); err != nil {
		return err
	}
	encode := func(s string) string {
		return base64.StdEncoding.EncodeToString([]byte(s))
	}
	webStep := hermesWebOffStep
	if web.Enabled {
		webStep = strings.NewReplacer(
			"__PLUGIN_YAML_B64__", encode(HermesAsbPluginYAML),
			"__PLUGIN_PY_B64__", encode(HermesAsbPluginPy),
		).Replace(hermesWebOnStep)
	}
	cmd := strings.NewReplacer(
		"__ENV_B64__", encode(HermesWebuiEnvText(model, agentPython, ports, e)),
		"__CONFIG_B64__", encode(HermesConfigPatchPy(model, web.Enabled)),
		"__AGENT_PYTHON__", agentPython,
		"__UNIT_B64__", encode(HermesUnit(agentPython)),
		"__WEB_STEP__", webStep,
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
