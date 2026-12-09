package guest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// pipeStub is the guest-visible web pipe contract of internal/webpipe: one
// listener answering GET /search and POST /fetch, always HTTP 200 with either
// the payload or {"error": "..."} (the body-driven contract Task 2 pinned).
// A zero reply means "answer the happy path"; a nil reply means "hang up".
type pipeStub struct {
	t *testing.T

	mu     sync.Mutex
	seen   []pipeRequest
	search any                  // reply body for GET /search
	fetch  func(url string) any // reply body for POST /fetch, by target
}

type pipeRequest struct {
	method string
	path   string
	query  string // the q parameter of GET /search
	body   string // the raw JSON body of POST /fetch
}

func newPipeStub(t *testing.T, search any, fetch func(url string) any) (*pipeStub, *httptest.Server) {
	t.Helper()
	stub := &pipeStub{t: t, search: search, fetch: fetch}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := pipeRequest{method: r.Method, path: r.URL.Path}
		switch r.URL.Path {
		case "/search":
			if r.Method != http.MethodGet {
				http.Error(w, "no", http.StatusMethodNotAllowed)
				return
			}
			req.query = r.URL.Query().Get("q")
		case "/fetch":
			if r.Method != http.MethodPost {
				http.Error(w, "no", http.StatusMethodNotAllowed)
				return
			}
			req.body = readAll(t, r)
		default:
			http.NotFound(w, r)
			return
		}
		reply := stub.search
		if r.URL.Path == "/fetch" {
			var body struct {
				URL string `json:"url"`
			}
			_ = json.Unmarshal([]byte(req.body), &body)
			if stub.fetch != nil {
				reply = stub.fetch(body.URL)
			}
		}
		stub.mu.Lock()
		stub.seen = append(stub.seen, req)
		stub.mu.Unlock()
		if reply == nil {
			http.Error(w, "pipe is down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return stub, srv
}

func readAll(t *testing.T, r *http.Request) string {
	t.Helper()
	buf := make([]byte, 0, 512)
	chunk := make([]byte, 512)
	for {
		n, err := r.Body.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if err != nil {
			return string(buf)
		}
	}
}

// requestsOn returns the requests the stub recorded, in arrival order.
func (s *pipeStub) requestsOn() []pipeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]pipeRequest, len(s.seen))
	copy(out, s.seen)
	return out
}

// staticReply answers every POST /fetch with the same body.
func staticReply(body any) func(url string) any {
	return func(string) any { return body }
}

// closedPipeURL returns the URL of a listener that is already gone: the
// helper's client sees a connection refused, which is how "the pipe is not
// up yet" looks to a guest that booted while its web boot is still in flight.
func closedPipeURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr
}

// helperAtPipe renders the helper const with its single marker pointed at a
// test pipe instead of the pinned guest endpoint; every other byte is what
// StartOpenCode writes into the guest.
func helperAtPipe(url string) string {
	return strings.ReplaceAll(webfetchMCPPyTemplate, webPipeURLMarker, url)
}

// mcpHarness drives the helper exactly the way OpenCode's asb-web local MCP
// server does: JSON-RPC 2.0 lines on stdin, one reply line per request on
// stdout. stderr goes to a file so a failure can name it without racing the
// python process.
type mcpHarness struct {
	t          *testing.T
	stdin      *json.Encoder
	lines      chan string
	stderrPath string
	cmd        *exec.Cmd
}

