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
// exposes exactly ONE tool, web, carrying the whole browse flow: pass query
// to search, pass url to read a page the search returned. One tool is the
// point — the two-tool era (web_search + web_read) made the flow a guess the
// model had to assemble from two descriptions, and OpenCode's own built-in
// webfetch (denied in opencode.json) then tripped it on an opaque transport
// error. Both legs speak to the appliance's own web pipe, which runs the
// search and decides server-side (its §6 admission) whether a page may be
// fetched at all: the guest never dials a target itself, and it holds no
// SSRF guard of its own — that guard lives host-side, in the pipe and the
// whitelist proxy, so a local copy here would only ever second-guess a
// verdict the pipe already gave. The url/query dispatch is guest-side
// routing only; it admits nothing, the pipe still adjudicates every fetch.
//
// The pipe's contract is body-driven (200 plus the payload, or 200 plus
// {"error": ...}), so an admission refusal reaches the model as that
// sentence, verbatim, as a tool error.
//
// tools/list is answered STATICALLY: the catalog is the one tool no matter
// whether the pipe answers, because a sandbox whose web boot is still in
// flight must still show OpenCode the server (its connect line logs tools=1),
// and the failure only surfaces on the call that needs the pipe.
//
// The marker is replaced by WebfetchMCPPy; nothing else in the file contains
// a marker.
const webfetchMCPPyTemplate = `#!/usr/bin/env python3
"""asb-webfetch-mcp: agent-sandbox web pipe bridge for OpenCode.

An MCP stdio server for OpenCode's asb-web entry, exposing ONE tool, web.
The tool carries the whole browse flow in one place: pass query to search,
pass url to read a page a search returned — search first, then read, and
the appliance only reads pages its own searches returned. Both legs go to
the appliance's own web pipe (the pinned in-guest endpoint below): the pipe
runs the search, then admits or refuses every page read, so this helper
holds no provider, no key and no URL guard.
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

# The one tool's contract, taught where the model reads it: the description
# spells out the flow (search first, then read what the search returned),
# and the search reply repeats the next step at the moment it matters.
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
    "web needs one input: pass query (search terms) to search the web, or "
    "url (the exact URL of a page a search returned) to read it. Search "
    "first, then read."
)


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
    """The pipe's result rows as numbered text: title, URL, snippet, under
    a header that teaches the next step at the moment it matters. The order
    is the pipe's own, which is also the order the fetch ledger saw."""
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


def web_search(query):
    reply = pipe_reply(SEARCH_URL + "?" + urllib.parse.urlencode({"q": query}),
                       None, "web search")
    rows = reply.get("results")
    return clamp(search_text(rows if isinstance(rows, list) else []))


def web_read(url):
    reply = pipe_reply(FETCH_URL, {"url": url}, "web read")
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
                "name": "web",
                "description": TOOL_DESCRIPTION,
                "inputSchema": {
                    "type": "object",
                    "properties": {
                        "query": {"type": "string",
                                  "description": QUERY_DESCRIPTION},
                        "url": {"type": "string",
                                "description": URL_DESCRIPTION},
                    },
                },
            },
        ]})
    if method == "tools/call":
        params = msg.get("params") or {}
        name = params.get("name")
        if name != "web":
            return error(msg_id, -32602, "unknown tool: %r" % (name,))
        args = params.get("arguments") or {}
        url = str(args.get("url") or "").strip()
        query = str(args.get("query") or "").strip()
        # Dispatch: url reads, query searches, neither teaches. The url leg
        # wins when both ride along — reading is the specific intent, and
        # the deterministic order keeps a confused call from looping.
        if url:
            try:
                text = web_read(url)
            except Exception as exc:
                return result(msg_id, {"content": [{
                    "type": "text", "text": "web failed: %s" % (exc,)}],
                    "isError": True})
            return result(msg_id, {"content": [{"type": "text", "text": text}]})
        if query:
            try:
                text = web_search(query)
            except Exception as exc:
                return result(msg_id, {"content": [{
                    "type": "text", "text": "web failed: %s" % (exc,)}],
                    "isError": True})
            return result(msg_id, {"content": [{"type": "text", "text": text}]})
        return result(msg_id, {"content": [{
            "type": "text", "text": NO_INPUT_TEXT}], "isError": True})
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
