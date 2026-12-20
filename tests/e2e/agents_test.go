package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func assertGoldenQCOW2(t *testing.T) {
	t.Helper()
	f, err := os.Open(goldenPath())
	if err != nil {
		t.Fatalf("open golden image: %v", err)
	}
	defer f.Close()
	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil || !bytes.Equal(magic, []byte{'Q', 'F', 'I', 0xfb}) {
		t.Fatalf("golden image has no qcow2 magic: magic=%v err=%v", magic, err)
	}
}

func goldenPath() string { return stateDir + "/vm-golden-image.qcow2" }

// TestBuildGoldenLive provisions a golden image from the cached base image,
// verifies the stamp, then proves a bogus Hermes pin fails without destroying
// the last good image.
func TestBuildGoldenLive(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	st := fetchState(t)
	if !st.Golden.Present || st.Golden.Stamp == nil {
		t.Fatalf("golden image missing after build: %+v", st.Golden)
	}
	if st.Golden.Stamp.Builder != "go" || st.Golden.Stamp.Hermes == "" {
		t.Fatalf("stamp = %+v, want builder=go and a Hermes version", st.Golden.Stamp)
	}
	t.Logf("golden stamp: builder=%s hermes=%s", st.Golden.Stamp.Builder, st.Golden.Stamp.Hermes)
	assertGoldenQCOW2(t)

	// An unresolvable Hermes pin must fail on the host (no 40-minute guest
	// boot) and must leave the previous image usable.
	j := postJob(t, "/api/server/build", map[string]any{
		"stopAll": true,
		"pins":    map[string]any{"hermesWebuiPin": "definitely-not-a-tag"},
	})
	done := streamJob(t, j.ID, jobTimeout)
	if done.Status != "error" {
		t.Fatalf("bogus-pin build = %+v, want error", done)
	}
	if !strings.Contains(strings.ToLower(done.Error), "hermes") {
		t.Fatalf("bogus-pin error does not name Hermes resolution: %q", done.Error)
	}
	t.Logf("bogus-pin job error: %s", done.Error)
	assertGoldenQCOW2(t)
	if _, err := os.Stat(goldenPath() + ".previous"); !os.IsNotExist(err) {
		t.Fatalf("stashed previous golden image survived: %v", err)
	}
}