func startMCPHelper(t *testing.T, helper string) *mcpHarness {
	t.Helper()
	dir := t.TempDir()
	py := filepath.Join(dir, "asb-webfetch-mcp.py")
	if err := os.WriteFile(py, []byte(helper), 0o600); err != nil {
		t.Fatal(err)
	}
	errPath := filepath.Join(dir, "helper.err")
	errFile, err := os.Create(errPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", py)
	cmd.Stderr = errFile
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = errFile.Close()
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	lines := make(chan string, 8)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	return &mcpHarness{
		t: t, stdin: json.NewEncoder(stdin), lines: lines,
		stderrPath: errPath, cmd: cmd,
	}
}

func (h *mcpHarness) stderr() string {
	data, err := os.ReadFile(h.stderrPath)
	if err != nil {
		return "stderr unreadable: " + err.Error()
	}
	return string(data)
}

// request sends one JSON-RPC message and decodes the reply line. A helper
// that goes silent (or crashes) fails the test with its stderr attached.
func (h *mcpHarness) request(msg map[string]any) map[string]any {
	h.t.Helper()
	if err := h.stdin.Encode(msg); err != nil {
		h.t.Fatalf("helper stdin write: %v\nstderr:\n%s", err, h.stderr())
	}
	var line string
	select {
	case got, ok := <-h.lines:
		if !ok {
			h.t.Fatalf("helper closed stdout without answering %v\nstderr:\n%s", msg["method"], h.stderr())
		}
		line = got
	case <-time.After(20 * time.Second):
		h.t.Fatalf("helper never answered %v\nstderr:\n%s", msg["method"], h.stderr())
	}
	var reply map[string]any
	if err := json.Unmarshal([]byte(line), &reply); err != nil {
		h.t.Fatalf("helper reply is not JSON: %q: %v\nstderr:\n%s", line, err, h.stderr())
	}
	return reply
}

func (h *mcpHarness) initialize() {
	h.t.Helper()
	reply := h.request(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}},
	})
	if reply["error"] != nil {
		h.t.Fatalf("initialize failed: %v", reply)
	}
	result, ok := reply["result"].(map[string]any)
	if !ok {
		h.t.Fatalf("initialize result = %v", reply)
	}
	info, _ := result["serverInfo"].(map[string]any)
	if info["name"] != "asb-web" {
		h.t.Errorf("serverInfo = %v, want name asb-web", info)
	}
}

