package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Response contract: {"logs":[{"name":…,"text":…}]} in the fixed order
// boot, proxy, registry, fs, net; missing or empty files are omitted; each
// text is the last tailBytes (default 65536) bytes, UTF-8-sanitized and
// passed through jobs.Redact.

type logsResp struct {
	Logs []struct {
		Name string `json:"name"`
		Text string `json:"text"`
	} `json:"logs"`
}

func logsNamesResp(resp logsResp) []string {
	names := make([]string, 0, len(resp.Logs))
	for _, l := range resp.Logs {
		names = append(names, l.Name)
	}
	return names
}

func getLogs(t *testing.T, h http.Handler, id string) (int, logsResp, []byte) {
	t.Helper()
	code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+id+"/logs", nil)
	var resp logsResp
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode logs body %q: %v", body, err)
	}
	return code, resp, body
}

// logsTestSandbox registers a sandbox and returns its instance paths. The
// instance dir itself is NOT created — that is what create/start do in real
// life — so tests asking for "no instance dir" ask for a registered sandbox.
func logsTestSandbox(t *testing.T, svc *sandboxService) (*sandbox.Sandbox, sandbox.Paths) {
	t.Helper()
	sb, err := svc.reg.Create("logs demo", t.TempDir(), sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	return sb, svc.paths(sb)
}

func writeInstanceLog(t *testing.T, p sandbox.Paths, file string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLogsTailsLastSixtyFourKiB: a 70 KiB boot log comes back as exactly the
// last 64 KiB — the oldest 6 KiB are dropped, the payload never grows with
// the file.
func TestLogsTailsLastSixtyFourKiB(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, p := logsTestSandbox(t, svc)
	// Fillers avoid hex letters: jobs.Redact would (correctly) flag a
	// 48+ run of hex letters as a generated-secret shape.
	content := append(bytes.Repeat([]byte("Z"), 6*1024), bytes.Repeat([]byte("y"), 64*1024)...)
	writeInstanceLog(t, p, p.QEMULog, content)

	code, resp, body := getLogs(t, h, sb.ID)
	if code != http.StatusOK {
		t.Fatalf("GET logs = %d %s", code, body)
	}
	if got := logsNamesResp(resp); len(got) != 1 || got[0] != "boot" {
		t.Fatalf("logs = %v, want only boot", got)
	}
	want := strings.Repeat("y", 64*1024)
	if resp.Logs[0].Text != want {
		t.Errorf("text = %d bytes (starts %q), want the last 65536 bytes verbatim",
			len(resp.Logs[0].Text), firstChars(resp.Logs[0].Text, 12))
	}
}

func firstChars(s string, n int) string {
	if len(s) < n {
		return s
	}
	return s[:n]
}

// TestLogsOrderAndOmits: response names follow the fixed order
// boot,proxy,registry,fs,net regardless of creation order; a missing file
// (virtiofsd.log) and an empty one (registry.log) are omitted.
func TestLogsOrderAndOmits(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, p := logsTestSandbox(t, svc)
	writeInstanceLog(t, p, p.HostProxyLog, []byte("net line\n"))
	writeInstanceLog(t, p, p.HAProxyLog, []byte("proxy line\n"))
	writeInstanceLog(t, p, p.RegistryLog, nil) // exists but empty
	writeInstanceLog(t, p, p.QEMULog, []byte("boot line 1\nboot line 2\n"))
	// p.VirtiofsdLog is never written.

	code, resp, body := getLogs(t, h, sb.ID)
	if code != http.StatusOK {
		t.Fatalf("GET logs = %d %s", code, body)
	}
	got := logsNamesResp(resp)
	want := []string{"boot", "proxy", "net"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("names = %v, want %v (empty and missing files omitted)", got, want)
	}
	texts := []string{resp.Logs[0].Text, resp.Logs[1].Text, resp.Logs[2].Text}
	wantTexts := []string{"boot line 1\nboot line 2\n", "proxy line\n", "net line\n"}
	for i := range want {
		if texts[i] != wantTexts[i] {
			t.Errorf("logs[%d].text = %q, want %q", i, texts[i], wantTexts[i])
		}
	}
}

// TestLogsReplacesInvalidUTF8: undecodable bytes become U+FFFD one-for-one.
func TestLogsReplacesInvalidUTF8(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, p := logsTestSandbox(t, svc)
	writeInstanceLog(t, p, p.QEMULog, []byte("ok\xff\xfe\xfd end\n"))

	code, resp, body := getLogs(t, h, sb.ID)
	if code != http.StatusOK {
		t.Fatalf("GET logs = %d %s", code, body)
	}
	if len(resp.Logs) != 1 || resp.Logs[0].Text != "ok\uFFFD\uFFFD\uFFFD end\n" {
		t.Errorf("logs = %+v, want text %q", resp.Logs, "ok\uFFFD\uFFFD\uFFFD end\n")
	}
}

// TestLogsRedactsSecrets: the exact input/output pair from jobs' own secret
// test (jobs_test.go TestJobRedactsSecrets) stays redacted on the wire.
func TestLogsRedactsSecrets(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, p := logsTestSandbox(t, svc)
	secret := strings.Repeat("a1b2c3d4", 6) // 48 lowercase hex, jobs.RandomSecret shape
	writeInstanceLog(t, p, p.RegistryLog, []byte("OPENCODE_PASSWORD="+secret+"\n"))

	code, resp, body := getLogs(t, h, sb.ID)
	if code != http.StatusOK {
		t.Fatalf("GET logs = %d %s", code, body)
	}
	if len(resp.Logs) != 1 || resp.Logs[0].Name != "registry" {
		t.Fatalf("logs = %+v, want a single registry entry", resp.Logs)
	}
	if resp.Logs[0].Text != "OPENCODE_PASSWORD=[REDACTED]\n" {
		t.Errorf("text = %q, want %q", resp.Logs[0].Text, "OPENCODE_PASSWORD=[REDACTED]\n")
	}
	if strings.Contains(string(body), secret) {
		t.Errorf("response leaked the secret: %s", body)
	}
}

// TestLogsTailBytesSeam: shrinking tailBytes shrinks the payload too (and a
// shorter file is returned whole, never seeked before 0).
func TestLogsTailBytesSeam(t *testing.T) {
	orig := tailBytes
	t.Cleanup(func() { tailBytes = orig })
	tailBytes = 8

	svc, h, _, _ := newTestService(t)
	sb, p := logsTestSandbox(t, svc)
	writeInstanceLog(t, p, p.QEMULog, []byte("0123456789"))
	writeInstanceLog(t, p, p.HAProxyLog, []byte("abc"))

	code, resp, body := getLogs(t, h, sb.ID)
	if code != http.StatusOK {
		t.Fatalf("GET logs = %d %s", code, body)
	}
	if len(resp.Logs) != 2 {
		t.Fatalf("logs = %+v, want boot+proxy", resp.Logs)
	}
	if resp.Logs[0].Text != "23456789" {
		t.Errorf("boot text = %q, want %q", resp.Logs[0].Text, "23456789")
	}
	if resp.Logs[1].Text != "abc" {
		t.Errorf("proxy text = %q, want the whole short file", resp.Logs[1].Text)
	}
}

// TestLogsNoInstanceDir: a registered sandbox that never booted answers 200
// with an empty (not null) list.
func TestLogsNoInstanceDir(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, _ := logsTestSandbox(t, svc)

	code, resp, body := getLogs(t, h, sb.ID)
	if code != http.StatusOK {
		t.Fatalf("GET logs = %d %s", code, body)
	}
	if len(resp.Logs) != 0 {
		t.Errorf("logs = %+v, want empty", resp.Logs)
	}
	if !bytes.Contains(body, []byte(`"logs":[]`)) {
		t.Errorf("body = %s, want an empty logs array (not null)", body)
	}
}

// TestLogsUnknownSandbox: unknown ids get the standard registry 404.
func TestLogsUnknownSandbox(t *testing.T) {
	_, h, _, _ := newTestService(t)
	code, _, body := getLogs(t, h, "nosuchid")
	if code != http.StatusNotFound {
		t.Fatalf("GET logs for unknown id = %d %s, want 404", code, body)
	}
}

// TestLogsSkipsNonRegularFiles: a FIFO named like a log is omitted, not
// opened — opening it without O_NONBLOCK would block the handler forever.
func TestLogsSkipsNonRegularFiles(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, p := logsTestSandbox(t, svc)
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p.QEMULog, 0o600); err != nil {
		t.Fatal(err)
	}
	writeInstanceLog(t, p, p.HAProxyLog, []byte("proxy line\n"))

	code, resp, body := getLogs(t, h, sb.ID)
	if code != http.StatusOK {
		t.Fatalf("GET logs = %d %s", code, body)
	}
	if got := logsNamesResp(resp); len(got) != 1 || got[0] != "proxy" {
		t.Errorf("logs = %v, want only proxy (the FIFO must be omitted, not opened)", got)
	}
}