// TestRunBothAgentsRoundTrip starts Hermes, health-checks it, pins the
// public AgentWeb port's session gate (cookie-less 401) and its proxied
// answer (household session cookie reaches the guest agent), switches the
// same sandbox to OpenCode and drives a prompt through the stub LLM over
// the loopback upstream, then proves the agent listener FOLLOWED the
// switch: a household-session GET on the public port answers 200 from the
// rebuilt OpenCode handler (the stale hermes-phase listener cannot).
func TestRunBothAgentsRoundTrip(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	// create already queues the boot job; starting again would 409.
	sb, j := createSandboxWithJob(t, sandboxOptions{Name: "Both Agents", Agent: "hermes"})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("hermes start = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	healthURL := agentUpstream(sb) + "/health"
	if err := waitHTTP(healthURL, 60*time.Second); err != nil {
		t.Fatalf("Hermes /health: %v", err)
	}

	// The public AgentWeb port is the session+CSRF-gated Homebase proxy
	// (internal/agentproxy), NOT the raw agent: a cookie-less GET must hit
	// the session gate and answer 401 with the session-ended page — never
	// 200. Redirects are off on the client, so a redirect escape would
	// surface as 302 and fail this assertion; the body check is what
	// separates the proxy's gate from a bare agent auth challenge (the copy
	// is pinned unit-side in internal/agentproxy/handler_test.go).
	gatedWeb := fmt.Sprintf("http://127.0.0.1:%d", sb.Ports.AgentWeb)
	gated := newClient(false)
	gated.Timeout = requestBudget
	gatedReq, err := http.NewRequest(http.MethodGet, gatedWeb+"/api/info", nil)
	if err != nil {
		t.Fatal(err)
	}
	gatedResp, err := gated.Do(gatedReq)
	if err != nil {
		t.Fatalf("cookie-less GET on the gated agent port: %v", err)
	}
	gatedBody, _ := io.ReadAll(io.LimitReader(gatedResp.Body, 1<<20))
	gatedResp.Body.Close()
	if gatedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie-less GET %s/api/info = %d, want 401 from the Homebase session gate: %s",
			gatedWeb, gatedResp.StatusCode, truncate(string(gatedBody), 300))
	}
	if !strings.Contains(string(gatedBody), "Your Homebase session ended. Sign in to open this assistant.") {
		t.Fatalf("gated 401 body is not the session-ended page: %s", truncate(string(gatedBody), 300))
	}
	t.Logf("cookie-less GET on AgentWeb :%d answered 401 from the session gate", sb.Ports.AgentWeb)

	// With the household session cookie the same port proxies to the real
	// guest agent: the proxy injects its server-side Hermes session and the
	// unauthenticated /health endpoint answers 200 (the endpoint the daemon's
	// own WaitHermes polls over the loopback upstream). The jar is
	// authClient's — as_session is host-scoped and port-insensitive — and
	// redirects stay off so the answer is the proxy's own.
	proxied := &http.Client{
		Jar:     authClient.Jar,
		Timeout: requestBudget,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	proxiedResp, err := proxied.Get(gatedWeb + "/health")
	if err != nil {
		t.Fatalf("panel-session GET on the gated agent port: %v", err)
	}
	proxiedBody, _ := io.ReadAll(io.LimitReader(proxiedResp.Body, 1<<20))
	proxiedResp.Body.Close()
	if proxiedResp.StatusCode != http.StatusOK {
		t.Fatalf("panel-session GET %s/health = %d, want 200 through the proxy: %s",
			gatedWeb, proxiedResp.StatusCode, truncate(string(proxiedBody), 300))
	}
	t.Logf("panel-session GET on AgentWeb :%d proxied to the guest agent (200)", sb.Ports.AgentWeb)

	// Switch agents; the panel persists settings and bounces the VM.
	j = patchSettings(t, sb.ID, map[string]any{"agent": "opencode"})
	if j.ID != "" {
		if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
			t.Fatalf("switch to OpenCode = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
		}
	}

	infoURL := agentUpstream(sb) + "/api/info"
	if err := waitHTTP(infoURL, 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info: %v", err)
	}
	// OpenCode's OWN auth challenge on the loopback upstream: 401 without the
	// Basic credential (the gated proxy's session 401 is pinned above).
	code, body := httpGet(infoURL, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("/api/info without auth = %d: %s", code, body)
	}
	password := sandboxPassword(t, sb.ID) // never echoed into the matrix
	code, body = httpGet(infoURL, password)
	if code != http.StatusOK || !strings.Contains(string(body), "version") {
		t.Fatalf("/api/info with auth = %d: %s", code, body)
	}

	// The prompt deliberately contains no PONG: the stub LLM (tests/dev/
	// stub-llm.py) answers with its distinctive negative line whenever the
	// last USER message it received lacks PONG. That line can only exist if
	// the prompt text travelled host -> agent -> stub LLM and the completion
	// came back, and assistantTexts pins it to an assistant-role message, so
	// the user echo of the prompt can never satisfy the assertion.
	reply := opencodePrompt(t, sb, password, "PING")
	if !strings.Contains(reply, "stub-llm: no PONG in last user message") {
		t.Fatalf("assistant reply = %q, want the stub's negative reply line", reply)
	}
	t.Logf("OpenCode round trip through the stub LLM succeeded")

	// The listener followed the switch. The agent proxy captures the sandbox's
	// agent at bind time, so the settings PATCH's rebuild is what puts the
	// OpenCode handler back on the public AgentWeb port: a household-session
	// GET on /api/info there answers 200 with the OpenCode payload — the
	// proxy injects the Basic credential server-side (the loopback 401/200
	// pair above pins this endpoint's auth contract; /health is the
	// Hermes-side unauthenticated endpoint, /api/info is the OpenCode-side
	// equivalent). A stale hermes-phase listener could NOT answer here: its
	// server-side Hermes login against OpenCode fails, and the handler
	// answers 502/503 without a usable upstream answer.
	rebuiltResp, err := proxied.Get(gatedWeb + "/api/info")
	if err != nil {
		t.Fatalf("panel-session GET on the rebuilt agent port: %v", err)
	}
	rebuiltBody, _ := io.ReadAll(io.LimitReader(rebuiltResp.Body, 1<<20))
	rebuiltResp.Body.Close()
	if rebuiltResp.StatusCode != http.StatusOK || !strings.Contains(string(rebuiltBody), "version") {
		t.Fatalf("panel-session GET %s/api/info = %d after the agent switch, want 200 with the OpenCode payload through the REBUILT listener: %s",
			gatedWeb, rebuiltResp.StatusCode, truncate(string(rebuiltBody), 300))
	}
	t.Logf("panel-session GET on AgentWeb :%d proxied to the switched OpenCode agent (200) — the listener followed the switch", sb.Ports.AgentWeb)
}