// callTool sends tools/call and returns (text, isError).
func (h *mcpHarness) callTool(id int, name string, args map[string]any) (string, bool) {
	h.t.Helper()
	reply := h.request(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	if reply["error"] != nil {
		h.t.Fatalf("tools/call %s returned a protocol error: %v", name, reply["error"])
	}
	result, ok := reply["result"].(map[string]any)
	if !ok {
		h.t.Fatalf("tools/call %s result = %v", name, reply)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) != 1 {
		h.t.Fatalf("tools/call %s content = %v", name, result["content"])
	}
	block, _ := content[0].(map[string]any)
	if block["type"] != "text" {
		h.t.Fatalf("tools/call %s content type = %v", name, block["type"])
	}
	isError, _ := result["isError"].(bool)
	text, _ := block["text"].(string)
	return text, isError
}

// toolsList asks for the tool catalog without ever touching the pipe.
func (h *mcpHarness) toolsList(id int) []map[string]any {
	h.t.Helper()
	reply := h.request(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/list"})
	if reply["error"] != nil {
		h.t.Fatalf("tools/list error: %v", reply["error"])
	}
	result, _ := reply["result"].(map[string]any)
	raw, ok := result["tools"].([]any)
	if !ok {
		h.t.Fatalf("tools/list tools = %v", result)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		tool, ok := r.(map[string]any)
		if !ok {
			h.t.Fatalf("tool entry = %v", r)
		}
		out = append(out, tool)
	}
	return out
}

// TestWebfetchMCPPipeURL pins the single marker of the helper template: the
// pinned in-guest endpoint (internal/vm.WebPipeGuestPort behind the QEMU
// guestfwd) is the only upstream the helper knows, and the renderer has no
// other input.
func TestWebfetchMCPPipeURL(t *testing.T) {
	got := WebfetchMCPPy()
	for _, frag := range []string{
		`PIPE_URL = "http://10.0.2.100:8444"`,
		webPipeSearchPath, webPipeFetchPath,
	} {
		if !strings.Contains(got, frag) {
			t.Errorf("rendered helper missing %q:\n%s", frag, got)
		}
	}
	if strings.Contains(got, webPipeURLMarker) {
		t.Errorf("rendered helper still carries the %s marker", webPipeURLMarker)
	}
	if strings.Count(got, "http://10.0.2.100:8444") != 3 {
		t.Errorf("helper should name the pinned pipe base and both routes, got:\n%s", got)
	}
}

// TestWebPipeGuestEndpointMatchesVM pins the two halves of the one endpoint
// together: the guestfwd port internal/vm puts on the QEMU netdev, and the
// URL both guest agents are told to dial. If they drift, every web call in
// the guest is a connection refused and nothing in the guest says why.
func TestWebPipeGuestEndpointMatchesVM(t *testing.T) {
	want := fmt.Sprintf("http://10.0.2.100:%d", vm.WebPipeGuestPort)
	if webPipeGuestURL != want {
		t.Errorf("guest pipe URL = %q, want the pinned guestfwd endpoint %q", webPipeGuestURL, want)
	}
	if wantLine := (webPipeURLEnvName + "=" + want + `\n`); webPipeURLEnvText != wantLine {
		t.Errorf("hermes .env line = %q, want %q", webPipeURLEnvText, wantLine)
	}
}

// TestWebfetchMCPPyCompiles runs python3 -m py_compile over both guest python
// assets this package writes (the MCP helper and the Hermes plugin): a syntax
// error in either one only surfaces inside a booted guest otherwise.
func TestWebfetchMCPPyCompiles(t *testing.T) {
	dir := t.TempDir()
	for _, asset := range []struct {
		name, body string
	}{
		{"asb-webfetch-mcp.py", WebfetchMCPPy()},
		{"asb_init.py", HermesAsbPluginPy},
	} {
		path := filepath.Join(dir, asset.name)
		if err := os.WriteFile(path, []byte(asset.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("python3", "-m", "py_compile", path).CombinedOutput(); err != nil {
			t.Errorf("py_compile %s: %v\n%s", asset.name, err, out)
		}
	}
}

// TestWebfetchMCPToolsListStatic is the pin the e2e MCP proof depends on:
// tools/list answers ONE tool, web{query,url}, without ever dialling the
// pipe — a sandbox whose web boot is still in flight still gets the catalog,
// so OpenCode logs the connect with tools=1 instead of dropping the server.
func TestWebfetchMCPToolsListStatic(t *testing.T) {
	h := startMCPHelper(t, helperAtPipe(closedPipeURL(t)))
	h.initialize()
	tools := h.toolsList(2)
	if len(tools) != 1 {
		names := make([]string, 0, len(tools))
		for _, tool := range tools {
			names = append(names, strings.TrimSpace(jsonString(tool["name"])))
		}
		t.Fatalf("tools/list = %d tools %v, want exactly 1 (the single web tool)", len(tools), names)
	}
	tool := tools[0]
	if name := jsonString(tool["name"]); name != "web" {
		t.Errorf("tool name = %q, want web", name)
	}
	if jsonString(tool["description"]) == "" {
		t.Errorf("web has no description")
	}
	schema, _ := tool["inputSchema"].(map[string]any)
	if schema["type"] != "object" {
		t.Errorf("web inputSchema type = %v, want object", schema["type"])
	}
	props, _ := schema["properties"].(map[string]any)
	for _, field := range []string{"query", "url"} {
		if prop, ok := props[field].(map[string]any); !ok || prop["type"] != "string" {
			t.Errorf("web inputSchema properties.%s = %v, want a string property", field, props)
		}
	}
	// A call against a dead pipe still reports a tool error, never a crash.
	if _, isError := h.callTool(3, "web", map[string]any{"query": "open home server"}); !isError {
		t.Errorf("web search against a dead pipe did not report a tool error")
	}
}

func jsonString(v any) string {
	s, _ := v.(string)
	return s
}

// TestWebfetchMCPSearchLeg proves the search leg's wire shape end to end: the
// helper issues GET /search?q=<query> (the query rides as one encoded
// parameter, spaces and all) and hands the pipe's result rows back as text
// naming every title, URL and snippet, in the pipe's own order — under a
// header that teaches the next step (read a page by passing its url).
func TestWebfetchMCPSearchLeg(t *testing.T) {
	stub, srv := newPipeStub(t, map[string]any{
		"results": []any{
			map[string]any{"title": "Open Home Project", "url": "https://open-home.example/docs",
				"content": "the   home\n\tserver"},
			map[string]any{"title": "Second hit", "url": "https://second.example/x", "content": "plain"},
		},
	}, nil)
	h := startMCPHelper(t, helperAtPipe(srv.URL))
	h.initialize()
	text, isError := h.callTool(2, "web", map[string]any{"query": "open home server"})
	if isError {
		t.Fatalf("web search reported an error: %q", text)
	}
	for _, frag := range []string{"Open Home Project", "https://open-home.example/docs",
		"Second hit", "https://second.example/x", "the home server", "plain"} {
		if !strings.Contains(text, frag) {
			t.Errorf("search text missing %q:\n%s", frag, text)
		}
	}
	if !strings.Contains(text, "1.") || !strings.Contains(text, "2.") {
		t.Errorf("search text lost the result numbering:\n%s", text)
	}
	if !strings.Contains(text, "call this tool again with that page's url") {
		t.Errorf("search text lost the flow header (search first, then read):\n%s", text)
	}
	if !strings.Contains(text, "only web path") {
		t.Errorf("search text lost the only-web-path warning (the execute_code decoy loop):\n%s", text)
	}
	seen := stub.requestsOn()
	if len(seen) != 1 {
		t.Fatalf("pipe saw %d requests, want exactly 1: %+v", len(seen), seen)
	}
	if seen[0].method != http.MethodGet || seen[0].path != webPipeSearchPath {
		t.Errorf("pipe saw %s %s, want GET %s", seen[0].method, seen[0].path, webPipeSearchPath)
	}
	if seen[0].query != "open home server" {
		t.Errorf("q parameter = %q, want the query verbatim", seen[0].query)
	}
}

// maxTextLen mirrors the helper's own MAX_TEXT clamp (pinned by
// TestWebfetchMCPPyTemplate in opencode_test.go) so the clamp test states its
// arithmetic in the same units the python does.
const maxTextLen = 200000

// TestWebfetchMCPReadLeg proves the read leg posts the §6 contract body to
// /fetch and returns the pipe's text, plus the client-side MAX_TEXT clamp
// that keeps one page inside OpenCode's context budget.
func TestWebfetchMCPReadLeg(t *testing.T) {
	long := strings.Repeat("x", maxTextLen+1)
	stub, srv := newPipeStub(t, nil, staticReply(map[string]any{
		"url": "https://open-home.example/docs", "text": long, "via": "tor", "title": "Docs",
	}))
	h := startMCPHelper(t, helperAtPipe(srv.URL))
	h.initialize()
	text, isError := h.callTool(2, "web", map[string]any{"url": "https://open-home.example/docs"})
	if isError {
		t.Fatalf("web read reported an error: %q", text)
	}
	if len(text) != maxTextLen+len("\n[truncated]") {
		t.Errorf("clamped text len = %d, want %d", len(text), maxTextLen+len("\n[truncated]"))
	}
	if !strings.HasSuffix(text, "[truncated]") {
		t.Errorf("clamped text does not say so: %q", text[len(text)-40:])
	}
	seen := stub.requestsOn()
	if len(seen) != 1 {
		t.Fatalf("pipe saw %d requests, want exactly 1: %+v", len(seen), seen)
	}
	if seen[0].method != http.MethodPost || seen[0].path != webPipeFetchPath {
		t.Errorf("pipe saw %s %s, want POST %s", seen[0].method, seen[0].path, webPipeFetchPath)
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(seen[0].body), &body); err != nil {
		t.Fatalf("POST /fetch body %q: %v", seen[0].body, err)
	}
	if body.URL != "https://open-home.example/docs" {
		t.Errorf("/fetch body url = %q, want the requested URL", body.URL)
	}
}

// TestWebfetchMCPPipeErrorPassThrough is the admission story's user-visible
// half: the pipe refuses a fetch server-side (§6) with a 200 + {"error": ...}
// body, and the helper must hand that sentence to the model verbatim as a
// tool error — no local rewriting, and no second guessing of the verdict.
func TestWebfetchMCPPipeErrorPassThrough(t *testing.T) {
	sentence := "fetch refused: that URL never appeared in one of your searches"
	_, srv := newPipeStub(t, nil, staticReply(map[string]any{"error": sentence}))
	h := startMCPHelper(t, helperAtPipe(srv.URL))
	h.initialize()
	text, isError := h.callTool(2, "web", map[string]any{"url": "https://never-searched.example/"})
	if !isError {
		t.Fatalf("web read on a refused URL succeeded: %q", text)
	}
	if !strings.Contains(text, sentence) {
		t.Errorf("tool error does not carry the pipe's sentence verbatim:\n%s", text)
	}
}

// TestWebfetchMCPPipeFaults pins the two faults that are NOT the pipe's own
// verdict: an unreachable listener and a reply that is not a JSON object.
// Both must come back as tool errors, never a crash and never empty text.
func TestWebfetchMCPPipeFaults(t *testing.T) {
	t.Run("unreachable", func(t *testing.T) {
		h := startMCPHelper(t, helperAtPipe(closedPipeURL(t)))
		h.initialize()
		if text, isError := h.callTool(2, "web", map[string]any{"query": "x"}); !isError {
			t.Errorf("dead pipe produced no tool error: %q", text)
		}
	})
	t.Run("not-an-object", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`["surprise"]`))
		}))
		t.Cleanup(srv.Close)
		h := startMCPHelper(t, helperAtPipe(srv.URL))
		h.initialize()
		if text, isError := h.callTool(2, "web", map[string]any{"query": "x"}); !isError {
			t.Errorf("non-object pipe reply produced no tool error: %q", text)
		}
	})
	t.Run("unknown-tool", func(t *testing.T) {
		_, srv := newPipeStub(t, map[string]any{"results": []any{}}, nil)
		h := startMCPHelper(t, helperAtPipe(srv.URL))
		h.initialize()
		reply := h.request(map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": "web_hack", "arguments": map[string]any{}},
		})
		errBody, ok := reply["error"].(map[string]any)
		if !ok {
			t.Fatalf("unknown tool reply = %v, want a -32602 error", reply)
		}
		if code, _ := errBody["code"].(float64); code != -32602 {
			t.Errorf("unknown tool error = %v, want code -32602", errBody)
		}
	})
}

