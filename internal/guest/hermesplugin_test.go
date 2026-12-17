package guest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// asbPluginDriver is the hermes plugin loader's contract, restated in a host
// python file: the plugin file is loaded as the file module the loader would
// build for ~/.hermes/plugins/<name>/__init__.py, register(ctx) runs against
// a fake ctx that captures the register_tool call (schema, check_fn
// visibility, handler), and the handler's answers print as JSON. The single-
// tool era registers NO WebSearchProvider, so the driver stubs no ABC: the
// plugin imports nowhere but the standard library, and that is part of what
// the pin proves (a bundle-internal import would make this driver fail).
const asbPluginDriver = `import importlib.util, json, os, sys

spec = importlib.util.spec_from_file_location("hermes_plugins.asb", sys.argv[1])
module = importlib.util.module_from_spec(spec)
sys.modules["hermes_plugins.asb"] = module
spec.loader.exec_module(module)


class Ctx:
    def __init__(self):
        self.tools = []

    def register_tool(self, name, toolset, schema, handler, check_fn=None,
                      requires_env=None, is_async=False, description="",
                      emoji="", override=False, **kw):
        props = schema.get("properties") or {}
        self.tools.append({
            "name": name,
            "toolset": toolset,
            "query_param": props.get("query", {}).get("type"),
            "url_param": props.get("url", {}).get("type"),
            "visible": bool(check_fn()) if callable(check_fn) else None,
            "override": bool(override),
            "description": description,
        })
        self.handler = handler

    def register_web_search_provider(self, provider):
        # The single-tool era registers no provider: a recorded call here
        # means the decoy lighting came back.
        raise AssertionError("register_web_search_provider must not be called")


ctx = Ctx()
module.register(ctx)
out = {"tools": ctx.tools, "tool_count": len(ctx.tools)}
h = ctx.handler
# The handler is driven by the bundle's real plugin contract (pinned at
# v0.23.5, tools/registry.py: entry.handler(args, **context_kwargs)): the
# model's arguments arrive as one POSITIONAL dict — plus a stray context
# kwarg the handler must tolerate — and once more keyword-style and as a
# bare string to pin the direct-call tolerance.
out["tool_search"] = h({"query": "open home 服务器"}, session_id="task-1")
out["tool_read"] = h({"url": "https://open-home.example/docs"})
out["tool_read_miss"] = h({"url": "https://never-searched.example/x"})
out["tool_read_blank"] = h({"url": ""})
out["tool_no_input"] = h({})
out["tool_read_kw"] = h(url="https://open-home.example/docs")
out["tool_read_str"] = h("https://open-home.example/docs")
print(json.dumps(out, ensure_ascii=False))
`

// runAsbPlugin writes the plugin const where the guest keeps it
// (~/.hermes/plugins/asb/__init__.py layout) and runs it under the stub
// driver, with ASB_WEB_URL set to pipeURL ("" leaves it unset) and HOME
// pointed at a throwaway dir so the plugin's ~/.hermes/.env fallback can
// never read the host's real one.
func runAsbPlugin(t *testing.T, pipeURL string) map[string]any {
	t.Helper()
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "plugins", "asb")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	initPath := filepath.Join(pluginDir, "__init__.py")
	if err := os.WriteFile(initPath, []byte(HermesAsbPluginPy), 0o600); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(dir, "driver.py")
	if err := os.WriteFile(driver, []byte(asbPluginDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", driver, initPath)
	cmd.Env = append(os.Environ(), "ASB_WEB_URL="+pipeURL, "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("asb plugin driver: %v\n%s", err, out)
	}
	// The driver prints one JSON line last; the plugin's own logging warnings
	// (a pipe that is not answering) share the captured output and precede it.
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	var facts map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &facts); err != nil {
		t.Fatalf("asb plugin facts are not JSON (%v):\n%s", err, out)
	}
	return facts
}

// staleNote is what the plugin prepends to a page the pipe served from the
// archive — the model must be able to tell a stale snapshot from a live read.
const staleNote = "[archive snapshot: the live page was not reachable]\n"

