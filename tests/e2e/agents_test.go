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
	auditProcesses(t)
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

// TestRunBothAgentsRoundTrip starts Hermes, health-checks it, switches the
// same sandbox to OpenCode and drives a prompt through the stub LLM.
func TestRunBothAgentsRoundTrip(t *testing.T) {
	auditProcesses(t)
	ensureGolden(t)
	// create already queues the boot job; starting again would 409.
	sb, j := createSandboxWithJob(t, sandboxOptions{Name: "Both Agents", Agent: "hermes"})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("hermes start = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", sb.Ports.AgentWeb)
	if err := waitHTTP(healthURL, 60*time.Second); err != nil {
		t.Fatalf("Hermes /health: %v", err)
	}

	// Switch agents; the panel persists settings and bounces the VM.
	j = patchSettings(t, sb.ID, map[string]any{"agent": "opencode"})
	if j.ID != "" {
		if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
			t.Fatalf("switch to OpenCode = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
		}
	}

	infoURL := fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb)
	if err := waitHTTP(infoURL, 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info: %v", err)
	}
	code, body := httpGet(infoURL, "")
	if code != http.StatusUnauthorized {
		t.Fatalf("/api/info without auth = %d: %s", code, body)
	}
	password := sandboxPassword(t, sb.ID) // never echoed into the matrix
	code, body = httpGet(infoURL, password)
	if code != http.StatusOK || !strings.Contains(string(body), "version") {
		t.Fatalf("/api/info with auth = %d: %s", code, body)
	}

	reply := opencodePrompt(t, sb.Ports.AgentWeb, password, "PONG")
	if !strings.Contains(reply, "PONG") {
		t.Fatalf("prompt reply = %q, want the stub's PONG", reply)
	}
	t.Logf("OpenCode round trip through the stub LLM succeeded")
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

func opencodePrompt(t *testing.T, port int, password, text string) string {
	t.Helper()
	root := fmt.Sprintf("http://127.0.0.1:%d", port)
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
	for time.Now().Before(deadline) {
		raw := opencodeRequest(t, http.MethodGet,
			root+"/api/session/"+session.ID+"/message", password, nil)
		if strings.Contains(string(raw), "PONG") {
			return string(raw)
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatal("assistant message never contained the stub's PONG reply")
	return ""
}
