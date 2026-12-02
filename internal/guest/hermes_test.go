package guest

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

const fixtureAgentPython = "/home/agent/.hermes/hermes-agent/venv/bin/python"

// hermesFixture reads one of the captures of bash's Hermes renderers.
func hermesFixture(t *testing.T, name string) string {
	t.Helper()
	return task9Fixture(t, name)
}

type hermesRunner struct {
	calls []execCall
	reply func(user, cmd string, quiet bool) (string, error)
}

func (r *hermesRunner) Exec(user, cmd string, quiet bool) (string, error) {
	r.calls = append(r.calls, execCall{user: user, cmd: cmd, quiet: quiet})
	if r.reply != nil {
		return r.reply(user, cmd, quiet)
	}
	return "", nil
}

func (r *hermesRunner) StreamOut(user, cmd string, w io.Writer) error {
	r.calls = append(r.calls, execCall{user: user, cmd: cmd + "|stream"})
	return nil
}

func (r *hermesRunner) CopyToVM(src, dest, mode string) error { return nil }

// stubHermesSleep replaces the readiness wait so a retry test is instant.
func stubHermesSleep(t *testing.T) *int32 {
	t.Helper()
	old := hermesSleep
	count := new(int32)
	hermesSleep = func(time.Duration) { atomic.AddInt32(count, 1) }
	t.Cleanup(func() { hermesSleep = old })
	return count
}

// hermesReply is the happy-path Runner stub: the build-info record is present
// and the other agent's unit is already inactive.
func hermesReply(user, cmd string, quiet bool) (string, error) {
	switch {
	case strings.Contains(cmd, "agent_python="):
		return fixtureAgentPython + "\n", nil
	case strings.Contains(cmd, "agent_dir="):
		return "/home/agent/.hermes/hermes-agent\n", nil
	case strings.Contains(cmd, "is-active"):
		return "inactive\n", nil
	}
	return "", nil
}

// healthServer answers /health on an ephemeral port reported as AgentWeb.
func healthServer(t *testing.T, handler http.HandlerFunc) sandbox.Ports {
	t.Helper()
	if handler == nil {
		handler = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }
	}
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

func firstCall(calls []execCall, substr string) int {
	for i, c := range calls {
		if strings.Contains(c.cmd, substr) {
			return i
		}
	}
	return -1
}

// TestHermesEnvFixture pins the web UI env file against bash's
// hermes_webui_env_text with AgentVM 19090, model code, a blank LLM key and a
// fixed password.
func TestHermesEnvFixture(t *testing.T) {
	got := HermesWebuiEnvText("code", fixtureAgentPython,
		sandbox.Ports{AgentVM: 19090},
		&sandbox.Env{LLMAPIKey: "", HermesPassword: fixturePassword})
	if want := hermesFixture(t, "hermes-webui-env"); got != want {
		t.Fatalf("HermesWebuiEnvText =\n%s\nwant fixture:\n%s", got, want)
	}
}

// TestHermesConfigPatchFixture pins the agent-side Python patch against the
// capture of bash's hermes_config_patch_text code plus this daemon's web
// browse block: the web-off render (empty provider) for model code.
func TestHermesConfigPatchFixture(t *testing.T) {
	got := HermesConfigPatchPy("code", "")
	if want := hermesFixture(t, "hermes-config-patch.py"); got != want {
		t.Fatalf("HermesConfigPatchPy =\n%s\nwant fixture:\n%s", got, want)
	}
}

