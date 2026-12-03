package guest

import "strings"

// webfetchMCPPath is where the web browse install chain writes the MCP
// helper, and where opencode.json's asb-web server points. 0755 with a
// python3 shebang: python3 is in the guest image (dns_proxy.py precedent).
const webfetchMCPPath = "/usr/local/bin/asb-webfetch-mcp.py"

// webPipeGuestURL is the appliance's own web pipe as the guest sees it: the
// pinned QEMU guestfwd endpoint (internal/vm.WebPipeGuestPort, port 8444)
// that forwards to this slot's per-sandbox listener. It is the ONLY upstream
// either guest agent knows — the helper has no provider and no other host.
const webPipeGuestURL = "http://10.0.2.100:8444"

// The pipe's two routes (internal/webpipe: GET /search, POST /fetch). They
// live here as Go consts so the pins and the python agree on the contract.
const (
	webPipeSearchPath = "/search"
	webPipeFetchPath  = "/fetch"
)

// webPipeURLMarker is the helper template's single placeholder: every web
// pipe URL is the pinned endpoint plus its route, so the renderer has exactly
// one input now that no provider is baked in.
const webPipeURLMarker = "__PIPE_URL__"

// webfetchMCPPyTemplate is the stdlib-only MCP stdio server the OpenCode
// install chain drops when the web add-on is on. It speaks JSON-RPC 2.0 over
// newline-delimited stdin/stdout (initialize, tools/list, tools/call) and
// exposes exactly two tools: web_search(query) and web_read(url). Both legs
// speak to the appliance's own web pipe, which runs the search and decides
// server-side (its §6 admission) whether a page may be fetched at all: the
// guest never dials a target itself, and it holds no SSRF guard of its own —
// that guard lives host-side, in the pipe and the whitelist proxy, so a local
// copy here would only ever second-guess a verdict the pipe already gave.
//
// The pipe's contract is body-driven (200 plus the payload, or 200 plus
// {"error": ...}), so an admission refusal reaches the model as that
// sentence, verbatim, as a tool error.
//
// tools/list is answered STATICALLY: the catalog is two tools no matter
// whether the pipe answers, because a sandbox whose web boot is still in
// flight must still show OpenCode the server (its connect line logs tools=2),
// and the failure only surfaces on the call that needs the pipe.
//
// The marker is replaced by WebfetchMCPPy; nothing else in the file contains
// a marker.
const webfetchMCPPyTemplate = `#!/usr/bin/env python3
"""asb-webfetch-mcp: agent-sandbox web pipe bridge for OpenCode.

An MCP stdio server for OpenCode's asb-web entry, exposing web_search(query)
and web_read(url). Both legs go to the appliance's own web pipe (the pinned
in-guest endpoint below): the pipe runs the search, then admits or refuses
every page read, so this helper holds no provider, no key and no URL guard.
"""
import json
import sys
import urllib.error
import urllib.parse
import urllib.request

PIPE_URL = "__PIPE_URL__"
SEARCH_URL = "__PIPE_URL__/search"
FETCH_URL = "__PIPE_URL__/fetch"

# One pipe request gets 55 s: the pipe caps its own tor->direct->wayback
# ladder at 60 s, and opencode.json gives the asb-web MCP server 60000 ms.
PIPE_TIMEOUT = 55

MAX_TEXT = 200000


class PipeError(Exception):
    """A web pipe failure, already worded for the model. An admission
    refusal's sentence is carried verbatim."""


def pipe_reply(url, payload, label):
    """One pipe call, returning the decoded JSON object. The pipe answers 200
    with either its payload or {"error": ...}; an error body, an unreachable
    listener and an unparseable reply all become a PipeError."""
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
        raise PipeError("%s: the web pipe at %s is unreachable: %s" % (label, PIPE_URL, exc))
    try:
        reply = json.loads(raw)
    except ValueError:
        raise PipeError("%s: the web pipe answered unparseable JSON" % label)
    if not isinstance(reply, dict):
        raise PipeError("%s: the web pipe answered a reply that is not an object" % label)
    if reply.get("error"):
        raise PipeError(str(reply.get("error")))
    return reply


def clamp(text):
    if len(text) > MAX_TEXT:
        text = text[:MAX_TEXT] + "\n[truncated]"
    return text


def one_line(text):
    return " ".join(str(text or "").split())


def search_text(rows):
    """The pipe's result rows as numbered text: title, URL, snippet. The
    order is the pipe's own, which is also the order the fetch ledger saw."""
    lines = []
    for i, row in enumerate(rows, 1):
        row = row if isinstance(row, dict) else {}
        lines.append("%d. %s\n   %s\n   %s" % (
            i, one_line(row.get("title")), str(row.get("url") or "").strip(),
            one_line(row.get("content"))))
    if not lines:
        return "the web pipe returned no results for that query"
    return "\n".join(lines)


def web_search(query):
    reply = pipe_reply(SEARCH_URL + "?" + urllib.parse.urlencode({"q": query}),
                       None, "web_search")
    rows = reply.get("results")
    return clamp(search_text(rows if isinstance(rows, list) else []))


def web_read(url):
    reply = pipe_reply(FETCH_URL, {"url": url}, "web_read")
    text = str(reply.get("text") or "")
    if not text:
        return "the web pipe returned no page text for that URL"
    note = ""
    if reply.get("stale"):
        note = "[archive snapshot: the live page was not reachable]\n"
    return clamp(note + text)


def result(msg_id, value):
    return {"jsonrpc": "2.0", "id": msg_id, "result": value}


def error(msg_id, code, message):
    return {"jsonrpc": "2.0", "id": msg_id, "error": {"code": code,
            "message": message}}


def handle(msg):
    method = msg.get("method")
    msg_id = msg.get("id")
    if method == "initialize":
        params = msg.get("params") or {}
        version = params.get("protocolVersion") or "2024-11-05"
        return result(msg_id, {
            "protocolVersion": version,
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "asb-web", "version": "1.0.0"},
        })
    if method == "ping":
        return result(msg_id, {})
    if method in ("notifications/initialized", "notifications/cancelled"):
        return None
    if method == "tools/list":
        return result(msg_id, {"tools": [
            {
                "name": "web_search",
                "description": ("Search the web. Results are numbered lines "
                                "of title, URL and snippet, from the "
                                "appliance's own SearXNG. A page can only be "
                                "read after it shows up in these results."),
                "inputSchema": {
                    "type": "object",
                    "properties": {
                        "query": {"type": "string",
                                  "description": "what to search for"},
                    },
                    "required": ["query"],
                },
            },
            {
                "name": "web_read",
                "description": ("Read a web page and return its text. Give "
                                "the exact http(s) URL of a page one of your "
                                "searches returned; the appliance fetches it "
                                "and refuses anything it has not seen in a "
                                "search. Results are plain text."),
                "inputSchema": {
                    "type": "object",
                    "properties": {
                        "url": {"type": "string",
                                "description": "http(s) URL of the page to read"},
                    },
                    "required": ["url"],
                },
            },
        ]})
    if method == "tools/call":
        params = msg.get("params") or {}
        name = params.get("name")
        args = params.get("arguments") or {}
        if name not in ("web_search", "web_read"):
            return error(msg_id, -32602, "unknown tool: %r" % (name,))
        field = "query" if name == "web_search" else "url"
        value = str(args.get(field) or "")
        if not value:
            return error(msg_id, -32602, "%s needs a non-empty %s" % (name, field))
        try:
            text = web_search(value) if name == "web_search" else web_read(value)
        except Exception as exc:
            return result(msg_id, {"content": [{
                "type": "text", "text": "%s failed: %s" % (name, exc)}],
                "isError": True})
        return result(msg_id, {"content": [{"type": "text", "text": text}]})
    if msg_id is None:
        return None
    return error(msg_id, -32601, "method not found: %s" % (method,))


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except ValueError:
            sys.stdout.write(json.dumps(error(None, -32700, "invalid JSON")) + "\n")
            sys.stdout.flush()
            continue
        reply = handle(msg)
        if reply is not None:
            sys.stdout.write(json.dumps(reply) + "\n")
            sys.stdout.flush()


if __name__ == "__main__":
    main()
`

// WebfetchMCPPy renders the helper: the pinned pipe endpoint fills the single
// marker and nothing else is baked in any more, so the same bytes serve every
// sandbox, every network mode and every model.
func WebfetchMCPPy() string {
	return strings.ReplaceAll(webfetchMCPPyTemplate, webPipeURLMarker, webPipeGuestURL)
}
