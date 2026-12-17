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

// testServer stands the readiness listener up and reports its ephemeral port
// as AgentVM: boot-time probes belong on the loopback QEMU hostfwd straight
// to the guest agent (the real upstream). AgentWeb — the daemon's
// session-gated Homebase proxy — is left unset here; a test that must pin the
// probe away from it adds an agentWebTrap.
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
	return sandbox.Ports{AgentVM: port}
}

// agentWebTrap stands a listener up that answers every request with 401 —
// what the session-gated Homebase proxy answers an unauthenticated host probe
// — and counts the hits, so a test can pin that the boot-time readiness probe
// never dials AgentWeb. The returned port belongs in Ports.AgentWeb.
func agentWebTrap(t *testing.T) (int, *int32) {
	t.Helper()
	hits := new(int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port, hits
}

// TestOpenCodeConfigFixture pins the complete config JSON against the capture
// of bash's opencode_config_json code 124000 local.
func TestOpenCodeConfigFixture(t *testing.T) {
	got := OpenCodeConfigJSON("code", 124000, "local", false)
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
	if err := json.Unmarshal([]byte(OpenCodeConfigJSON("code", 124000, "", false)), &doc); err != nil {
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

// TestOpenCodeConfigWebKeys covers the web keys of the single-tool era.
// Web-ON turns OpenCode's own cloud-provider search OFF with the S0-proven
// literal `"websearch": false`, denies the built-in `webfetch` tool through
// the permissions array (last-match-wins: the deny rides AFTER the allow-all),
// and registers the asb-web local MCP server: the helper as its command, and
// `"timeout": 60000` as an INTEGER (R2 — the pinned 2.2.7 normalizes it to
// startup/catalog/execution 60000, which is the webpipe request cap, while the
// helper's own upstream timeout stays 55 s). Web-OFF carries neither key,
// byte-identical to the pre-web fixture. "webfetch" may only ever appear as
// the denied permission action — never as an MCP server key.
func TestOpenCodeConfigWebKeys(t *testing.T) {
	got := OpenCodeConfigJSON("code", 124000, "local", true)
	if !json.Valid([]byte(got)) {
		t.Fatalf("config is not valid JSON:\n%s", got)
	}
	var doc struct {
		Websearch   *bool `json:"websearch"`
		Permissions []struct {
			Action   string `json:"action"`
			Resource string `json:"resource"`
			Effect   string `json:"effect"`
		} `json:"permissions"`
		MCP struct {
			Servers map[string]struct {
				Type    string   `json:"type"`
				Command []string `json:"command"`
				Timeout *int     `json:"timeout"`
			} `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("config is not valid JSON: %v", err)
	}
	if doc.Websearch == nil {
		t.Errorf(`config has no "websearch" key, want the literal false (the built-in cloud search must be off)`)
	} else if *doc.Websearch {
		t.Errorf(`"websearch" = true, want false`)
	}
	// The built-in webfetch decoy must be denied, and the deny must ride
	// AFTER the allow-all (V2 permissions are last-match-wins).
	var allowAll, denyFetch = -1, -1
	for i, p := range doc.Permissions {
		if p.Action == "*" && p.Effect == "allow" {
			allowAll = i
		}
		if p.Action == "webfetch" && p.Effect == "deny" {
			denyFetch = i
		}
	}
	if allowAll < 0 || denyFetch < 0 {
		t.Errorf("permissions lack the allow-all + webfetch-deny pair: %+v", doc.Permissions)
	} else if denyFetch < allowAll {
		t.Errorf("webfetch deny (index %d) must ride after the allow-all (index %d): %+v",
			denyFetch, allowAll, doc.Permissions)
	}
	server, ok := doc.MCP.Servers["asb-web"]
	if !ok {
		t.Fatalf("mcp block has no asb-web server under mcp.servers, want one: %s", got)
	}
	if server.Type != "local" {
		t.Errorf("asb-web type = %q, want local", server.Type)
	}
	wantCmd := []string{"python3", "/usr/local/bin/asb-webfetch-mcp.py"}
	if strings.Join(server.Command, " ") != strings.Join(wantCmd, " ") {
		t.Errorf("asb-web command = %q, want %q", server.Command, wantCmd)
	}
	if server.Timeout == nil {
		t.Fatalf("asb-web has no timeout key: %s", got)
	}
	if *server.Timeout != webMCPTimeoutMS {
		t.Errorf("asb-web timeout = %d, want %d", *server.Timeout, webMCPTimeoutMS)
	}
	if !strings.Contains(got, `"timeout": 60000`) {
		t.Errorf(`asb-web timeout must be the bare integer 60000 in the config text:\n%s`, got)
	}
	for name := range doc.MCP.Servers {
		if name == "webfetch" {
			t.Errorf("config must not name an MCP server webfetch (built-in tool name):\n%s", got)
		}
	}
	off := OpenCodeConfigJSON("code", 124000, "local", false)
	if strings.Contains(off, "websearch") || strings.Contains(off, `"mcp"`) {
		t.Errorf("off config must carry neither websearch nor mcp keys:\n%s", off)
	}
	if strings.Contains(off, "webfetch") {
		t.Errorf("off config must carry no webfetch deny either (byte-identical pre-web):\n%s", off)
	}
	if off != task9Fixture(t, "opencode-config.json") {
		t.Errorf("off config drifted from the golden fixture")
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
	if err := StartOpenCode(r, ports, "code", 124000, e, sandbox.Addon{}, NoticeContext{}); err != nil {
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
		"rm -f /usr/local/bin/asb-webfetch-mcp.py",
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
	for _, name := range []string{"opencode-config.json", "opencode-env"} {
		want := base64.StdEncoding.EncodeToString([]byte(task9Fixture(t, name)))
		if !strings.Contains(chain, want) {
			t.Errorf("install chain missing base64 of %s", name)
		}
	}
	// The unit carries the slot's AgentVM port, so pin the chain against the
	// renderer for THIS ports family (the byte-exact capture pin lives in
	// TestOpenCodeUnitFixture).
	if want := base64.StdEncoding.EncodeToString([]byte(OpenCodeUnit(ports.AgentVM))); !strings.Contains(chain, want) {
		t.Errorf("install chain missing base64 of the unit for AgentVM port %d", ports.AgentVM)
	}
	if strings.Contains(chain, "base64 -d > /usr/local/bin/asb-webfetch-mcp.py") {
		t.Errorf("web-off chain must not write the fetch helper: %s", chain)
	}
	if len(r.copies) != 0 {
		t.Errorf("unexpected CopyToVM calls: %q", r.copies)
	}
}

// TestStartOpenCodeWebAddonChain pins the install chain per add-on state,
// on the provider-free Addon row (R4, Task 5: the Provider field is gone
// from the type, so no row can carry one any more — the registry's json
// tolerance for stale on-disk rows is pinned in internal/sandbox).
// "enabled" writes the two-tool helper as a base64 payload and
// chmods it 0755, next to the web-on config; "missing" and "disabled" remove
// the helper with rm -f and render the plain config.
func TestStartOpenCodeWebAddonChain(t *testing.T) {
	stubSleep(t)
	ports := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"2.2.7","urls":["http://127.0.0.1:19090"]}`)
	})
	cases := []struct {
		name   string
		addon  sandbox.Addon
		helper string
	}{
		{"enabled", sandbox.Addon{Enabled: true}, "write"},
		{"missing", sandbox.Addon{}, "rm"},
		{"disabled", sandbox.Addon{Enabled: false}, "rm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &opencodeRunner{reply: func(user, cmd string, quiet bool) (string, error) {
				if strings.Contains(cmd, "is-active") {
					return "inactive\n", nil
				}
				return "", nil
			}}
			e := &sandbox.Env{OpenCodePassword: fixturePassword}
			if err := StartOpenCode(r, ports, "code", 124000, e, tc.addon, NoticeContext{}); err != nil {
				t.Fatalf("StartOpenCode = %v", err)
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
			wroteHelper := strings.Contains(chain, "base64 -d > /usr/local/bin/asb-webfetch-mcp.py")
			removed := strings.Contains(chain, "rm -f /usr/local/bin/asb-webfetch-mcp.py")
			switch tc.helper {
			case "write":
				if !wroteHelper || removed {
					t.Fatalf("expected helper write, got wrote=%v rm=%v", wroteHelper, removed)
				}
				if !strings.Contains(chain, "chmod 0755 /usr/local/bin/asb-webfetch-mcp.py") {
					t.Errorf("helper write must set mode 0755: %s", chain)
				}
				wantCfg := base64.StdEncoding.EncodeToString([]byte(OpenCodeConfigJSON("code", 124000, "local", true)))
				if !strings.Contains(chain, wantCfg) {
					t.Errorf("install chain missing base64 of the web-on opencode.json")
				}
				wantPy := base64.StdEncoding.EncodeToString([]byte(WebfetchMCPPy()))
				if !strings.Contains(chain, wantPy) {
					t.Errorf("install chain missing base64 of the pipe helper")
				}
			case "rm":
				if wroteHelper || !removed {
					t.Fatalf("expected helper removal, got wrote=%v rm=%v: %s", wroteHelper, removed, chain)
				}
				if strings.Contains(chain, "asb-webfetch-mcp.py' | base64") {
					t.Errorf("off chain carries a helper payload: %s", chain)
				}
				wantCfg := base64.StdEncoding.EncodeToString([]byte(OpenCodeConfigJSON("code", 124000, "local", false)))
				if !strings.Contains(chain, wantCfg) {
					t.Errorf("install chain missing base64 of the web-off opencode.json")
				}
			}
		})
	}
}

