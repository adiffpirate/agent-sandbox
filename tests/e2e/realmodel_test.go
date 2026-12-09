package e2e

// Real-model live smoke: the one matrix the stub-LLM suite cannot run.
// With the harness pointed at a live OpenAI-compatible upstream
// (E2E_LLM_HOST/E2E_LLM_PORT/E2E_LLM_KEY/E2E_LLM_MODEL in the env, see
// harness.go), this boots a web-on model-only sandbox and lets the real
// model drive each agent (OpenCode via its session API, Hermes via the
// webui's synchronous /api/chat) through an actual web search + page read via
// the appliance's pipe. Skipped unless E2E_REAL_MODEL=1 — like every
// sibling it also needs the E2E_LIVE gate from TestMain.
//
// Evidence chain per agent, strongest first:
//
//	(A) Ledger admission (exact): after the reply, the host re-fetches the
//	    URL the agent claims through the SAME per-slot listener. The
//	    per-sandbox search ledger (TTL 1h) is the only thing that can admit
//	    it, and nothing in this test runs a search beforehand — a model
//	    that faked the answer without calling the tool has an empty ledger
//	    in front of it and gets the §6 refusal. Admission proves a real
//	    web_search on that sandbox produced that URL.
//	(B) Quote provenance (strong): the reply must verbatim-quote the head
//	    of the fetched page; compared against trafilatura's extraction of
//	    the same URL fetched host-side over the same ladder. The query is
//	    deliberately chosen to surface vendor/news pages outside model
//	    training data, so a matching 6-word window cannot come from memory.
//	    It could theoretically come from a long search snippet — that is
//	    why (A) stays the load-bearing check and the agent is told to use
//	    the fetch tool, whose failure it must self-report (REALPIPE-ERROR).
//	(C) OpenCode-only: the guest OpenCode log must show the asb-web MCP
//	    server connected with its one tool (already pinned in
//	    TestWebModelOnlyPipe; re-pinned here as the live-model witness).
//	(D) Hermes-only soft: the asb plugin logs "asb search ... results";
//	    logged when found, never the load-bearing proof (log plumbing of a
//	    third-party bundle is not this product's contract).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	realMarkerURL   = "REALPIPE-URL:"
	realMarkerQuote = "REALPIPE-QUOTE:"
	realMarkerErr   = "REALPIPE-ERROR:"

	// realPipeQuery targets the Current Events portal: wikipedia answers on
	// every ladder leg (tor exits are never walled there), and the portal
	// body is rewritten around UTC midnight, so its head is outside the
	// model's memory — a matching verbatim quote can only come from the
	// fetch that just ran. (raspberrypi.com was tried first and proved
	// bot-walled for BOTH tor exits and direct from this network; with the
	// archive leg down it is unreadable, so the smoke stays off vendor
	// sites.)
	realPipeQuery = "current events wikipedia portal"
)

func realPipePrompt() string {
	return fmt.Sprintf(`You have exactly one web tool — on some agents it is named web, on others web_search. It searches the web and reads pages. Do exactly this, in this order:
1. Call it with the query: %s
2. Take the FIRST search result's URL.
3. Call it again with that url to read the page. If the read reports a transport error, retry it once; report REALPIPE-ERROR only if the web tool keeps failing.
4. End your reply with exactly these two lines:
%s <the URL you fetched>
%s <the first 10 words of the fetched page text, copied word for word>
Never answer from memory. If the web tool errors, put the last tool error text verbatim on one line starting %s instead.`,
		realPipeQuery, realMarkerURL, realMarkerQuote, realMarkerErr)
}

func requireRealModel(t *testing.T) {
	t.Helper()
	if os.Getenv("E2E_REAL_MODEL") != "1" {
		t.Skip("real-model smoke needs E2E_REAL_MODEL=1 (plus E2E_LLM_HOST/E2E_LLM_PORT/E2E_LLM_KEY/E2E_LLM_MODEL)")
	}
	for _, k := range []string{"E2E_LLM_HOST", "E2E_LLM_PORT", "E2E_LLM_MODEL"} {
		if os.Getenv(k) == "" {
			t.Skipf("real-model smoke needs %s", k)
		}
	}
}