// TestWebfetchMCPDispatch pins the single tool's routing: url reads, query
// searches, neither teaches (a tool error carrying the flow guidance, so the
// model can correct itself), and a confused both-arguments call reads — the
// specific intent wins, deterministically, and the pipe never sees the query.
func TestWebfetchMCPDispatch(t *testing.T) {
	t.Run("no-input-teaches", func(t *testing.T) {
		stub, srv := newPipeStub(t, map[string]any{"results": []any{}}, nil)
		h := startMCPHelper(t, helperAtPipe(srv.URL))
		h.initialize()
		text, isError := h.callTool(2, "web", map[string]any{})
		if !isError {
			t.Fatalf("empty-argument call succeeded: %q", text)
		}
		for _, frag := range []string{"pass query", "or url", "Search first, then read"} {
			if !strings.Contains(text, frag) {
				t.Errorf("guidance missing %q:\n%s", frag, text)
			}
		}
		if seen := stub.requestsOn(); len(seen) != 0 {
			t.Errorf("empty-argument call hit the pipe: %+v", seen)
		}
	})
	t.Run("url-wins-when-both", func(t *testing.T) {
		stub, srv := newPipeStub(t, map[string]any{"results": []any{
			map[string]any{"title": "t", "url": "https://x.example/", "content": "c"},
		}}, staticReply(map[string]any{
			"url": "https://open-home.example/docs", "text": "page text", "via": "direct",
		}))
		h := startMCPHelper(t, helperAtPipe(srv.URL))
		h.initialize()
		text, isError := h.callTool(2, "web", map[string]any{
			"query": "open home server", "url": "https://open-home.example/docs",
		})
		if isError {
			t.Fatalf("both-argument call errored: %q", text)
		}
		if !strings.Contains(text, "page text") {
			t.Errorf("both-argument call did not read the url: %q", text)
		}
		seen := stub.requestsOn()
		if len(seen) != 1 || seen[0].path != webPipeFetchPath {
			t.Fatalf("pipe saw %+v, want exactly one POST %s (the query must not ride along)",
				seen, webPipeFetchPath)
		}
	})
}
