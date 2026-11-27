package guest

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

const fixturePassword = "fixture-password"

func task9Fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "tests", "fixtures", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(data)
}

type execCall struct {
	user  string
	cmd   string
	quiet bool
}

type opencodeRunner struct {
	calls  []execCall
	copies []string
	reply  func(user, cmd string, quiet bool) (string, error)
}

func (r *opencodeRunner) Exec(user, cmd string, quiet bool) (string, error) {
	r.calls = append(r.calls, execCall{user: user, cmd: cmd, quiet: quiet})
	if r.reply != nil {
		return r.reply(user, cmd, quiet)
	}
	return "", nil
}

func (r *opencodeRunner) StreamOut(user, cmd string, w io.Writer) error {
	r.calls = append(r.calls, execCall{user: user, cmd: cmd + "|stream"})
	return nil
}

func (r *opencodeRunner) CopyToVM(src, dest, mode string) error {
	r.copies = append(r.copies, src+"|"+dest+"|"+mode)
	return nil
}

func (r *opencodeRunner) commands(substr string) []execCall {
	var out []execCall
	for _, c := range r.calls {
		if strings.Contains(c.cmd, substr) {
			out = append(out, c)
		}
	}
	return out
}

func stubSleep(t *testing.T) *int32 {
	t.Helper()
	old := opencodeSleep
	count := new(int32)
	opencodeSleep = func(time.Duration) { atomic.AddInt32(count, 1) }
	t.Cleanup(func() { opencodeSleep = old })
	return count
}

func testServer(t *testing.T, handler http.HandlerFunc) sandbox.Ports {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return sandbox.Ports{AgentWeb: port, AgentVM: 19090}
}

// TestOpenCodeConfigFixture pins the complete config JSON against the capture
// of bash's opencode_config_json code 124000 local.
func TestOpenCodeConfigFixture(t *testing.T) {
	got := OpenCodeConfigJSON("code", 124000, "local")
	if want := task9Fixture(t, "opencode-config.json"); got != want {
		t.Fatalf("OpenCodeConfigJSON =\n%s\nwant fixture:\n%s", got, want)
	}
}