// runConfigPatch executes a rendered patch script against a pre-seeded
// config.yaml, exactly as hermesInstallChain pipes it to the agent's Python.
// The guest's hermes venv carries PyYAML; the host python3 needs it for this
// test, so it skips when that import is missing.
func runConfigPatch(t *testing.T, script, seed string) string {
	t.Helper()
	if err := exec.Command("python3", "-c", "import yaml").Run(); err != nil {
		t.Skip("host python3 has no PyYAML; the guest hermes venv does")
	}
	dir := t.TempDir()
	py, cfg := filepath.Join(dir, "patch.py"), filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(py, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("python3", py, cfg).CombinedOutput(); err != nil {
		t.Fatalf("patch script failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

// TestHermesConfigPatchWebBlock runs the patch over a guest config that an
// older boot left with the exa web block. On: the three daemon-owned keys
// carry the provider id (per-capability plus shared backend, so every hermes
// read path sees it) and every other setting survives untouched. Off: all
// three keys pop, the now-empty web block goes with them, and nothing else
// moves.
func TestHermesConfigPatchWebBlock(t *testing.T) {
	seed := hermesFixture(t, "hermes-config-seed")

	t.Run("on", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", "tavily"), seed)
		if want := hermesFixture(t, "hermes-config-web-on"); got != want {
			t.Fatalf("web-on config =\n%s\nwant fixture:\n%s", got, want)
		}
	})

	t.Run("off", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", ""), seed)
		if want := hermesFixture(t, "hermes-config-web-off"); got != want {
			t.Fatalf("web-off config =\n%s\nwant fixture:\n%s", got, want)
		}
		for _, frag := range []string{"web:", "exa"} {
			if strings.Contains(got, frag) {
				t.Errorf("web-off config still carries %q:\n%s", frag, got)
			}
		}
	})

	t.Run("off-keeps-unowned-web-keys", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", ""),
			"web:\n  backend: exa\n  extract_char_limit: 20000\n")
		if !strings.Contains(got, "extract_char_limit: 20000") {
			t.Errorf("unowned web key dropped:\n%s", got)
		}
		if strings.Contains(got, "backend") || strings.Contains(got, "exa") {
			t.Errorf("owned web keys survived:\n%s", got)
		}
	})

	t.Run("off-removes-dangling-empty-web-block", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", ""), "web:\n")
		if strings.Contains(got, "web") {
			t.Errorf("empty web block survived:\n%s", got)
		}
	})

	t.Run("on-replaces-scalar-web", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", "tavily"), "web: exa\n")
		if !strings.Contains(got, "backend: tavily") || strings.Contains(got, "exa") {
			t.Errorf("scalar web block not replaced:\n%s", got)
		}
	})

	t.Run("on-provider-quoting-is-safe", func(t *testing.T) {
		// Final review 2026-12-02 belt: the provider id lands in the
		// python source as a JSON string literal (json.Marshal), never
		// raw-interpolated. The API already pins provider to a catalog
		// id, so this is defense-in-depth: an id carrying a quote and a
		// backslash must render a VALID script (the raw-interpolation cut
		// would end the literal early and die on a python SyntaxError)
		// and land in config.yaml verbatim.
		weird := `tar"ily\x`
		script := HermesConfigPatchPy("code", weird)
		if !strings.Contains(script, `web = "tar\"ily\\x"`) {
			t.Fatalf("provider not rendered as a JSON string literal:\n%s", script)
		}
		got := runConfigPatch(t, script, "web: exa\n")
		if !strings.Contains(got, `tar"ily\x`) || strings.Contains(got, "exa") {
			t.Errorf("quoted provider id not landed verbatim:\n%s", got)
		}
	})

	t.Run("off-equals-legacy-output-without-web", func(t *testing.T) {
		// A config.yaml that never had the web block renders byte-identically
		// to what this daemon's patch produced before the web add-on existed.
		seed := "model:\n  default: old\n"
		want := "model:\n  default: code\n  provider: custom\n" +
			"  base_url: http://10.0.2.100:11434/v1\n" +
			"memory:\n  memory_enabled: true\n  user_profile_enabled: true\n"
		if got := runConfigPatch(t, HermesConfigPatchPy("code", ""), seed); got != want {
			t.Fatalf("web-less render =\n%s\nwant:\n%s", got, want)
		}
	})
}

// configPatchB64 extracts the base64 payload that the install chain pipes to
// the agent Python for config.yaml. Only that one printf is followed by
// "base64 -d |"; the env and unit payloads redirect into files instead.
var configPatchB64 = regexp.MustCompile(`printf '%s' '([A-Za-z0-9+/=]+)' \| base64 -d \| '`)

// TestStartHermesWebAddon passes the add-on state through to the config
// patch: an enabled add-on embeds the provider id, while a missing or
// disabled one renders the popping (off) script even if a stale provider id
// lingers in settings.
func TestStartHermesWebAddon(t *testing.T) {
	stubHermesSleep(t)
	ports := healthServer(t, nil)
	cases := []struct {
		name  string
		addon sandbox.Addon
		want  string
	}{
		{"on", sandbox.Addon{Enabled: true, Provider: "tavily"}, HermesConfigPatchPy("code", "tavily")},
		{"missing", sandbox.Addon{}, HermesConfigPatchPy("code", "")},
		{"disabled-with-stale-provider", sandbox.Addon{Enabled: false, Provider: "firecrawl"}, HermesConfigPatchPy("code", "")},
		{"enabled-without-provider", sandbox.Addon{Enabled: true}, HermesConfigPatchPy("code", "")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &hermesRunner{reply: hermesReply}
			err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, tc.addon)
			if err != nil {
				t.Fatalf("StartHermes = %v", err)
			}
			i := firstCall(r.calls, "base64 -d | '"+fixtureAgentPython+"' -")
			if i < 0 {
				t.Fatalf("no config-patch Exec: %+v", r.calls)
			}
			m := configPatchB64.FindStringSubmatch(r.calls[i].cmd)
			if m == nil {
				t.Fatalf("no config payload in: %s", r.calls[i].cmd)
			}
			raw, err := base64.StdEncoding.DecodeString(m[1])
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.want {
				t.Errorf("config payload =\n%s\nwant:\n%s", raw, tc.want)
			}
		})
	}
}