func realPipeSandbox(t *testing.T, name, agent string) liveSandbox {
	t.Helper()
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: name, Agent: agent,
		NetworkMode: "model-only", Addons: webAddonsON(),
		Model: os.Getenv("E2E_LLM_MODEL"),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("%s create = %+v\nlogs:\n%s", agent, done, strings.Join(done.Logs, "\n"))
	}
	return sb
}

// ------------------------------ OpenCode ------------------------------

func TestRealModelOpenCodeWebSearch(t *testing.T) {
	requireRealModel(t)
	auditScenario(t)
	sb := realPipeSandbox(t, "Real Model Pipe OC", "opencode")
	infoURL := fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb)
	if err := waitHTTP(infoURL, 120*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info: %v", err)
	}
	pw := sandboxPassword(t, sb.ID)

	reply := realOpenCodePrompt(t, sb.Ports.AgentWeb, pw, realPipePrompt())
	t.Logf("OpenCode real-model reply:\n%s", truncate(reply, 2500))
	assertPipeProof(t, sb, reply)

	// (C): the pipe is the only web capability this box has — the MCP
	// server must be the connected one (same witness shape as
	// TestWebModelOnlyPipe's anchored regex).
	r := guestRunner(t, sb)
	logs := guestExecTimeout(t, r, "agent",
		"grep -h 'mcp connected' "+opencodeInternalLogGlob+" 2>/dev/null | tail -3", 60*time.Second)
	if !strings.Contains(logs, "server=asb-web") || !strings.Contains(logs, "tools=1") {
		t.Errorf("guest OpenCode log lacks the asb-web MCP connect line (server=asb-web tools=1):\n%s", truncate(logs, 1500))
	} else {
		t.Logf("guest OpenCode MCP witness: %s", strings.TrimSpace(logs))
	}
}