// TestOpenCodeConfigOutputHalfContext checks the parsed output limit and that
// an empty API key falls back to the same "local" literal as bash's ${3:-local}.
func TestOpenCodeConfigOutputHalfContext(t *testing.T) {
	var doc struct {
		Model     string `json:"model"`
		Providers map[string]struct {
			Settings struct {
				APIKey string `json:"apiKey"`
			} `json:"settings"`
			Models map[string]struct {
				Limit struct {
					Context int `json:"context"`
					Output  int `json:"output"`
				} `json:"limit"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(OpenCodeConfigJSON("code", 124000, "")), &doc); err != nil {
		t.Fatalf("config is not valid JSON: %v", err)
	}
	if doc.Model != "local/code" {
		t.Errorf("model = %q, want local/code", doc.Model)
	}
	if got := doc.Providers["local"].Settings.APIKey; got != "local" {
		t.Errorf("apiKey with empty input = %q, want local", got)
	}
	limit := doc.Providers["local"].Models["code"].Limit
	if limit.Context != 124000 || limit.Output != 62000 {
		t.Fatalf("limit = %+v, want context 124000 output 62000", limit)
	}
}

// TestOpenCodeUnitFixture pins the complete systemd unit against the capture
// of bash's opencode_unit_text with AGENT_VM_PORT=19090.
func TestOpenCodeUnitFixture(t *testing.T) {
	got := OpenCodeUnit(19090)
	if want := task9Fixture(t, "opencode-unit"); got != want {
		t.Fatalf("OpenCodeUnit =\n%s\nwant fixture:\n%s", got, want)
	}
	for _, line := range []string{
		"ProtectSystem=full", "ProtectKernelTunables=yes", "ProtectKernelLogs=yes",
		"PrivateTmp=yes", "LimitNOFILE=65536", "EnvironmentFile=/etc/opencode/server.env",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("unit lost hardening/setting line %q", line)
		}
	}
}

// TestOpenCodeEnvFixture pins the two-line env file order.
func TestOpenCodeEnvFixture(t *testing.T) {
	got := OpenCodeEnvText(fixturePassword)
	if want := task9Fixture(t, "opencode-env"); got != want {
		t.Fatalf("OpenCodeEnvText = %q, want fixture %q", got, want)
	}
}

// TestEnsureAgentDownRefuses fails closed when an active unit cannot be
// stopped: ErrAgentStillActive must be the wrapped error.
func TestEnsureAgentDownRefuses(t *testing.T) {
	r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			return "active\n", nil
		}
		return "", nil
	}}
	err := EnsureAgentDown(r, "hermes-webui")
	if !errors.Is(err, ErrAgentStillActive) {
		t.Fatalf("EnsureAgentDown error = %v, want ErrAgentStillActive", err)
	}
	if !strings.HasSuffix(err.Error(), "refusing to run two agents at once.") {
		t.Errorf("error = %q, want suffix 'refusing to run two agents at once.'", err)
	}
	if len(r.commands("systemctl stop hermes-webui")) != 1 {
		t.Errorf("expected one stop attempt, calls: %+v", r.calls)
	}
	if len(r.commands("systemctl is-active hermes-webui")) != 2 {
		t.Errorf("expected pre/post is-active probes, calls: %+v", r.calls)
	}
}

// TestEnsureAgentDownSeesActiveThroughSSHChatter: the one-agent invariant must
// not be defeated by OpenSSH's warning/footer in CombinedOutput.
func TestEnsureAgentDownSeesActiveThroughSSHChatter(t *testing.T) {
	noisy := "Warning: Permanently added '[127.0.0.1]:2222' (ED25519) to the list of known hosts.\r\n" +
		"active\r\nConnection to 127.0.0.1 closed.\r\n"
	r := &opencodeRunner{reply: func(_, cmd string, _ bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			return noisy, nil
		}
		return "", nil
	}}
	if err := EnsureAgentDown(r, "opencode"); !errors.Is(err, ErrAgentStillActive) {
		t.Fatalf("EnsureAgentDown = %v, want ErrAgentStillActive", err)
	}
}

func TestEnsureAgentDownStopsActiveUnit(t *testing.T) {
	probes := 0
	r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			probes++
			if probes == 1 {
				return "active\n", nil
			}
			return "inactive\n", nil
		}
		return "", nil
	}}
	if err := EnsureAgentDown(r, "hermes-webui"); err != nil {
		t.Fatalf("EnsureAgentDown = %v", err)
	}
	if probes != 2 || len(r.commands("systemctl stop hermes-webui")) != 1 {
		t.Errorf("probes=%d stop calls=%d, want 2 and 1", probes, len(r.commands("systemctl stop hermes-webui")))
	}
	for _, c := range r.calls {
		if !c.quiet || c.user != "root" {
			t.Errorf("EnsureAgentDown call = %+v, want quiet root", c)
		}
	}
}

func TestEnsureAgentDownInactiveIsNoop(t *testing.T) {
	r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		return "inactive\n", nil
	}}
	if err := EnsureAgentDown(r, "hermes-webui"); err != nil {
		t.Fatalf("EnsureAgentDown = %v", err)
	}
	if len(r.calls) != 1 || strings.Contains(r.calls[0].cmd, "systemctl stop") {
		t.Fatalf("idle unit should only be probed, calls: %+v", r.calls)
	}
}

// TestStartOpenCodeQuietInstall checks the single quiet Exec install chain,
// its base64 payloads and that no echoed command carries the password.
func TestStartOpenCodeQuietInstall(t *testing.T) {
	stubSleep(t)
	ports := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"2.2.7","urls":["http://127.0.0.1:19090","http://10.0.2.15:19090"]}`)
	})
	r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		if strings.Contains(cmd, "is-active") {
			return "inactive\n", nil
		}
		return "", nil
	}}
	e := &sandbox.Env{OpenCodePassword: fixturePassword}
	if err := StartOpenCode(r, ports, "code", 124000, e); err != nil {
		t.Fatalf("StartOpenCode = %v", err)
	}
	if len(r.calls) == 0 || !strings.Contains(r.calls[0].cmd, "systemctl disable --now hermes-webui") {
		t.Fatalf("DisableIdle must come first, calls: %+v", r.calls)
	}
	var installs []execCall
	for _, c := range r.calls {
		if strings.Contains(c.cmd, "base64 -d") {
			installs = append(installs, c)
		}
	}
	if len(installs) != 1 || !installs[0].quiet || installs[0].user != "root" {
		t.Fatalf("want exactly one quiet root install chain, got %+v", installs)
	}
	chain := installs[0].cmd
	for _, frag := range []string{
		"server.env", "chmod 0600", "chmod 0644", "systemctl daemon-reload",
		"systemctl enable opencode", "systemctl restart opencode", "sync",
		"umask 077", "install -d -m 0755 /etc/opencode", "chown agent:agent",
	} {
		if !strings.Contains(chain, frag) {
			t.Errorf("install chain missing %q: %s", frag, chain)
		}
	}
	for _, c := range r.calls {
		if !c.quiet && strings.Contains(c.cmd, fixturePassword) {
			t.Errorf("password leaked into echoed command: %q", c.cmd)
		}
	}
	for _, name := range []string{"opencode-config.json", "opencode-unit", "opencode-env"} {
		want := base64.StdEncoding.EncodeToString([]byte(task9Fixture(t, name)))
		if !strings.Contains(chain, want) {
			t.Errorf("install chain missing base64 of %s", name)
		}
	}
	if len(r.copies) != 0 {
		t.Errorf("unexpected CopyToVM calls: %q", r.copies)
	}
}