// TestHermesAsbPluginFiles pins the two files the boot writes: plugin.yaml
// is the single-tool manifest verbatim (flat user plugin, kind backend, NO
// provides_web_providers row — the plugin registers no provider, so the
// honest manifest declares none), and the tool lives INSIDE __init__.py —
// the loader imports only that one file for a directory plugin, so a second
// module would be an import the loader may not resolve.
func TestHermesAsbPluginFiles(t *testing.T) {
	wantYAML := "name: asb\nversion: 2.0.0\n" +
		"description: \"AgentSandbox web pipe — one web tool (search + page read) via the appliance's SearXNG/reader services.\"\n" +
		"author: agent-sandbox\nkind: backend\n"
	if HermesAsbPluginYAML != wantYAML {
		t.Errorf("plugin.yaml =\n%s\nwant:\n%s", HermesAsbPluginYAML, wantYAML)
	}
	for _, frag := range []string{
		"def register(ctx) -> None:",
		"ctx.register_tool(",
		`name="web_search"`,
		"override=True",
		`toolset="web"`,
		"def _web_tool(",
		"def web_search(",
		"def web_read(",
		"check_fn=lambda: bool(pipe_base()),",
		"if isinstance(args, dict):",
		webPipeURLEnvName,
		webPipeSearchPath, webPipeFetchPath,
		"search first, then read",
	} {
		if !strings.Contains(HermesAsbPluginPy, frag) {
			t.Errorf("plugin __init__.py missing %q", frag)
		}
	}
	// The decoy era is gone for good: no provider registration, no bundle-
	// internal import, no second reader tool name. (The docstring may NAME
	// WebSearchProvider to explain its absence; the import path and the
	// registration call may not appear.)
	for _, banned := range []string{
		"httpx", "plugins.web._common", "import provider", "from asb",
		"from .provider", "requests", "yaml",
		"agent.web_search_provider",
		"register_web_search_provider", "asb_web_read",
	} {
		if strings.Contains(HermesAsbPluginPy, banned) {
			t.Errorf("plugin __init__.py references %q", banned)
		}
	}
	if strings.Contains(HermesAsbPluginYAML, "provides_web_providers") {
		t.Errorf("plugin.yaml declares a web provider the single-tool era does not register")
	}
	for _, banned := range []string{"httpx", "requests"} {
		if strings.Contains(HermesAsbPluginYAML, banned) {
			t.Errorf("plugin.yaml declares a dependency on %q", banned)
		}
	}
}

