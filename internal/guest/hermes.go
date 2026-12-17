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
// owned by the daemon in BOTH add-on states, and the single-tool era keeps
// it that way:
//
//   - The four owned web keys (backend, search_backend, extract_backend and
//     keyless_fallback) are popped whether the add-on is on or off (an older
//     boot's rows would otherwise linger).
//   - webOn sets web.keyless_fallback: false: at the pinned v0.23.5 the
//     keyless free tier (anonymous parallel/exa tiers) is what lights
//     hermes' built-in web_search/web_extract up on a keyless guest, and on
//     an appliance sandbox those built-ins can only ever fail (no guest
//     egress) or bypass the pipe — the decoy this era removes. With the tier
//     off and no provider registered, check_web_api_key is False and both
//     built-ins stay dark; the plugin's override then makes the appliance's
//     one web tool the only web surface the model sees.
//   - The plugin's own opt-ins live under plugins: webOn appends the plugin
//     id to plugins.enabled (that is what loads the plugin at all) and sets
//     plugins.entries.<id>.allow_tool_override: true (the override of the
//     built-in web_search name needs it; register_tool fail-closes without
//     it). webOff removes exactly that row and the id.
//
// Every other key, and every other enabled plugin, stays exactly where the
// user put it.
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
owned = ("backend", "search_backend", "extract_backend", "keyless_fallback")
web_cfg = cfg.get("web")
if isinstance(web_cfg, dict):
    for key in owned:
        web_cfg.pop(key, None)
if web:
    if isinstance(web_cfg, dict):
        web_cfg["keyless_fallback"] = False
    elif web_cfg is None:
        web_cfg = cfg["web"] = {"keyless_fallback": False}
    # a malformed scalar web block is left alone (ownership precision): the
    # owned keys are absent from it either way
    plugins = cfg.get("plugins")
    if not isinstance(plugins, dict):
        plugins = cfg["plugins"] = {}
    enabled = plugins.get("enabled")
    if not isinstance(enabled, list):
        enabled = plugins["enabled"] = []
    if web not in enabled:
        enabled.append(web)
    entries = plugins.get("entries")
    if not isinstance(entries, dict):
        entries = plugins["entries"] = {}
    row = entries.get(web)
    if not isinstance(row, dict):
        row = entries[web] = {}
    row["allow_tool_override"] = True
else:
    plugins = cfg.get("plugins")
    if isinstance(plugins, dict):
        enabled = plugins.get("enabled")
        if isinstance(enabled, list):
            plugins["enabled"] = [one for one in enabled if one != plugin]
        entries = plugins.get("entries")
        if isinstance(entries, dict):
            entries.pop(plugin, None)
            if not entries:
                plugins.pop("entries", None)
if web_cfg is None or web_cfg == {}:
    cfg.pop("web", None)
yaml.safe_dump(cfg, open(path, "w"), sort_keys=False)
`, model, string(web), string(plugin))
}

// HermesWebuiEnvText renders the root-owned env file of bash's
// hermes_webui_env_text. systemd reads the password before dropping
// privileges. It is the HERMES_PASSWORD of the host settings file; the web UI
// sign-in user is 'admin', as documented in that file's comment. An empty LLM
// key becomes "local" (bash's ${LLM_API_KEY:-local}). The password line is
// double-quoted by sandbox.SystemdEnvValue so any character an operator sets
// survives systemd's EnvironmentFile parser byte-for-byte.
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
`, ports.AgentVM, sandbox.SystemdEnvValue(pw), agentPython, model, apiKey)
}

// HermesUnit renders the systemd unit of bash's hermes_unit_text. ExecStart
// uses the interpreter stamped into the image's build-info, not a guessed
// in-tree venv. The checkout it serves is the build-time-vendored one
// (internal/build/hermes_vendor.go): the appliance's browser air-gap and
// framed assistant UI require it to make zero off-origin requests.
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

// The asb web plugin, as the boot installs it. Hermes discovers a user
// plugin as a flat directory holding plugin.yaml plus __init__.py
// (hermes_cli/plugins_loader.py loads that ONE file as hermes_plugins.<dir>)
// and opts it in through the plugins.enabled allow-list; the daemon writes
// the two files plus the config.yaml opt-in rows and removes the whole
// directory when the add-on is off. The single-tool era routes through no
// provider: the plugin overrides the built-in web_search tool name with the
// appliance's own handler (the override opt-in row lives in the config
// patch), so the model's one DIRECT web tool is the pipe.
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
// backend, stdlib-only, no dependencies. The single-tool era declares NO
// provides_web_providers row: the plugin registers no WebSearchProvider any
// more (a registered provider is what lights hermes' built-in web_search /
// web_extract up, and the built-in extractor's URL guard fail-closes on a
// sandbox without full internet), so the honest manifest declares nothing.
// The field is pure metadata at v0.23.5 (no runtime consumer outside the
// manifest parser), so dropping it changes no load behaviour.
const HermesAsbPluginYAML = `name: asb
version: 2.0.0
description: "AgentSandbox web pipe — one web tool (search + page read) via the appliance's SearXNG/reader services."
author: agent-sandbox
kind: backend
`