// TestWebfetchMCPPyTemplate pins the pipe-era helper as written: ONE const
// with ONE marker (the pinned guest endpoint of the web pipe), the pipe's two
// routes spelled out from it, exactly ONE tool (web — the single-tool flow),
// the 55 s upstream timeout that fits the 60000 ms MCP budget (R2), and the
// client-side MAX_TEXT clamp. Everything the provider era baked in is gone:
// no upstream leg of its own (the banned list below names the two that used
// to be there), and no guest-side SSRF twin either — admission is the pipe's
// job now (defense-in-depth lives host-side), so a stale local guard would
// only ever refuse a page the pipe already admitted.
func TestWebfetchMCPPyTemplate(t *testing.T) {
	helper := WebfetchMCPPy()
	for _, frag := range []string{
		"#!/usr/bin/env python3",
		`http://10.0.2.100:8444/search`,
		`http://10.0.2.100:8444/fetch`,
		`"name": "web"`,
		"initialize", "tools/list", "tools/call",
		`"name": "asb-web"`,
		"MAX_TEXT = 200000",
		"PIPE_TIMEOUT = 55",
		"urllib.request",
	} {
		if !strings.Contains(helper, frag) {
			t.Errorf("helper missing %q:\n%s", frag, helper)
		}
	}
	// The two-tool era is gone for good: the split names must not come back
	// as tool names (the pipe routes /search and /fetch remain; the tool
	// surface is one).
	for _, banned := range []string{
		"legacy-api", "legacy-extract", "X-Legacy", "PROVIDER", "EXTRACT_URL",
		"target_refusal", "ipaddress", "100.64.0.0/10",
		`"web_search"`, `"web_read"`,
		webPipeURLMarker,
	} {
		if strings.Contains(helper, banned) {
			t.Errorf("helper still references %q", banned)
		}
	}
	if !strings.HasPrefix(helper, "#!/usr/bin/env python3") {
		t.Errorf("helper must start with a python3 shebang: %q", helper[:40])
	}
	// The two budgets must stay ordered: helper (55 s) < MCP timeout
	// (webMCPTimeoutMS) is what lets an honest pipe failure reach the model
	// before OpenCode kills the server.
	if 55*time.Second >= time.Duration(webMCPTimeoutMS)*time.Millisecond {
		t.Errorf("helper upstream timeout of 55 s must stay under the %d ms MCP budget", webMCPTimeoutMS)
	}
}

