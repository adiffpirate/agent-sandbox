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
// python file: agent.web_search_provider's WebSearchProvider ABC (the pinned
// v0.23.5 surface — abstract name property and is_available, supports_search
// defaulting True, supports_extract defaulting False, search/extract raising
// NotImplementedError) is stubbed with that exact shape, the plugin file is
// loaded as the file module the loader would build for
// ~/.hermes/plugins/<name>/__init__.py, register(ctx) runs against a fake
// ctx — which captures both the provider and the asb_web_read register_tool
// call (schema, check_fn visibility, handler answers) — and the plugin's
// answers print as JSON.
//
// The stub ABC matters twice over: instantiating the plugin's class fails
// with a TypeError unless it satisfies the real abstract set (so a missing
// `name` override cannot ship), and the shapes the plugin returns are what
// the tool wrapper hands to the model.
const asbPluginDriver = `import abc, importlib.util, json, os, sys, types

agent_pkg = types.ModuleType("agent")
ws = types.ModuleType("agent.web_search_provider")


class ProviderBase(abc.ABC):
    @property
    @abc.abstractmethod
    def name(self):
        ...

    @property
    def display_name(self):
        return self.name


class WebSearchProvider(ProviderBase):
    @abc.abstractmethod
    def is_available(self):
        ...

    def supports_search(self):
        return True

    def supports_extract(self):
        return False

    def search(self, query, limit=5):
        raise NotImplementedError(self.name)

    def extract(self, urls, **kwargs):
        raise NotImplementedError(self.name)


def get_provider_env(name):
    return (os.environ.get(name) or "").strip()


ws.WebSearchProvider = WebSearchProvider
ws.get_provider_env = get_provider_env
agent_pkg.web_search_provider = ws
sys.modules["agent"] = agent_pkg
sys.modules["agent.web_search_provider"] = ws

spec = importlib.util.spec_from_file_location("hermes_plugins.asb", sys.argv[1])
module = importlib.util.module_from_spec(spec)
sys.modules["hermes_plugins.asb"] = module
spec.loader.exec_module(module)


class Ctx:
    def __init__(self):
        self.registered = []
        self.tool = None
        self.tool_handler = None

    def register_web_search_provider(self, provider):
        self.registered.append(provider)

    def register_tool(self, name, toolset, schema, handler, check_fn=None,
                      requires_env=None, is_async=False, description="",
                      emoji="", override=False, **kw):
        self.tool = {
            "name": name,
            "toolset": toolset,
            "required": schema.get("required"),
            "url_param": (schema.get("properties") or {}).get("url", {}).get("type"),
            "visible": bool(check_fn()) if callable(check_fn) else None,
            "description": description,
        }
        self.tool_handler = handler


ctx = Ctx()
module.register(ctx)
out = {"registered": len(ctx.registered)}
provider = ctx.registered[0]
out["isinstance_provider"] = isinstance(provider, WebSearchProvider)
out["name"] = provider.name
out["display_name"] = provider.display_name
out["available"] = provider.is_available()
out["supports_search"] = provider.supports_search()
out["supports_extract"] = provider.supports_extract()
out["search"] = provider.search(u"open home \u670d\u52a1\u5668", limit=3)
out["extract"] = provider.extract(
    ["https://open-home.example/docs", "https://never-searched.example/x"],
    format="markdown", max_chars=4000, include_raw=True)
out["tool"] = ctx.tool
# The handler is driven by the bundle's real plugin contract (pinned at
# v0.23.5, tools/registry.py:1099 entry.handler(args, **context_kwargs)):
# the model's arguments arrive as one POSITIONAL dict — plus a stray
# context kwarg the handler must tolerate — and once more keyword-style to
# pin the direct-call tolerance.
out["tool_read"] = json.loads(ctx.tool_handler({"url": "https://open-home.example/docs"}, session_id="task-1"))
out["tool_read_blank"] = json.loads(ctx.tool_handler({"url": ""}))
out["tool_read_miss"] = json.loads(ctx.tool_handler({"url": "https://never-searched.example/x"}))
out["tool_read_kw"] = json.loads(ctx.tool_handler(url="https://open-home.example/docs"))
print(json.dumps(out, ensure_ascii=False))
`

// runAsbPlugin writes the plugin const where the guest keeps it
// (~/.hermes/plugins/asb/__init__.py layout) and runs it under the stub
// driver, with ASB_WEB_URL set to pipeURL ("" leaves it unset).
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
	cmd := exec.Command("python3", driver, initPath)
	cmd.Env = append(os.Environ(), "ASB_WEB_URL="+pipeURL)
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