func sandboxPassword(t *testing.T, id string) string {
	t.Helper()
	code, raw := request(context.Background(), authClient, http.MethodGet,
		"/api/sandboxes/"+id+"/password", nil)
	decodeOK(t, code, raw, &map[string]any{})
	var got struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.Password == "" {
		t.Fatalf("password response is missing a secret: err=%v", err)
	}
	return got.Password
}

func httpGet(url, password string) (int, []byte) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, []byte(err.Error())
	}
	if password != "" {
		req.SetBasicAuth("opencode", password)
	}
	client := &http.Client{Timeout: requestBudget}
	resp, err := client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body
}

func opencodeRequest(t *testing.T, method, url, password string, body any) []byte {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("opencode", password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: requestBudget}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("%s %s = %d: %s", method, url, resp.StatusCode, raw)
	}
	return raw
}

func opencodePrompt(t *testing.T, sb liveSandbox, password, text string) string {
	t.Helper()
	root := agentUpstream(sb)
	created := opencodeRequest(t, http.MethodPost, root+"/api/session", password,
		map[string]any{"title": "e2e round trip"})
	// OpenCode V2 wraps the session in a `data` object; older shapes put the
	// id at the top level. Accept either.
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

	deadline := time.Now().Add(2 * time.Minute)
	var lastRaw []byte
	for time.Now().Before(deadline) {
		lastRaw = opencodeRequest(t, http.MethodGet,
			root+"/api/session/"+session.ID+"/message", password, nil)
		replies := assistantTexts(lastRaw)
		for _, reply := range replies {
			if strings.Contains(reply, "stub-llm:") {
				return reply
			}
		}
		if len(replies) > 0 {
			t.Logf("assistant texts so far: %q", replies)
		}
		time.Sleep(2 * time.Second)
	}
	// Dumping the final payload makes any shape drift diagnosable from the
	// retained log alone (see the I-2 finding: an opaque assertion text hid
	// exactly this for a whole run).
	t.Fatalf("no assistant message carried the stub LLM's reply; last /message payload: %s",
		truncate(string(lastRaw), 3000))
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + " …(truncated)"
}

// assistantTexts pulls the text of ASSISTANT messages out of OpenCode's
// message-list payload. The role/tag filter is what makes the round-trip
// assertion meaningful: the user message in the same list echoes the prompt
// text. Two API generations are accepted (adaptation 8's shape study):
//   - v1: bare array (or {"data":…} envelope) of {info:{role}, parts:[…]}
//     or flat {role, parts:[…]}; text lives in parts[].text.
//   - v2 (the 2.x "HttpApi" surface): {"data": {items/messages: […]}} pages
//     of tagged-union messages discriminated by type:"user"/"assistant",
//     with text in content:[{type:"text", text}].
func assistantTexts(raw []byte) []string {
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil
	}
	if envelope, ok := root.(map[string]any); ok {
		if data, ok := envelope["data"]; ok {
			root = data
		}
		if page, ok := root.(map[string]any); ok {
			if items, ok := page["items"]; ok {
				root = items
			} else if messages, ok := page["messages"]; ok {
				root = messages
			}
		}
	}
	items, ok := root.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range items {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if !assistantMessage(msg) {
			continue
		}
		for _, key := range []string{"parts", "content"} {
			parts, _ := msg[key].([]any)
			for _, part := range parts {
				p, ok := part.(map[string]any)
				if !ok {
					continue
				}
				if kind, ok := p["type"].(string); ok && kind != "text" {
					continue
				}
				if text, ok := p["text"].(string); ok && text != "" {
					out = append(out, text)
				}
			}
		}
	}
	return out
}

// assistantMessage recognizes both discriminator styles: v1 role ("info"
// nested or flat) and the v2 message tag type:"assistant".
func assistantMessage(msg map[string]any) bool {
	for _, key := range []string{"role", "type"} {
		if tag, ok := msg[key].(string); ok && tag == "assistant" {
			return true
		}
	}
	if info, ok := msg["info"].(map[string]any); ok {
		if role, ok := info["role"].(string); ok && role == "assistant" {
			return true
		}
	}
	return false
}