// TestWaitOpenCodePicksGuestURL retries Basic-auth 401s on the AgentVM
// loopback and returns the non-loopback url from /api/info. The readiness
// probe must ride the loopback QEMU hostfwd to the guest agent and never
// dial AgentWeb, the session-gated Homebase proxy: the trap on AgentWeb must
// stay untouched.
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
	webPort, webHits := agentWebTrap(t)
	ports.AgentWeb = webPort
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
	if n := atomic.LoadInt32(webHits); n != 0 {
		t.Errorf("readiness probe dialled the session-gated AgentWeb proxy (port %d) %d times; want 0", webPort, n)
	}
}

// TestWaitOpenCodeTimesOutNamingStatus pins the failure diagnostic: the
// probe dials the AgentVM loopback (the guest agent's real upstream), and
// the error names that guest agent port — never the session-gated AgentWeb
// proxy, whose port must not appear as the place OpenCode "should answer".
func TestWaitOpenCodeTimesOutNamingStatus(t *testing.T) {
	sleeps := stubSleep(t)
	var hits int32
	ports := testServer(t, func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusUnauthorized)
	})
	webPort, webHits := agentWebTrap(t)
	ports.AgentWeb = webPort
	_, err := WaitOpenCode(ports, fixturePassword)
	if err == nil {
		t.Fatal("WaitOpenCode succeeded on permanent 401")
	}
	if !strings.Contains(err.Error(), "systemctl status opencode") {
		t.Errorf("error = %q, want unit status hint", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("guest agent port %d", ports.AgentVM)) {
		t.Errorf("error = %q, want the guest agent port %d named", err, ports.AgentVM)
	}
	if strings.Contains(err.Error(), fmt.Sprintf("port %d", webPort)) {
		t.Errorf("error = %q, must not name the AgentWeb proxy port %d", err, webPort)
	}
	if hits != 24 || atomic.LoadInt32(sleeps) > 24 {
		t.Errorf("hits=%d sleeps=%d, want 24 attempts on the AgentVM port", hits, atomic.LoadInt32(sleeps))
	}
	if n := atomic.LoadInt32(webHits); n != 0 {
		t.Errorf("readiness probe dialled the AgentWeb proxy %d times; want 0", n)
	}
}