// HermesAsbPluginPy is the plugin's __init__.py: the tool lives in THIS
// file, because the loader imports one file per plugin directory
// (hermes_plugins.<dir> from __init__.py) and a second module would be an
// import that has to resolve across the loader's namespace — the single-file
// shape removes that gamble.
//
// ONE tool, the whole web surface, under the built-in web_search name:
// query searches, url reads a page a search returned — the same one-tool
// flow the OpenCode helper exposes, so both agents teach the model the
// identical story. The name is the built-in's on purpose: at the pinned
// v0.23.5 a plugin tool in a non-GUI toolset lands in the DEFERRED catalog
// (tool_search before use) while the built-ins are core and always direct,
// so a deferred appliance tool loses to the decoys every time. Overriding
// the built-in name (the daemon's config patch grants the opt-in row and
// turns the keyless cloud tier off, which is what otherwise lights the
// built-ins up on a keyless guest) makes the appliance handler the one
// DIRECT web tool; the built-in web_extract stays dark with the gate False,
// and its fail-closing URL guard (async_is_safe_url — "Blocked: URL targets
// a private or internal network address", found live by the real-model
// smoke) never enters the picture. Deliberately NOT a WebSearchProvider: a
// registered provider is what lights the built-ins up (check_web_api_key
// probes it).
//
// Stdlib only, and no hermes-internal imports either: the plugin loads from
// its own file, so it imports nowhere but the standard library (the e2e can
// drive it directly) and cannot break with a bundle refactor. The pipe's
// wire shapes are self-contained copies on purpose: importing bundle
// internals would tie an appliance-owned file to a third party's module
// graph. Authorization stays 100% server-side — the pipe decides every fetch
// (§6 admission), and this plugin holds no URL guard of its own.
const HermesAsbPluginPy = `"""asb: the agent-sandbox web pipe as this Hermes' one web tool.

One tool, the whole flow: pass query to search, pass url to read a page a
search returned — search first, then read, and the appliance only reads pages
its own searches returned. Both legs go to the appliance's own web pipe (the
pinned in-guest endpoint below); the pipe runs the search, then admits or
refuses every page read, so this plugin holds no provider, no key and no URL
guard. The tool takes the built-in web_search name on purpose (override): a
plugin tool in a non-GUI toolset would otherwise sit in hermes' deferred
catalog while the built-ins stay direct — the decoys win. The daemon's config
patch grants the override opt-in and switches the keyless cloud tier off, so
the built-ins stay dark and this is the model's one web tool.

Stdlib only, no hermes-internal imports: the file loads on its own.

Env: ASB_WEB_URL, the pinned in-guest endpoint of this sandbox's pipe. The
boot writes it into ~/.hermes/.env; with no such line (a web-off boot) the
tool hides itself (check_fn) and never reaches the model.
"""

from __future__ import annotations

import json
import logging
import os
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

logger = logging.getLogger(__name__)

ENV_VAR = "ASB_WEB_URL"
SEARCH_PATH = "/search"
FETCH_PATH = "/fetch"

# The pipe caps one request (its tor->direct->wayback ladder) at 60 s; this
# client gives up a little earlier so a stuck pipe lands as an honest error
# text instead of a hung tool call.
PIPE_TIMEOUT = 55

MAX_TEXT = 200000

# The one tool's contract, taught where the model reads it — the same text
# the OpenCode helper carries, so both agents tell the model one story.
TOOL_DESCRIPTION = (
    "Search the web and read pages. This is the sandbox's one web tool, "
    "and the flow is always: search first, then read. Step 1: pass query "
    "(search terms) and you get numbered results of title, URL and "
    "snippet. Step 2: pass url — the exact URL of a page one of your "
    "searches returned — and you get that page's full text. The appliance "
    "refuses to read any page your own searches did not return, so never "
    "guess or retype a URL from memory, and never answer from memory."
)

QUERY_DESCRIPTION = (
    "Search terms. Use this FIRST to find pages; the result lists numbered "
    "titles, URLs and snippets."
)

URL_DESCRIPTION = (
    "The exact http(s) URL of the page to read in full. Only URLs your own "
    "searches returned can be read — copy the URL from a search result."
)

NO_INPUT_TEXT = (
    "web_search needs one input: pass query (search terms) to search the "
    "web, or url (the exact URL of a page a search returned) to read it. "
    "Search first, then read."
)


def pipe_base() -> str:
    """The pipe endpoint, or "" when this Hermes was never booted with web.

    Environment first, then the agent-owned ~/.hermes/.env the boot writes —
    the same order hermes' own get_provider_env uses, restated in stdlib so
    this file imports nowhere but the standard library. It never raises:
    hermes calls check_fn on every tools view, and a missing file must read
    as "no endpoint configured", not as a crash in a paint path.
    """
    value = (os.environ.get(ENV_VAR) or "").strip()
    if value:
        return value.rstrip("/")
    try:
        path = os.path.join(os.path.expanduser("~"), ".hermes", ".env")
        with open(path, "r", encoding="utf-8") as handle:
            for line in handle:
                line = line.strip()
                if line.startswith(ENV_VAR + "="):
                    return line[len(ENV_VAR) + 1:].strip().rstrip("/")
    except OSError:
        pass
    return ""


class PipeError(Exception):
    """A web pipe failure, already worded for the model. An admission
    refusal's sentence is carried verbatim."""


def pipe_reply(url: str, payload: Any, label: str) -> dict:
    """One pipe call, returning the decoded JSON object. The pipe answers
    HTTP 200 with either its payload or {"error": ...}; an error body, an
    unreachable listener and an unparseable reply all become a PipeError.
    The verdict is the pipe's, and this plugin must not reword it."""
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
        raise PipeError("%s: the web pipe answered HTTP %s" % (label, exc.code))
    except Exception as exc:
        raise PipeError("%s: the web pipe is unreachable: %s" % (label, exc))
    try:
        reply = json.loads(raw)
    except ValueError:
        raise PipeError("%s: the web pipe answered unparseable JSON" % label)
    if not isinstance(reply, dict):
        raise PipeError("%s: the web pipe answered a reply that is not an object" % label)
    if reply.get("error"):
        raise PipeError(str(reply.get("error")))
    return reply


def clamp(text: str) -> str:
    if len(text) > MAX_TEXT:
        text = text[:MAX_TEXT] + "\n[truncated]"
    return text


def one_line(text: Any) -> str:
    return " ".join(str(text or "").split())


def search_text(rows: list) -> str:
    """The pipe's result rows as numbered text: title, URL, snippet, under
    a header that teaches the next step at the moment it matters — the same
    shape the OpenCode helper answers. The order is the pipe's own, which is
    also the order the fetch ledger saw."""
    lines = []
    for i, row in enumerate(rows, 1):
        row = row if isinstance(row, dict) else {}
        lines.append("%d. %s\n   %s\n   %s" % (
            i, one_line(row.get("title")), str(row.get("url") or "").strip(),
            one_line(row.get("content"))))
    if not lines:
        return ("the web pipe returned no results for that query — try "
                "different search terms")
    return ("Search results — to read a page, call this tool again with "
            "that page's url. This tool is this sandbox's only web path: "
            "fetching a page with any other tool or code will fail, so do "
            "not try.\n" + "\n".join(lines))


def web_search(query: str) -> str:
    base = pipe_base()
    if not base:
        return "%s is not set: this sandbox has no web pipe" % ENV_VAR
    url = base + SEARCH_PATH + "?" + urllib.parse.urlencode({"q": query})
    reply = pipe_reply(url, None, "web search")
    rows = reply.get("results")
    rows = rows if isinstance(rows, list) else []
    logger.info("asb search '%s': %d results", query, len(rows))
    return clamp(search_text(rows))


def web_read(url: str) -> str:
    base = pipe_base()
    if not base:
        return "%s is not set: this sandbox has no web pipe" % ENV_VAR
    reply = pipe_reply(base + FETCH_PATH, {"url": url}, "web read")
    text = str(reply.get("text") or "")
    if not text:
        return "the web pipe returned no page text for that URL"
    note = ""
    if reply.get("stale"):
        note = "[archive snapshot: the live page was not reachable]\n"
    return clamp(note + text)


def _web_tool(args: Any = None, **kwargs: Any) -> str:
    """The one web tool's handler: url reads, query searches, neither
    teaches. The calling convention is the bundle's plugin contract (pinned
    at v0.23.5, tools/registry.py: handler(args, **context_kwargs)) — the
    model's arguments arrive as one positional dict, NOT as keywords; a
    bare URL string or url= keyword (direct calls, e.g. tests) is tolerated
    too. Never raises: the tool wrapper has no exception path."""
    url, query = "", ""
    if isinstance(args, dict):
        url = str(args.get("url") or "").strip()
        query = str(args.get("query") or "").strip()
    elif isinstance(args, str):
        url = args.strip()
    if not url:
        url = str(kwargs.get("url") or "").strip()
    if not query:
        query = str(kwargs.get("query") or "").strip()
    if url:
        try:
            return web_read(url)
        except Exception as exc:
            return "web failed: %s" % (exc,)
    if query:
        try:
            return web_search(query)
        except Exception as exc:
            return "web failed: %s" % (exc,)
    return NO_INPUT_TEXT


def register(ctx) -> None:
    # ONE tool, the whole web surface — and it takes the name of hermes'
    # built-in web_search on purpose. At the pinned v0.23.5 a plugin tool in
    # a non-GUI toolset lands in the DEFERRED catalog (the model has to
    # tool_search for it before it can use it), while the built-in
    # web_search/web_extract are core and always direct: the deferred tool
    # loses to the decoys every time. Overriding the built-in name makes the
    # appliance's handler the one DIRECT web tool; the daemon's config patch
    # grants the override opt-in and turns the keyless tier off, so the
    # built-in web_extract (and any built-in search path) stay dark and this
    # is the only web tool the model sees. toolset "web" keeps the toolset
    # grouping of the entry it replaces; check_fn hides the tool on a web-off
    # boot (the boot also removes this whole directory then). The override
    # raises unless the daemon wrote plugins.entries.asb.
    # allow_tool_override: true — fail-closed by hermes' own design.
    ctx.register_tool(
        name="web_search",
        toolset="web",
        schema={
            "type": "object",
            "properties": {
                "query": {"type": "string", "description": QUERY_DESCRIPTION},
                "url": {"type": "string", "description": URL_DESCRIPTION},
            },
        },
        handler=_web_tool,
        check_fn=lambda: bool(pipe_base()),
        description=TOOL_DESCRIPTION,
        override=True,
    )
`

