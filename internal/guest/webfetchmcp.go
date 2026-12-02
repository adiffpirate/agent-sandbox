package guest

import "strings"

// webfetchMCPPath is where the web browse install chain writes the MCP
// helper, and where opencode.json's asb-web server points. 0755 with a
// python3 shebang: python3 is in the guest image (dns_proxy.py precedent).
const webfetchMCPPath = "/usr/local/bin/asb-webfetch-mcp.py"

// webfetchMCPPyTemplate is the stdlib-only MCP stdio server the OpenCode
// install chain drops when the web add-on is on. It speaks JSON-RPC 2.0 over
// newline-delimited stdin/stdout (initialize, tools/list, tools/call) and
// exposes exactly one tool, web_read(url) -> text. The page is never fetched
// by the guest: the text comes from the keyless page-read leg of the
// provider baked in at render time (same host as the provider's search leg,
// so the sandbox whitelist gained nothing new for it). The placeholders are
// replaced by WebfetchMCPPy; nothing else in the file contains a marker.
const webfetchMCPPyTemplate = `#!/usr/bin/env python3
"""asb-webfetch-mcp: agent-sandbox web browse page-read helper.

An MCP stdio server for OpenCode's asb-web entry, exposing web_read(url).
The target page is fetched by the provider's keyless scrape/extract leg
below; the guest itself only ever dials the provider's own API host.
"""
import ipaddress, json, sys, urllib.request
from urllib.parse import urlparse

PROVIDER = "__PROVIDER__"
EXTRACT_URL = "__EXTRACT_URL__"
EXTRACT_HEADERS = __EXTRACT_HEADERS__

def extract_payload(url):
__PAYLOAD_BODY__

def extract_text(reply):
__TEXT_BODY__

CGNAT_NET = ipaddress.ip_network("100.64.0.0/10")

def target_refusal(url):
    """None if the URL may be handed to the provider, else a reason.

    Mirrors the whitelist proxy's SSRF guard (private, loopback, link-local,
    multicast, reserved and CGNAT all refused). A literal-IP host is checked
    here; a hostname is not resolved from the guest, where the provider's
    own egress guard refuses private targets too, so a hostname that points
    at an internal address is refused anyway before anything is fetched.
    """
    parts = urlparse(url)
    if parts.scheme not in ("http", "https"):
        return "only http and https URLs can be read"
    host = parts.hostname or ""
    if not host:
        return "the URL has no host"
    try:
        addr = ipaddress.ip_address(host)
    except ValueError:
        return None
    if (addr.is_private or addr.is_loopback or addr.is_link_local
            or addr.is_multicast or addr.is_reserved or addr.is_unspecified):
        return "refusing private address " + host
    if addr.version == 4 and addr in CGNAT_NET:
        return "refusing CGNAT address " + host
    return None

MAX_TEXT = 200000

def page_text(url):
    refusal = target_refusal(url)
    if refusal:
        raise ValueError(refusal)
    body = json.dumps(extract_payload(url)).encode("utf-8")
    req = urllib.request.Request(EXTRACT_URL, data=body,
                                 headers=EXTRACT_HEADERS)
    with urllib.request.urlopen(req, timeout=30) as resp:
        reply = json.loads(resp.read().decode("utf-8", "replace"))
    text = extract_text(reply)
    if len(text) > MAX_TEXT:
        text = text[:MAX_TEXT] + "\n[truncated]"
    return text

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
        return result(msg_id, {"tools": [{
            "name": "web_read",
            "description": ("Read a web page and return its text. Give the "
                            "exact http(s) URL; results are plain text."),
            "inputSchema": {
                "type": "object",
                "properties": {
                    "url": {"type": "string",
                            "description": "http(s) URL of the page to read"},
                },
                "required": ["url"],
            },
        }]})
    if method == "tools/call":
        params = msg.get("params") or {}
        if params.get("name") != "web_read":
            return error(msg_id, -32602, "unknown tool: %r" % (params.get("name"),))
        url = (params.get("arguments") or {}).get("url") or ""
        try:
            text = page_text(url)
        except Exception as exc:
            return result(msg_id, {"content": [{
                "type": "text", "text": "web_read failed: %s" % (exc,)}],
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

// webfetchLeg is one provider's keyless page-read leg, pinned by the live
// probes in the task report (2026-12-02): tavily answers POST
// https://api.tavily.com/extract with the keyless access-mode header;
// firecrawl answers POST https://api.firecrawl.dev/v1/scrape with no auth
// header at all (the probes also saw /v2/scrape answer keyless, but the
// search leg is on v1, so the helper pins v1).
type webfetchLeg struct {
	extractURL string
	headers    string
	payload    string
	text       string
}

var webfetchLegs = map[string]webfetchLeg{
	"tavily": {
		extractURL: "https://api.tavily.com/extract",
		headers:    `{"Content-Type": "application/json", "X-Tavily-Access-Mode": "keyless"}`,
		payload:    `    return {"urls": [url]}`,
		text: `    for row in reply.get("results") or []:
        text = (row or {}).get("raw_content") or ""
        if text:
            return text
    raise ValueError(PROVIDER + " returned no page text")`,
	},
	"firecrawl": {
		extractURL: "https://api.firecrawl.dev/v1/scrape",
		headers:    `{"Content-Type": "application/json"}`,
		payload:    `    return {"url": url}`,
		text: `    data = reply.get("data") or {}
    text = data.get("markdown") or data.get("html") or ""
    if not text:
        raise ValueError(PROVIDER + " returned no page text")
    return text`,
	},
}

// WebfetchMCPPy renders the helper for one catalog provider id. The id is
// baked into the file, together with that provider's endpoint, headers and
// reply shape, so the running helper never consults a catalog. An id outside
// the webProviders catalog renders the Tavily leg as a last resort: the API
// layer rejects unknown ids long before this runs, and a working fallback
// beats a broken boot.
func WebfetchMCPPy(provider string) string {
	leg, ok := webfetchLegs[provider]
	if !ok {
		leg = webfetchLegs["tavily"]
		provider = "tavily"
	}
	return strings.NewReplacer(
		"__PROVIDER__", provider,
		"__EXTRACT_URL__", leg.extractURL,
		"__EXTRACT_HEADERS__", leg.headers,
		"__PAYLOAD_BODY__", leg.payload,
		"__TEXT_BODY__", leg.text,
	).Replace(webfetchMCPPyTemplate)
}