// TestHermesUnitFixture pins the systemd unit and its hardening lines.
func TestHermesUnitFixture(t *testing.T) {
	got := HermesUnit(fixtureAgentPython)
	if want := hermesFixture(t, "hermes-unit"); got != want {
		t.Fatalf("HermesUnit =\n%s\nwant fixture:\n%s", got, want)
	}
	for _, line := range []string{
		"EnvironmentFile=/etc/hermes/webui.env", "ProtectSystem=full",
		"ProtectKernelTunables=yes", "ProtectKernelLogs=yes",
		"PrivateTmp=yes", "LimitNOFILE=65536",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("unit lost line %q", line)
		}
	}
}

// TestReadBuildInfoParses checks that both build-info keys are read and
// whitespace-trimmed like bash's `tr -d '[:space:]'`.
func TestReadBuildInfoParses(t *testing.T) {
	r := &hermesRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		if strings.Contains(cmd, "agent_python=") {
			return "  " + fixtureAgentPython + "\n", nil
		}
		return "/home/agent/.hermes/hermes-agent \n", nil
	}}
	py, dir, err := ReadHermesBuildInfo(r)
	if err != nil {
		t.Fatalf("ReadHermesBuildInfo = %v", err)
	}
	if py != fixtureAgentPython || dir != "/home/agent/.hermes/hermes-agent" {
		t.Fatalf("got (%q, %q), want (%q, ...)", py, dir, fixtureAgentPython)
	}
	for _, c := range r.calls {
		if !strings.Contains(c.cmd, "/etc/hermes/build-info") || !strings.Contains(c.cmd, "|| true") || c.user != "root" {
			t.Errorf("build-info read = %+v, want quiet root sed with || true", c)
		}
	}
}

// TestReadBuildInfoIgnoresSSHChatter: the real CombinedOutput transport adds
// OpenSSH's host-key warning and PTY close footer around `sed`'s answer.
func TestReadBuildInfoIgnoresSSHChatter(t *testing.T) {
	noisy := "Warning: Permanently added '[127.0.0.1]:2222' (ED25519) to the list of known hosts.\r\n" +
		fixtureAgentPython + "\r\n" +
		"Connection to 127.0.0.1 closed.\r\n"
	r := &hermesRunner{reply: func(_, cmd string, _ bool) (string, error) {
		if strings.Contains(cmd, "agent_python=") {
			return noisy, nil
		}
		return "  /home/agent/.hermes/hermes-agent\r\n", nil
	}}
	py, dir, err := ReadHermesBuildInfo(r)
	if err != nil {
		t.Fatal(err)
	}
	if py != fixtureAgentPython || dir != "/home/agent/.hermes/hermes-agent" {
		t.Fatalf("got (%q, %q), want clean paths", py, dir)
	}
}

// TestStartHermesOrder checks the one-agent invariant's order: build-info read
// first, then disable/verify the other agent, then the install chain; an agent
// that refuses to go down must abort before any install command.
func TestStartHermesOrder(t *testing.T) {
	stubHermesSleep(t)
	ports := healthServer(t, nil)

	t.Run("success", func(t *testing.T) {
		r := &hermesRunner{reply: hermesReply}
		if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}); err != nil {
			t.Fatalf("StartHermes = %v", err)
		}
		iPython := firstCall(r.calls, "sed -n 's/^agent_python=//p' /etc/hermes/build-info")
		iDir := firstCall(r.calls, "sed -n 's/^agent_dir=//p' /etc/hermes/build-info")
		iDisable := firstCall(r.calls, "systemctl disable --now opencode")
		iEnsure := firstCall(r.calls, "systemctl is-active opencode")
		iInstall := firstCall(r.calls, "base64 -d")
		if iPython < 0 || iDir < 0 || iDisable < 0 || iEnsure < 0 || iInstall < 0 {
			t.Fatalf("missing ordered step in calls: %+v", r.calls)
		}
		if !(iPython < iDir && iDir < iDisable && iDisable < iEnsure && iEnsure < iInstall) {
			t.Fatalf("wrong order: python=%d dir=%d disable=%d ensure=%d install=%d",
				iPython, iDir, iDisable, iEnsure, iInstall)
		}
		chain := r.calls[iInstall].cmd
		for _, frag := range []string{
			"install -d -m 0755 /etc/hermes", "umask 077", "chmod 0600 /etc/hermes/webui.env",
			"chown -R agent:agent", "base64 -d | '" + fixtureAgentPython + "' -",
			"/home/agent/.hermes/config.yaml", "chmod 0644 /etc/systemd/system/hermes-webui.service",
			"systemctl daemon-reload", "systemctl enable hermes-webui",
			"systemctl restart hermes-webui", "sync",
		} {
			if !strings.Contains(chain, frag) {
				t.Errorf("install chain missing %q: %s", frag, chain)
			}
		}
	})

	t.Run("agent-still-active", func(t *testing.T) {
		r := &hermesRunner{reply: func(user, cmd string, quiet bool) (string, error) {
			if strings.Contains(cmd, "is-active") {
				return "active\n", nil
			}
			return hermesReply(user, cmd, quiet)
		}}
		err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{})
		if !errors.Is(err, ErrAgentStillActive) {
			t.Fatalf("StartHermes error = %v, want ErrAgentStillActive", err)
		}
		if firstCall(r.calls, "base64 -d") >= 0 || firstCall(r.calls, "systemctl enable hermes-webui") >= 0 {
			t.Fatalf("install ran despite active agent: %+v", r.calls)
		}
	})
}