// b64Write is the house idiom for putting a generated guest file on disk from
// an Exec chain: the payload rides base64-encoded (never echoed, never
// shell-escaped) under a 077 umask, and the mode/owner are set after.
func b64Write(marker, path string) string {
	return fmt.Sprintf(" && ( umask 077; printf '%%s' '%s' | base64 -d > %s )", marker, path)
}

// hermesWebOnStep writes the two plugin files (before the service restart
// below, so the first boot of the unit already sees the one web tool), and
// upserts the pipe endpoint into the agent's own .env: touch-tolerant,
// grep-guarded so a re-boot never grows the file, and chowned to the agent
// afterwards because the write above runs as root.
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
&& printf '%s' '__AGENTS_B64__' | base64 -d > /home/agent/AGENTS.md
&& chown agent:agent /home/agent/AGENTS.md
__WEB_STEP__
&& printf '%s' '__UNIT_B64__' | base64 -d > /etc/systemd/system/hermes-webui.service
&& chmod 0644 /etc/systemd/system/hermes-webui.service
&& systemctl daemon-reload
&& systemctl enable hermes-webui
&& systemctl restart hermes-webui
&& sync`

// StartHermes is the orchestrator's StartAgent payload. It reads the image's
// build record first, releases and verifies the other agent, installs Hermes in one quiet Exec
// chain (the env and credentials are base64-encoded, never passed to an
// echoed command), then waits for the service to answer. The config patch is
// piped to the agent's own Python (as root, no script left on disk) with the
// baked config.yaml as argv[1], exactly as in bash. The web add-on drives the
// asb plugin dir, its endpoint line, and the config.yaml web block: an enabled
// row installs the plugin and keeps the built-in web tools dark (the backend
// keys popped), anything else (missing or disabled) renders the popping script
// and removes the plugin — a disabled add-on never leaves a working web tool
// behind. No provider id enters this path: the plugin is the appliance's own
// one-tool surface, and admission lives in the pipe. The global instruction
// file is RenderNotice: /home/agent/AGENTS.md, the standing notice, the
// injected forward mapping when the box has forwards, plus the operator's
// text when they set any. SOUL.md is never touched — it is the user's persona
// file.
func StartHermes(r Runner, ports sandbox.Ports, model string, e *sandbox.Env, web sandbox.Addon, notice NoticeContext) error {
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
		"__AGENTS_B64__", encode(RenderNotice(notice)),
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
	// AgentVM is the loopback QEMU hostfwd straight to the guest agent — the
	// real upstream of this probe. AgentWeb is the daemon's session-gated
	// Homebase proxy and must never be probed directly without a household
	// session (it answers 401, which would fail every boot).
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/health", ports.AgentVM)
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
	msg := fmt.Sprintf("ERROR: the Hermes web UI did not answer on the guest agent port %d; check 'systemctl status hermes-webui', 'journalctl -u hermes-webui -n 40 --no-pager' and /home/agent/.local/state/hermes-webui/webui.log, /home/agent/.local/state/hermes-webui/webui.err", ports.AgentVM)
	if lastErr != nil {
		return fmt.Errorf("%s: %w", msg, lastErr)
	}
	return errors.New(msg)
}