// TestHermesAsbPluginFiles pins the two files the boot writes: plugin.yaml is
// the brief's manifest verbatim (flat user plugin, kind backend, it declares
// the asb web provider), and the provider class lives INSIDE __init__.py —
// the loader imports only that one file for a directory plugin, so a second
// module would be an import the loader may not resolve.
func TestHermesAsbPluginFiles(t *testing.T) {
	wantYAML := "name: asb\nversion: 1.0.0\n" +
		"description: \"AgentSandbox web pipe — search + page read via the appliance's SearXNG/reader services.\"\n" +
		"author: agent-sandbox\nkind: backend\nprovides_web_providers:\n  - asb\n"
	if HermesAsbPluginYAML != wantYAML {
		t.Errorf("plugin.yaml =\n%s\nwant:\n%s", HermesAsbPluginYAML, wantYAML)
	}
	for _, frag := range []string{
		"class AsbPipeProvider(WebSearchProvider)",
		`NAME = "asb"`,
		`DISPLAY_NAME = "Web pipe (self-hosted)"`,
		"def register(ctx) -> None:",
		"ctx.register_web_search_provider(",
		"ctx.register_tool(",
		`name="asb_web_read"`,
		"def _read_page_tool(",
		"if isinstance(args, dict):",
		"check_fn=lambda: bool(pipe_base()),",
		"from agent.web_search_provider import WebSearchProvider, get_provider_env",
		webPipeURLEnvName,
		webPipeSearchPath, webPipeFetchPath,
		"def supports_extract(self) -> bool:",
	} {
		if !strings.Contains(HermesAsbPluginPy, frag) {
			t.Errorf("plugin __init__.py missing %q", frag)
		}
	}
	for _, banned := range []string{
		"httpx", "plugins.web._common", "import provider", "from asb",
		"from .provider", "requests", "yaml",
	} {
		if strings.Contains(HermesAsbPluginPy, banned) {
			t.Errorf("plugin __init__.py references %q", banned)
		}
	}
	for _, banned := range []string{"httpx", "requests"} {
		if strings.Contains(HermesAsbPluginYAML, banned) {
			t.Errorf("plugin.yaml declares a dependency on %q", banned)
		}
	}
}