// TestHermesAsbPluginContract runs the plugin against a pipe answering the
// §6 wire shapes: register() registers ONE tool named web (no provider —
// the built-in web_search/web_extract stay dark), the tool is visible
// whenever the pipe endpoint exists, and its handler answers every leg as
// plain text — search rows under the flow header, the pipe's page text (stale
// marked), the pipe's refusal verbatim, and the flow guidance when called
// with neither argument. It never raises: the tool wrapper has no exception
// path.
func TestHermesAsbPluginContract(t *testing.T) {
	const refusal = "fetch refused: that URL never appeared in one of your searches"
	stub, srv := newPipeStub(t, map[string]any{
		"results": []any{
			map[string]any{"title": "Open Home Project", "url": "https://open-home.example/docs", "content": "first snippet"},
			map[string]any{"title": "Second hit", "url": "https://second.example/x", "content": ""},
		},
	}, func(url string) any {
		if url != "https://open-home.example/docs" {
			return map[string]any{"error": refusal}
		}
		return map[string]any{
			"url": url, "text": "the page text", "via": "wayback",
			"title": "Open Home Project", "stale": true,
		}
	})
	facts := runAsbPlugin(t, srv.URL)

	if facts["tool_count"] != float64(1) {
		t.Fatalf("register(ctx) registered %v tools, want exactly 1 (the single web tool)", facts["tool_count"])
	}
	tools, ok := facts["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("register(ctx) captured no register_tool call: %v", facts["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["name"] != "web_search" || tool["toolset"] != "web" {
		t.Errorf("tool registration = %v, want the web_search-named tool in the web toolset", tool)
	}
	if tool["override"] != true {
		t.Errorf("tool override = %v, want true (the built-in name is the only direct surface)", tool["override"])
	}
	if tool["query_param"] != "string" || tool["url_param"] != "string" {
		t.Errorf("tool schema params = %v/%v, want both string", tool["query_param"], tool["url_param"])
	}
	if tool["visible"] != true {
		t.Errorf("tool visible with ASB_WEB_URL set = %v, want true", tool["visible"])
	}
	if desc, _ := tool["description"].(string); !strings.Contains(desc, "search first, then read") {
		t.Errorf("tool description does not teach the flow: %q", desc)
	}
	text := func(key string) string { s, _ := facts[key].(string); return s }

	// The search leg: numbered rows under the flow header, the query verbatim
	// on the wire (non-ASCII must survive encoding).
	search := text("tool_search")
	for _, frag := range []string{"Open Home Project", "https://open-home.example/docs",
		"first snippet", "1.", "2.", "call this tool again with that page's url",
		"only web path"} {
		if !strings.Contains(search, frag) {
			t.Errorf("search answer missing %q:\n%s", frag, search)
		}
	}
	// The read leg: the pipe's text, stale-marked, via one POST /fetch.
	read := text("tool_read")
	if read != staleNote+"the page text" {
		t.Errorf("tool_read = %q, want the stale-marked page text", read)
	}
	if kw := text("tool_read_kw"); kw != read {
		t.Errorf("tool_read_kw = %q, want the same hit via a keyword call (direct-call tolerance)", kw)
	}
	if str := text("tool_read_str"); str != read {
		t.Errorf("tool_read_str = %q, want the same hit via a bare-string call", str)
	}
	// The refusal leg: the pipe's §6 sentence, verbatim.
	if miss := text("tool_read_miss"); !strings.Contains(miss, refusal) {
		t.Errorf("tool_read_miss = %q, want the pipe's §6 sentence verbatim", miss)
	}
	// The guidance leg: neither argument teaches the flow and never touches
	// the pipe.
	for _, key := range []string{"tool_read_blank", "tool_no_input"} {
		got := text(key)
		for _, frag := range []string{"pass query", "or url", "Search first, then read"} {
			if !strings.Contains(got, frag) {
				t.Errorf("%s guidance missing %q:\n%s", key, frag, got)
			}
		}
	}

	seen := stub.requestsOn()
	// 1 search + 4 reads (positional hit, off-ledger miss, keyword-tolerance
	// hit, bare-string hit). The blank/no-input calls are answered locally.
	if len(seen) != 5 {
		t.Fatalf("pipe saw %d requests, want 1 search + 4 reads: %+v", len(seen), seen)
	}
	if seen[0].method != "GET" || seen[0].path != webPipeSearchPath {
		t.Errorf("search leg = %s %s, want GET %s", seen[0].method, seen[0].path, webPipeSearchPath)
	}
	if seen[0].query != "open home 服务器" {
		t.Errorf("q = %q, want the query verbatim (non-ASCII must survive encoding)", seen[0].query)
	}
	for i, req := range seen[1:] {
		if req.method != "POST" || req.path != webPipeFetchPath {
			t.Errorf("read leg %d = %s %s, want POST %s", i, req.method, req.path, webPipeFetchPath)
		}
	}
	if !strings.Contains(seen[1].body, "https://open-home.example/docs") ||
		!strings.Contains(seen[2].body, "https://never-searched.example/x") {
		t.Errorf("read legs carried the wrong URLs: %+v", seen[1:3])
	}
}

// TestHermesAsbPluginWithoutEnv pins the offline story: with no ASB_WEB_URL
// (a web-off boot, or a hermes started before this daemon ever wrote the
// .env line) the tool hides itself (check_fn false), and every handler call
// answers with honest text instead of raising or dialling.
func TestHermesAsbPluginWithoutEnv(t *testing.T) {
	facts := runAsbPlugin(t, "")
	tools, ok := facts["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %v, want the one web tool", facts["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["visible"] != false {
		t.Errorf("web tool visible without ASB_WEB_URL = %v, want hidden (check_fn false)", tool["visible"])
	}
	for _, key := range []string{"tool_search", "tool_read", "tool_read_miss",
		"tool_read_blank", "tool_no_input", "tool_read_kw", "tool_read_str"} {
		s, _ := facts[key].(string)
		if strings.TrimSpace(s) == "" {
			t.Errorf("%s without the env var = empty, want honest text", key)
		}
		if !strings.Contains(s, "ASB_WEB_URL") && !strings.Contains(s, "web_search needs one input") {
			t.Errorf("%s without the env var = %q, want the not-set sentence or the flow guidance", key, s)
		}
	}
}

// TestHermesAsbPluginPipeDown proves the plugin survives a web pipe that is
// not answering (the web boot failed, or the guest booted without the 8444
// guestfwd): a transport fault becomes honest "web failed: ..." text on every
// leg, never an exception the tool wrapper would turn into an unhandled
// crash.
func TestHermesAsbPluginPipeDown(t *testing.T) {
	facts := runAsbPlugin(t, closedPipeURL(t))
	for _, key := range []string{"tool_search", "tool_read", "tool_read_miss", "tool_read_kw"} {
		s, _ := facts[key].(string)
		if !strings.Contains(s, "web failed:") {
			t.Errorf("%s against a dead pipe = %q, want a 'web failed:' text", key, s)
		}
	}
}