// realOpenCodePrompt drives a prompt through OpenCode's session API and
// waits for the final REALPIPE-shaped assistant text (the run's last
// message). The stub-era opencodePrompt waits for stub markers and cannot
// serve a live upstream.
func realOpenCodePrompt(t *testing.T, port int, password, text string) string {
	t.Helper()
	root := fmt.Sprintf("http://127.0.0.1:%d", port)
	created := opencodeRequest(t, http.MethodPost, root+"/api/session", password,
		map[string]any{"title": "real-model pipe smoke"})
	var session struct {
		ID   string `json:"id"`
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(created, &session); err != nil {
		t.Fatalf("session create = %s (%v)", created, err)
	}
	if session.ID == "" {
		session.ID = session.Data.ID
	}
	if session.ID == "" {
		t.Fatalf("session create has no id: %s", created)
	}
	opencodeRequest(t, http.MethodPost,
		root+"/api/session/"+session.ID+"/prompt", password,
		map[string]any{"text": text})

	deadline := time.Now().Add(8 * time.Minute)
	var lastRaw []byte
	for time.Now().Before(deadline) {
		lastRaw = opencodeRequest(t, http.MethodGet,
			root+"/api/session/"+session.ID+"/message", password, nil)
		for _, reply := range assistantTexts(lastRaw) {
			if strings.Contains(reply, realMarkerURL) || strings.Contains(reply, realMarkerErr) {
				return reply
			}
		}
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("no assistant REALPIPE reply within 8m; last /message payload: %s",
		truncate(string(lastRaw), 3000))
	return ""
}

// ------------------------------- Hermes -------------------------------

func TestRealModelHermesWebSearch(t *testing.T) {
	requireRealModel(t)
	auditScenario(t)
	sb := realPipeSandbox(t, "Real Model Pipe HM", "hermes")
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", sb.Ports.AgentWeb)
	if err := waitHTTP(healthURL, 180*time.Second); err != nil {
		t.Fatalf("Hermes /health: %v", err)
	}
	pw := sandboxPassword(t, sb.ID)

	client := hermesLogin(t, sb.Ports.AgentWeb, pw)
	sid := hermesNewSession(t, client, sb.Ports.AgentWeb)
	answer := hermesSyncChat(t, client, sb.Ports.AgentWeb, sid, realPipePrompt())
	t.Logf("Hermes real-model answer:\n%s", truncate(answer, 2500))
	assertPipeProof(t, sb, answer)

	// (D): soft witness that the asb backend itself ran.
	r := guestRunner(t, sb)
	logs := guestExecTimeout(t, r, "agent",
		"grep -h 'asb search' "+hermesWebuiLogGlob+" 2>/dev/null | tail -3", 60*time.Second)
	if strings.TrimSpace(logs) == "" {
		t.Logf("hermes: no 'asb search' plugin line in webui logs (bundle logging is not this product's contract); evidence rests on ledger admission + quote")
	} else {
		t.Logf("hermes asb plugin witness: %s", strings.TrimSpace(logs))
	}
}

// hermesLogin signs into the webui (POST /api/auth/login, cookie session).
// Verified against the pinned v0.52.735 bundle: password-only body, no
// CSRF needed for non-browser clients (routes.py gates CSRF on
// Origin/Referer presence only).
func hermesLogin(t *testing.T, port int, password string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	client := &http.Client{Jar: jar, Timeout: 15 * time.Minute}
	out := hermesPOST(t, client, port, "/api/auth/login", map[string]any{"password": password})
	if out["ok"] != true {
		t.Fatalf("hermes login = %+v, want ok=true", out)
	}
	return client
}

func hermesNewSession(t *testing.T, client *http.Client, port int) string {
	t.Helper()
	out := hermesPOST(t, client, port, "/api/session/new", map[string]any{})
	sid := findStringKey(out, "session_id")
	if sid == "" {
		sid = findStringKey(out, "id")
	}
	if sid == "" {
		t.Fatalf("hermes session create carries no session id: %s", truncate(fmt.Sprint(out), 1200))
	}
	return sid
}

func hermesSyncChat(t *testing.T, client *http.Client, port int, sessionID, text string) string {
	t.Helper()
	out := hermesPOST(t, client, port, "/api/chat", map[string]any{
		"session_id": sessionID, "message": text,
	})
	if e, ok := out["error"]; ok {
		t.Fatalf("hermes /api/chat error: %v", e)
	}
	answer, _ := out["answer"].(string)
	if strings.TrimSpace(answer) == "" {
		t.Fatalf("hermes /api/chat returned an empty answer: %s", truncate(fmt.Sprint(out), 1500))
	}
	if status, _ := out["status"].(string); status != "" && status != "done" {
		t.Logf("hermes chat status = %s (partial run? treat with suspicion)", status)
	}
	return answer
}

func hermesPOST(t *testing.T, client *http.Client, port int, path string, payload any) map[string]any {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	req, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d%s", port, path), bytes.NewReader(body))
	if err != nil {
		t.Fatalf("request %s: %v", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s = %d: %s", path, resp.StatusCode, truncate(string(raw), 1200))
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("POST %s body is not JSON: %s", path, truncate(string(raw), 1200))
	}
	return out
}

// findStringKey walks a decoded JSON tree for the first non-empty string
// under key (the bundle wraps creates in projections; shape is pinned by
// the failure text, not guessed silently).
func findStringKey(node any, key string) string {
	switch v := node.(type) {
	case map[string]any:
		if s, ok := v[key].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
		for _, child := range v {
			if s := findStringKey(child, key); s != "" {
				return s
			}
		}
	case []any:
		for _, child := range v {
			if s := findStringKey(child, key); s != "" {
				return s
			}
		}
	}
	return ""
}

// ---------------------------- shared proof ----------------------------

var (
	realURLRe   = regexp.MustCompile(`https?://[^\s"'<>]+`)
	realStripRe = regexp.MustCompile(`[.,;:!?\)\]']+$`)
)

// assertPipeProof runs (A) and (B) against the sandbox's own listener.
func assertPipeProof(t *testing.T, sb liveSandbox, reply string) {
	t.Helper()
	errLine := ""
	if i := strings.Index(reply, realMarkerErr); i >= 0 {
		end := strings.IndexAny(reply[i:], "\r\n")
		if end < 0 {
			end = len(reply) - i
		}
		errLine = reply[i : i+end]
	}
	urls := realExtractURLs(reply)
	if len(urls) == 0 {
		t.Fatalf("reply carries no candidate URL (no %s line?)%s: %q", realMarkerURL,
			errDiag(errLine), truncate(reply, 700))
	}
	rn := realNormalize(reply)
	lastDiag := "none"
	for _, u := range urls {
		pr, err := pipePostFetch(sb, u)
		if err != nil {
			lastDiag = fmt.Sprintf("%s: transport err %v", u, err)
			t.Logf("host fetch %s: %v", u, err)
			continue
		}
		if strings.Contains(pr.raw, offLedgerRefusalSentence) || pr.Error != "" {
			lastDiag = fmt.Sprintf("%s: refused (%s)", u, truncate(pr.raw, 200))
			continue
		}
		if strings.TrimSpace(pr.Text) == "" {
			lastDiag = fmt.Sprintf("%s: admitted but empty extraction (via=%s stale=%v)", u, pr.Via, pr.Stale)
			continue
		}
		hw := strings.Fields(realNormalize(pr.Text))
		window := 12
		if len(hw) < window {
			window = len(hw)
		}
		k := 0
		for i := window; i >= 4; i-- {
			if strings.Contains(rn, strings.Join(hw[:i], " ")) {
				k = i
				break
			}
		}
		t.Logf("PROOF (A): host fetch admitted %s via=%s (ledger hit ⇒ the agent really searched on this sandbox)", u, pr.Via)
		t.Logf("PROOF (B): page title=%q; verbatim head-window matched at %d words", truncate(pr.Title, 60), k)
		if k < 6 {
			t.Fatalf("(B) quote provenance weak: reply does not verbatim-quote the first >=6 words of the admitted page %s (best window %d). Page head: %q; reply tail: %q",
				u, k, truncate(pr.Text, 200), truncate(reply, 700))
		}
		if errLine != "" {
			t.Logf("note: reply carries a %s line, yet the proof chain passed — a reader errored and another succeeded: %s", realMarkerErr, errLine)
		}
		return
	}
	t.Fatalf("(A) no candidate URL is admitted by the per-sandbox ledger — the model faked it without a real search. Last: %s%s; reply: %q",
		lastDiag, errDiag(errLine), truncate(reply, 700))
}

func errDiag(errLine string) string {
	if errLine == "" {
		return ""
	}
	return " (" + errLine + ")"
}

func realExtractURLs(reply string) []string {
	seen := map[string]bool{}
	var out []string
	for _, u := range realURLRe.FindAllString(reply, -1) {
		u = realStripRe.ReplaceAllString(u, "")
		if u == "" || seen[u] {
			continue
		}
		// The pipe endpoint and agent-UI echoes are not evidence of a
		// public web result; skip anything local.
		if strings.Contains(u, "10.0.2.100") || strings.Contains(u, "127.0.0.1") || strings.Contains(u, "localhost") {
			continue
		}
		seen[u] = true
		out = append(out, u)
		if len(out) == 6 {
			break
		}
	}
	return out
}

// realNormalize lowercases and squashes to alphanumeric words, so the
// quote comparison survives punctuation drift without rewarding rewording.
func realNormalize(s string) string {
	s = strings.ToLower(s)
	return strings.Join(strings.Fields(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(s, " ")), " ")
}