// TestWaitOpenCodePicksGuestURL retries Basic-auth 401s and returns the
// non-loopback url from /api/info.
func TestWaitOpenCodePicksGuestURL(t *testing.T) {
	sleeps := stubSleep(t)
	var hits int32
	ports := testServer(t, func(w http.ResponseWriter, req *http.Request) {
		user, pw, ok := req.BasicAuth()
		if !ok || user != "opencode" || pw != fixturePassword {
			t.Errorf("Basic auth = %q/%q (ok=%v)", user, pw, ok)
		}
		if req.URL.Path != "/api/info" {
			t.Errorf("path = %q, want /api/info", req.URL.Path)
		}
		if atomic.AddInt32(&hits, 1) < 3 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"version":"2.2.7","urls":["http://127.0.0.1:19090","http://10.0.2.15:19090"]}`)
	})
	got, err := WaitOpenCode(ports, fixturePassword)
	if err != nil {
		t.Fatalf("WaitOpenCode = %v", err)
	}
	if want := "http://10.0.2.15:19090"; got != want {
		t.Fatalf("guest URL = %q, want %q", got, want)
	}
	if hits != 3 || sleeps == nil || atomic.LoadInt32(sleeps) != 2 {
		t.Errorf("hits=%d sleeps=%d, want 3 attempts and 2 waits", hits, atomic.LoadInt32(sleeps))
	}
}

func TestWaitOpenCodeTimesOutNamingStatus(t *testing.T) {
	sleeps := stubSleep(t)
	var hits int32
	ports := testServer(t, func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusUnauthorized)
	})
	_, err := WaitOpenCode(ports, fixturePassword)
	if err == nil {
		t.Fatal("WaitOpenCode succeeded on permanent 401")
	}
	if !strings.Contains(err.Error(), "systemctl status opencode") {
		t.Errorf("error = %q, want unit status hint", err)
	}
	if hits != 24 || atomic.LoadInt32(sleeps) > 24 {
		t.Errorf("hits=%d sleeps=%d, want at most 24 attempts", hits, atomic.LoadInt32(sleeps))
	}
}