// TestHermesSecretsQuiet checks that every command carrying the password,
// in clear text or inside the base64 env payload, is a quiet Exec.
func TestHermesSecretsQuiet(t *testing.T) {
	stubHermesSleep(t)
	ports := healthServer(t, nil)
	r := &hermesRunner{reply: hermesReply}
	if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}); err != nil {
		t.Fatalf("StartHermes = %v", err)
	}
	envPayload := base64.StdEncoding.EncodeToString([]byte(hermesFixture(t, "hermes-webui-env")))
	secretCalls := 0
	for _, c := range r.calls {
		if strings.Contains(c.cmd, fixturePassword) || strings.Contains(c.cmd, envPayload) {
			secretCalls++
			if !c.quiet {
				t.Errorf("secret-bearing command was echoed: %+v", c)
			}
		}
	}
	if secretCalls == 0 {
		t.Fatalf("no secret-bearing Exec found: %+v", r.calls)
	}
	// The config patch must be run by the agent's own Python, not by bash.
	if firstCall(r.calls, "base64 -d | '"+fixtureAgentPython+"' -") < 0 {
		t.Errorf("config patch was not executed by the agent Python: %+v", r.calls)
	}
}

// TestWaitHermesRetries checks that /health is polled until it answers 200,
// sleeping between attempts like bash's wait_for_hermes.
func TestWaitHermesRetries(t *testing.T) {
	sleeps := stubHermesSleep(t)
	var hits int32
	ports := healthServer(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/health" {
			t.Errorf("path = %q, want /health", req.URL.Path)
		}
		if atomic.AddInt32(&hits, 1) < 4 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, "ok")
	})
	if err := WaitHermes(ports); err != nil {
		t.Fatalf("WaitHermes = %v", err)
	}
	if hits != 4 || atomic.LoadInt32(sleeps) != 3 {
		t.Errorf("hits=%d sleeps=%d, want 4 attempts and 3 waits", hits, atomic.LoadInt32(sleeps))
	}
}

// TestWaitHermesTimesOutNamingLogs checks that failure names the unit and the
// guest log paths bash prints for diagnosis.
func TestWaitHermesTimesOutNamingLogs(t *testing.T) {
	sleeps := stubHermesSleep(t)
	var hits int32
	ports := healthServer(t, func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	err := WaitHermes(ports)
	if err == nil {
		t.Fatal("WaitHermes succeeded on permanent 503")
	}
	for _, frag := range []string{
		"hermes-webui", "systemctl status", "journalctl",
		"/home/agent/.local/state/hermes-webui/webui.log",
		"/home/agent/.local/state/hermes-webui/webui.err",
	} {
		if !strings.Contains(err.Error(), frag) {
			t.Errorf("error = %q, want %q", err, frag)
		}
	}
	if hits != 30 || atomic.LoadInt32(sleeps) > 30 {
		t.Errorf("hits=%d sleeps=%d, want 30 attempts", hits, atomic.LoadInt32(sleeps))
	}
}

// TestReadBuildInfoMissing checks the fail-closed build-record error.
func TestReadBuildInfoMissing(t *testing.T) {
	r := &hermesRunner{reply: func(user, cmd string, quiet bool) (string, error) {
		return "", nil
	}}
	_, _, err := ReadHermesBuildInfo(r)
	if !errors.Is(err, ErrNoBuildInfo) {
		t.Fatalf("ReadHermesBuildInfo error = %v, want ErrNoBuildInfo", err)
	}
	if !strings.HasSuffix(err.Error(), "the golden image has no Hermes build record. Rebuild the system image.") {
		t.Errorf("error = %q, want the golden-image suffix", err)
	}
}