// TestHermesAsbPluginContract runs the plugin under a faithful stub of the
// pinned hermes ABC against a pipe answering the §6 wire shapes: register()
// registers one provider, the picker identity is asb, both capabilities
// answer, the search leg rides GET /search?q= and lands the titled_rows wire
// shape (title-first, description = the pipe's content, positions 1..N,
// capped by limit), and the extract leg posts one POST /fetch per URL and
// returns document() rows for hits and page_error() rows for refusals —
// never an exception, because the tool wrapper has no exception path.
func TestHermesAsbPluginContract(t *testing.T) {
	const refusal = "fetch refused: that URL never appeared in one of your searches"
	stub, srv := newPipeStub(t, map[string]any{
		"results": []any{
			map[string]any{"title": "Open Home Project", "url": "https://open-home.example/docs", "content": "first snippet"},
			map[string]any{"title": "Second hit", "url": "https://second.example/x", "content": ""},
			map[string]any{"title": "Third hit", "url": "https://third.example/y", "content": "third snippet"},
			map[string]any{"title": "Fourth hit", "url": "https://fourth.example/z", "content": "fourth snippet"},
			map[string]any{"title": "Fifth hit", "url": "https://fifth.example/w", "content": "fifth snippet"},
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

	if facts["registered"] != float64(1) {
		t.Fatalf("register(ctx) registered %v providers, want 1", facts["registered"])
	}
	// The dedicated page-read tool: registered with the url param required,
	// visible whenever the pipe endpoint exists, and its handler answers the
	// pipe's verdicts (hit / §6 refusal / blank-url) as document()/page_error()
	// rows — the hermes-side twin of OpenCode's web_read, and the only reader
	// that works when the core extractor's own guard fail-closes.
	tool, ok := facts["tool"].(map[string]any)
	if !ok {
		t.Fatalf("register(ctx) captured no register_tool call: %v", facts["tool"])
	}
	if tool["name"] != "asb_web_read" || tool["toolset"] != "web" || tool["url_param"] != "string" {
		t.Errorf("asb_web_read registration = %v, want web-toolset with a string url param", tool)
	}
	if tool["visible"] != true {
		t.Errorf("tool visible with ASB_WEB_URL set = %v, want true", tool["visible"])
	}
	if hit := facts["tool_read"].(map[string]any); hit == nil || hit["content"] != staleNote+"the page text" ||
		hit["error"] != nil {
		t.Errorf("tool_read hit row = %v, want the stale-marked page text and no error", facts["tool_read"])
	}
	if kw := facts["tool_read_kw"].(map[string]any); kw == nil || kw["content"] != staleNote+"the page text" ||
		kw["error"] != nil {
		t.Errorf("tool_read_kw hit row = %v, want the same hit via a keyword call (direct-call tolerance)", facts["tool_read_kw"])
	}
	if blank := facts["tool_read_blank"].(map[string]any); blank == nil || blank["error"] == nil {
		t.Errorf("tool_read blank-url row = %v, want an error row", facts["tool_read_blank"])
	}
	if miss := facts["tool_read_miss"].(map[string]any); miss == nil || miss["error"] != refusal {
		t.Errorf("tool_read refusal row = %v, want the pipe's §6 sentence verbatim", facts["tool_read_miss"])
	}
	if facts["isinstance_provider"] != true {
		t.Errorf("the registered provider is not a WebSearchProvider")
	}
	if facts["name"] != "asb" {
		t.Errorf("name = %v, want asb (the config-key value)", facts["name"])
	}
	if facts["display_name"] != "Web pipe (self-hosted)" {
		t.Errorf("display_name = %v", facts["display_name"])
	}
	for _, capability := range []string{"available", "supports_search", "supports_extract"} {
		if facts[capability] != true {
			t.Errorf("%s = %v, want True with ASB_WEB_URL set", capability, facts[capability])
		}
	}

	// The search leg: the wire shape the tool wrapper hands the model.
	search, ok := facts["search"].(map[string]any)
	if !ok || search["success"] != true {
		t.Fatalf("search = %v, want success", facts["search"])
	}
	data, _ := search["data"].(map[string]any)
	rawRows, ok := data["web"].([]any)
	if !ok {
		t.Fatalf("search data.web = %v", data)
	}
	if len(rawRows) != 3 {
		t.Fatalf("search returned %d rows, want the limit of 3", len(rawRows))
	}
	for i, raw := range rawRows {
		row, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("search row %d = %v", i, raw)
		}
		if len(row) != 4 {
			t.Errorf("search row %d keys = %v, want exactly title,url,description,position", i, row)
		}
		position, _ := row["position"].(float64)
		if int(position) != i+1 {
			t.Errorf("search row %d position = %v, want %d", i, row["position"], i+1)
		}
		for _, key := range []string{"title", "url", "description"} {
			if _, ok := row[key].(string); !ok {
				t.Errorf("search row %d %s = %v, want a string", i, key, row[key])
			}
		}
	}
	first, _ := rawRows[0].(map[string]any)
	if first["title"] != "Open Home Project" || first["url"] != "https://open-home.example/docs" ||
		first["description"] != "first snippet" {
		t.Errorf("first search row = %v, want the pipe's title/url/content", first)
	}
	second, _ := rawRows[1].(map[string]any)
	if second["description"] != "" {
		t.Errorf("empty content landed as %q, want the empty string", second["description"])
	}

	// The extract leg: document() rows and per-URL error rows.
	rawExtract, ok := facts["extract"].([]any)
	if !ok || len(rawExtract) != 2 {
		t.Fatalf("extract = %v, want 2 rows", facts["extract"])
	}
	hit, ok := rawExtract[0].(map[string]any)
	if !ok {
		t.Fatalf("extract row 0 = %v", rawExtract[0])
	}
	for _, key := range []string{"url", "title", "content", "raw_content"} {
		if hit[key] == nil {
			t.Errorf("extract hit row missing %q: %v", key, hit)
		}
	}
	if hit["url"] != "https://open-home.example/docs" ||
		hit["content"] != staleNote+"the page text" || hit["raw_content"] != hit["content"] {
		t.Errorf("extract hit row = %v, want the pipe's url/text (stale wayback answer marked as such)", hit)
	}
	meta, _ := hit["metadata"].(map[string]any)
	if meta["sourceURL"] != "https://open-home.example/docs" {
		t.Errorf("extract hit metadata = %v, want sourceURL the page URL", meta)
	}
	if hit["error"] != nil {
		t.Errorf("extract hit row carries an error: %v", hit)
	}
	miss, ok := rawExtract[1].(map[string]any)
	if !ok {
		t.Fatalf("extract row 1 = %v", rawExtract[1])
	}
	if miss["error"] != refusal {
		t.Errorf("extract refusal = %v, want the pipe's sentence verbatim", miss["error"])
	}
	if miss["url"] != "https://never-searched.example/x" || miss["content"] != "" {
		t.Errorf("extract refusal row = %v, want the url and an empty content", miss)
	}

	seen := stub.requestsOn()
	// 1 search + 2 provider extracts + 3 tool reads (positional-contract
	// hit, off-ledger miss, keyword-tolerance hit; the blank-url call is
	// answered locally and must not reach the pipe).
	if len(seen) != 6 {
		t.Fatalf("pipe saw %d requests, want 1 search + 2 fetches + 3 tool reads: %+v", len(seen), seen)
	}
	if seen[0].method != "GET" || seen[0].path != webPipeSearchPath {
		t.Errorf("search leg = %s %s, want GET %s", seen[0].method, seen[0].path, webPipeSearchPath)
	}
	if seen[0].query != "open home 服务器" {
		t.Errorf("q = %q, want the query verbatim (non-ASCII must survive encoding)", seen[0].query)
	}
	for i, wantURL := range []string{"https://open-home.example/docs", "https://never-searched.example/x"} {
		req := seen[i+1]
		if req.method != "POST" || req.path != webPipeFetchPath {
			t.Errorf("extract leg %d = %s %s, want POST %s", i, req.method, req.path, webPipeFetchPath)
			continue
		}
		if !strings.Contains(req.body, wantURL) {
			t.Errorf("extract leg %d body = %q, want it to carry %s", i, req.body, wantURL)
		}
	}
	for i, wantURL := range []string{"https://open-home.example/docs", "https://never-searched.example/x"} {
		req := seen[i+3]
		if req.method != "POST" || req.path != webPipeFetchPath || !strings.Contains(req.body, wantURL) {
			t.Errorf("tool read leg %d = %s %s %q, want POST %s carrying %s", i, req.method, req.path, req.body, webPipeFetchPath, wantURL)
		}
	}
	if req := seen[5]; req.method != "POST" || req.path != webPipeFetchPath ||
		!strings.Contains(req.body, "https://open-home.example/docs") {
		t.Errorf("tool read keyword-tolerance leg = %s %s %q, want POST %s carrying the docs URL",
			req.method, req.path, req.body, webPipeFetchPath)
	}
}

// TestHermesAsbPluginWithoutEnv pins the offline story: with no ASB_WEB_URL
// (a web-off boot, or a hermes started before this daemon ever wrote the
// .env line) is_available is False so hermes never routes to us, and both
// capabilities still answer in their contract shapes instead of raising.
func TestHermesAsbPluginWithoutEnv(t *testing.T) {
	facts := runAsbPlugin(t, "")
	if facts["available"] != false {
		t.Errorf("is_available with ASB_WEB_URL unset = %v, want False", facts["available"])
	}
	if tool, ok := facts["tool"].(map[string]any); !ok || tool["visible"] != false {
		t.Errorf("asb_web_read visible without ASB_WEB_URL = %v, want hidden (check_fn false)", facts["tool"])
	}
	for _, key := range []string{"tool_read", "tool_read_blank", "tool_read_miss", "tool_read_kw"} {
		if row, ok := facts[key].(map[string]any); !ok || row["error"] == nil {
			t.Errorf("%s without the env var = %v, want an error row", key, facts[key])
		}
	}
	search, ok := facts["search"].(map[string]any)
	if !ok || search["success"] != false || search["error"] == "" {
		t.Fatalf("search without the env var = %v, want {success: false, error: ...}", facts["search"])
	}
	rows, ok := facts["extract"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("extract without the env var = %v, want one error row per URL", facts["extract"])
	}
	for i, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok || row["error"] == "" {
			t.Errorf("extract row %d = %v, want an error row", i, raw)
		}
	}
}

// TestHermesAsbPluginPipeDown proves the plugin survives a web pipe that is
// not answering (the web boot failed, or the guest booted without the 8444
// guestfwd): a transport fault becomes a search_fail / a per-URL page_error,
// never an exception the tool wrapper would turn into an unhandled crash.
func TestHermesAsbPluginPipeDown(t *testing.T) {
	facts := runAsbPlugin(t, closedPipeURL(t))
	search, ok := facts["search"].(map[string]any)
	if !ok || search["success"] != false {
		t.Fatalf("search against a dead pipe = %v, want search_fail", facts["search"])
	}
	rows, ok := facts["extract"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("extract against a dead pipe = %v, want 2 error rows", facts["extract"])
	}
	for i, raw := range rows {
		if row, ok := raw.(map[string]any); !ok || row["error"] == "" {
			t.Errorf("extract row %d = %v, want an error row", i, raw)
		}
	}
	for _, key := range []string{"tool_read", "tool_read_miss"} {
		if row, ok := facts[key].(map[string]any); !ok || row["error"] == "" {
			t.Errorf("%s against a dead pipe = %v, want an error row", key, facts[key])
		}
	}
}
