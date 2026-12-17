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

// healthServer answers /health on an ephemeral port reported as AgentVM: the
// readiness probe rides the loopback QEMU hostfwd straight to the guest agent
// (the real upstream), never AgentWeb, the session-gated Homebase proxy. A
// test that must pin the probe away from AgentWeb adds an agentWebTrap.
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
	return sandbox.Ports{AgentVM: port}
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
// browse block: the web-off render for model code.
func TestHermesConfigPatchFixture(t *testing.T) {
	got := HermesConfigPatchPy("code", false)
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

// TestHermesConfigPatchWebBlock runs the patch over a guest config an older
// boot left behind: the stale legacy-row backend web block plus a
// plugins.enabled row the daemon does NOT own (keepme), plus keys the patch
// must never touch. The single-tool era keeps the web block dark in BOTH
// states: the plugin registers no web provider, so the built-in web tools
// must stay dark, and the daemon's owned backend keys are popped whether the
// add-on is on or off (an older boot's rows would otherwise linger). On: the
// three owned keys pop, the stale legacy-row block goes with them (it held
// nothing else), and plugins.enabled gains asb — appended, never rewritten.
// Off: the same pops, and asb alone leaves plugins.enabled while keepme
// survives. Nothing else moves. The legacy-row bans are the sharp R11
// backing: the seed genuinely carries that stale value, so the ban only
// passes when the patch actually removed (on) or dropped (off) it — this
// unit ownership pin is what the e2e gave up to hermes' own config
// migration.
func TestHermesConfigPatchWebBlock(t *testing.T) {
	seed := hermesFixture(t, "hermes-config-seed")

	t.Run("on", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", true), seed)
		if want := hermesFixture(t, "hermes-config-web-on"); got != want {
			t.Fatalf("web-on config =\n%s\nwant fixture:\n%s", got, want)
		}
		for _, frag := range []string{"- keepme", "- asb",
			"keyless_fallback: false", "allow_tool_override: true"} {
			if !strings.Contains(got, frag) {
				t.Errorf("web-on config missing %q:\n%s", frag, got)
			}
		}
		// The built-in web tools stay dark: no owned backend key and no
		// stale legacy-row value may survive a web-on boot. (The web block
		// itself legitimately carries the daemon's keyless_fallback row.)
		for _, banned := range []string{"backend", "legacy-row"} {
			if strings.Contains(got, banned) {
				t.Errorf("web-on config carries %q (the built-in web tools must stay dark):\n%s", banned, got)
			}
		}
	})

	t.Run("off", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", false), seed)
		if want := hermesFixture(t, "hermes-config-web-off"); got != want {
			t.Fatalf("web-off config =\n%s\nwant fixture:\n%s", got, want)
		}
		for _, frag := range []string{"web:", "legacy-row", "asb"} {
			if strings.Contains(got, frag) {
				t.Errorf("web-off config still carries %q:\n%s", frag, got)
			}
		}
		if !strings.Contains(got, "keepme") {
			t.Errorf("web-off config lost a plugins.enabled row it does not own:\n%s", got)
		}
	})

	t.Run("on-then-off-then-on-is-idempotent", func(t *testing.T) {
		// Two web-on boots must not grow the allow-list, and the off render of
		// an on config must land exactly on the off fixture.
		once := runConfigPatch(t, HermesConfigPatchPy("code", true), seed)
		twice := runConfigPatch(t, HermesConfigPatchPy("code", true), once)
		if once != twice {
			t.Fatalf("web-on patch is not idempotent:\n%s\n---\n%s", once, twice)
		}
		off := runConfigPatch(t, HermesConfigPatchPy("code", false), once)
		if strings.Contains(off, "asb") || !strings.Contains(off, "keepme") {
			t.Errorf("asb survived an off render of an on config:\n%s", off)
		}
		if want := hermesFixture(t, "hermes-config-web-off"); off != want {
			t.Errorf("off render of an on config differs from the off fixture:\n%s\nwant:\n%s", off, want)
		}
	})

	t.Run("off-keeps-unowned-web-keys", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", false),
			"web:\n  backend: exa\n  extract_char_limit: 20000\n")
		if !strings.Contains(got, "extract_char_limit: 20000") {
			t.Errorf("unowned web key dropped:\n%s", got)
		}
		if strings.Contains(got, "backend") || strings.Contains(got, "exa") {
			t.Errorf("owned web keys survived:\n%s", got)
		}
	})

	t.Run("off-removes-dangling-empty-web-block", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", false), "web:\n")
		if strings.Contains(got, "web") {
			t.Errorf("empty web block survived:\n%s", got)
		}
	})

	t.Run("on-leaves-malformed-scalar-web-alone", func(t *testing.T) {
		// Ownership precision over invention: a scalar `web:` block is
		// malformed config the daemon was never asked to own (the same
		// house rule as off-ignores-malformed-plugins-keys below), so the
		// on render leaves it exactly where it is — the owned backend keys
		// are absent either way, which is what keeps the built-in web tools
		// dark — and the plugin opt-in row still lands.
		got := runConfigPatch(t, HermesConfigPatchPy("code", true), "web: exa\n")
		if !strings.Contains(got, "web: exa") {
			t.Errorf("malformed scalar web block was invented over:\n%s", got)
		}
		if strings.Contains(got, "backend:") {
			t.Errorf("on render grew a backend key over a scalar web block:\n%s", got)
		}
		if !strings.Contains(got, "- asb") {
			t.Errorf("plugin opt-in row missing over a scalar web block:\n%s", got)
		}
	})

	t.Run("on-creates-plugins-key-when-missing", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", true), "model:\n  default: old\n")
		if !strings.Contains(got, "plugins:") || !strings.Contains(got, "  enabled:") ||
			!strings.Contains(got, "  - asb") {
			t.Errorf("missing plugins key not created:\n%s", got)
		}
	})

	t.Run("on-replaces-malformed-plugins-keys", func(t *testing.T) {
		seeds := map[string]string{
			"plugins-scalar":   "plugins: asb\n",
			"enabled-scalar":   "plugins:\n  enabled: asb\n",
			"plugins-sequence": "plugins:\n  - asb\n",
		}
		for name, seed := range seeds {
			got := runConfigPatch(t, HermesConfigPatchPy("code", true), seed)
			if !strings.Contains(got, "plugins:") || !strings.Contains(got, "- asb") {
				t.Errorf("%s: malformed plugins key not replaced:\n%s", name, got)
			}
		}
	})

	t.Run("off-removes-only-asb-from-enabled", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", false),
			"plugins:\n  enabled:\n  - keepme\n  - asb\n  - other\n")
		if strings.Contains(got, "asb") {
			t.Errorf("asb survived the enabled list:\n%s", got)
		}
		for _, frag := range []string{"plugins:", "enabled:", "- keepme", "- other"} {
			if !strings.Contains(got, frag) {
				t.Errorf("off render lost %q:\n%s", frag, got)
			}
		}
	})

	t.Run("off-keeps-plugins-key-with-empty-enabled", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", false),
			"plugins:\n  enabled:\n  - asb\n")
		if strings.Contains(got, "asb") {
			t.Errorf("asb survived:\n%s", got)
		}
		if !strings.Contains(got, "plugins:") || !strings.Contains(got, "enabled:") {
			t.Errorf("the plugins key was deleted instead of left alone:\n%s", got)
		}
	})

	t.Run("off-ignores-malformed-plugins-keys", func(t *testing.T) {
		got := runConfigPatch(t, HermesConfigPatchPy("code", false), "plugins: asb\n")
		if !strings.Contains(got, "plugins: asb") {
			t.Errorf("off render invented structure over a malformed plugins key:\n%s", got)
		}
	})

	t.Run("on: plugin name quoting is safe", func(t *testing.T) {
		// Final review 2026-12-02 belt, kept through the pipe era: the plugin
		// id lands in the python source as a JSON string literal produced by
		// json.Marshal, never raw-interpolated. The id is a Go const now, so
		// the belt pins the FORM — every mention of the name inside the script
		// sits inside quotes. That form is what kept a hostile id (the stored
		// provider rows the old add-on carried could hold a quote and a
		// backslash) from ending the literal early and dying on a python
		// SyntaxError.
		script := HermesConfigPatchPy("code", true)
		if !strings.Contains(script, `web = "asb"`) || !strings.Contains(script, `plugin = "asb"`) {
			t.Fatalf("plugin id not rendered as a JSON string literal:\n%s", script)
		}
		if strings.Count(script, "asb") != strings.Count(script, `"asb"`) {
			t.Errorf("plugin id appears outside a quoted literal:\n%s", script)
		}
		got := runConfigPatch(t, script, "web: exa\n")
		if !strings.Contains(got, "- asb") || strings.Contains(got, "backend:") {
			t.Errorf("plugin id not landed verbatim as the opt-in row:\n%s", got)
		}
	})

	t.Run("off-equals-legacy-output-without-web", func(t *testing.T) {
		// A config.yaml that never had the web block renders byte-identically
		// to what this daemon's patch produced before the web add-on existed.
		seed := "model:\n  default: old\n"
		want := "model:\n  default: code\n  provider: custom\n" +
			"  base_url: http://10.0.2.100:11434/v1\n" +
			"memory:\n  memory_enabled: true\n  user_profile_enabled: true\n"
		if got := runConfigPatch(t, HermesConfigPatchPy("code", false), seed); got != want {
			t.Fatalf("web-less render =\n%s\nwant:\n%s", got, want)
		}
	})
}

// configPatchB64 extracts the base64 payload that the install chain pipes to
// the agent Python for config.yaml. Only that one printf is followed by
// "base64 -d |"; the env and unit payloads redirect into files instead.
var configPatchB64 = regexp.MustCompile(`printf '%s' '([A-Za-z0-9+/=]+)' \| base64 -d \| '`)

// b64Writes finds every generated-file write in an install chain, keyed by
// destination path, so a test can compare what the guest receives against the
// Go const it came from, byte for byte.
var b64Writes = regexp.MustCompile(`printf '%s' '([A-Za-z0-9+/=]+)' \| base64 -d > (\S+)`)

func chainPayloads(t *testing.T, chain string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range b64Writes.FindAllStringSubmatch(chain, -1) {
		raw, err := base64.StdEncoding.DecodeString(m[1])
		if err != nil {
			t.Fatalf("decode payload for %s: %v", m[2], err)
		}
		out[m[2]] = string(raw)
	}
	return out
}

// TestStartHermesWebAddon pins the add-on state's two chains, on the
// provider-free Addon row (R4, Task 5: the Provider field is gone from the
// type; the registry's json tolerance for stale on-disk rows is pinned in
// internal/sandbox). Admission is the pipe's job.
//
// Web-ON: the config patch carries the asb web keys, the chain writes the two
// plugin files byte-identical to the consts, mkdirs the plugin dir, upserts
// the ASB_WEB_URL line into the agent's own .env WITHOUT touching
// /etc/hermes/webui.env, and never deletes the plugin dir.
// Web-OFF: the popping patch, rm -rf of the plugin dir, and the .env line
// deleted by sed — with no plugin payload anywhere in the chain.
func TestStartHermesWebAddon(t *testing.T) {
	stubHermesSleep(t)
	ports := healthServer(t, nil)
	cases := []struct {
		name  string
		addon sandbox.Addon
		on    bool
	}{
		{"on", sandbox.Addon{Enabled: true}, true},
		{"missing", sandbox.Addon{}, false},
		{"disabled", sandbox.Addon{Enabled: false}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &hermesRunner{reply: hermesReply}
			err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, tc.addon, NoticeContext{})
			if err != nil {
				t.Fatalf("StartHermes = %v", err)
			}
			i := firstCall(r.calls, "base64 -d | '"+fixtureAgentPython+"' -")
			if i < 0 {
				t.Fatalf("no config-patch Exec: %+v", r.calls)
			}
			chain := r.calls[i].cmd
			m := configPatchB64.FindStringSubmatch(chain)
			if m == nil {
				t.Fatalf("no config payload in: %s", chain)
			}
			raw, err := base64.StdEncoding.DecodeString(m[1])
			if err != nil {
				t.Fatal(err)
			}
			wantPatch := HermesConfigPatchPy("code", tc.on)
			if string(raw) != wantPatch {
				t.Errorf("config payload =\n%s\nwant:\n%s", raw, wantPatch)
			}
			payloads := chainPayloads(t, chain)
			pluginYAML := payloads[hermesPluginDir+"/plugin.yaml"]
			pluginPy := payloads[hermesPluginDir+"/__init__.py"]
			envPayload := payloads["/etc/hermes/webui.env"]
			if envPayload == "" {
				t.Fatalf("chain never wrote /etc/hermes/webui.env: %s", chain)
			}
			// The web half never moves into the unit's env file: hermes reads
			// the endpoint through its own get_provider_env.
			if strings.Contains(envPayload, webPipeURLEnvName) {
				t.Errorf("webui.env carries a web key %s:\n%s", webPipeURLEnvName, envPayload)
			}
			removed := strings.Contains(chain, "rm -rf "+hermesPluginDir)
			envLine := "printf '" + webPipeURLEnvName + "=" + webPipeGuestURL + `\n'`
			switch tc.on {
			case true:
				if pluginYAML != HermesAsbPluginYAML {
					t.Errorf("plugin.yaml payload =\n%s\nwant:\n%s", pluginYAML, HermesAsbPluginYAML)
				}
				if pluginPy != HermesAsbPluginPy {
					t.Errorf("plugin __init__.py payload =\n%s\nwant:\n%s", pluginPy, HermesAsbPluginPy)
				}
				if !strings.Contains(chain, "mkdir -p "+hermesPluginDir) {
					t.Errorf("chain missing the plugin dir mkdir: %s", chain)
				}
				if removed {
					t.Errorf("web-on chain removes the plugin dir: %s", chain)
				}
				if !strings.Contains(chain, envLine+" >> "+hermesAgentEnvPath) {
					t.Errorf("chain does not upsert %s into %s: %s", webPipeURLEnvName, hermesAgentEnvPath, chain)
				}
				if !strings.Contains(chain, "grep -q '^"+webPipeURLEnvName+"=' "+hermesAgentEnvPath) {
					t.Errorf("the .env upsert is not grep-guarded (it must stay idempotent): %s", chain)
				}
				if strings.Contains(chain, "sed -i") {
					t.Errorf("web-on chain deletes the .env line: %s", chain)
				}
			case false:
				if pluginYAML != "" || pluginPy != "" {
					t.Errorf("web-off chain carries a plugin payload: %v", payloads)
				}
				if !removed {
					t.Errorf("web-off chain does not remove the plugin dir: %s", chain)
				}
				if !strings.Contains(chain, "sed -i '/^"+webPipeURLEnvName+"=/d' "+hermesAgentEnvPath) {
					t.Errorf("web-off chain does not delete the .env line: %s", chain)
				}
				if strings.Contains(chain, envLine) {
					t.Errorf("web-off chain re-adds the .env line: %s", chain)
				}
				for _, path := range []string{hermesPluginDir + "/plugin.yaml", hermesPluginDir + "/__init__.py"} {
					if _, ok := payloads[path]; ok {
						t.Errorf("web-off chain still writes %s", path)
					}
				}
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
		if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}, NoticeContext{}); err != nil {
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
		err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}, NoticeContext{})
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
	if err := StartHermes(r, ports, "code", &sandbox.Env{HermesPassword: fixturePassword}, sandbox.Addon{}, NoticeContext{}); err != nil {
		t.Fatalf("StartHermes = %v", err)
	}
	// The env file carries the slot's AgentVM port, so pin the secret-bearing
	// payload against the renderer for THIS ports family (the byte-exact
	// capture pin lives in TestHermesEnvFixture).
	envPayload := base64.StdEncoding.EncodeToString([]byte(HermesWebuiEnvText("code", fixtureAgentPython, ports,
		&sandbox.Env{HermesPassword: fixturePassword})))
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
// sleeping between attempts like bash's wait_for_hermes. The probe rides the
// AgentVM loopback to the guest agent; the AgentWeb trap (the session-gated
// Homebase proxy) must stay untouched.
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
	webPort, webHits := agentWebTrap(t)
	ports.AgentWeb = webPort
	if err := WaitHermes(ports); err != nil {
		t.Fatalf("WaitHermes = %v", err)
	}
	if hits != 4 || atomic.LoadInt32(sleeps) != 3 {
		t.Errorf("hits=%d sleeps=%d, want 4 attempts and 3 waits", hits, atomic.LoadInt32(sleeps))
	}
	if n := atomic.LoadInt32(webHits); n != 0 {
		t.Errorf("readiness probe dialled the session-gated AgentWeb proxy (port %d) %d times; want 0", webPort, n)
	}
}

// TestWaitHermesTimesOutNamingLogs checks that failure names the unit and the
// guest log paths bash prints for diagnosis — and that the port named is the
// guest agent's AgentVM loopback, never the session-gated AgentWeb proxy.
func TestWaitHermesTimesOutNamingLogs(t *testing.T) {
	sleeps := stubHermesSleep(t)
	var hits int32
	ports := healthServer(t, func(w http.ResponseWriter, req *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	webPort, webHits := agentWebTrap(t)
	ports.AgentWeb = webPort
	err := WaitHermes(ports)
	if err == nil {
		t.Fatal("WaitHermes succeeded on permanent 503")
	}
	for _, frag := range []string{
		"hermes-webui", "systemctl status", "journalctl",
		"/home/agent/.local/state/hermes-webui/webui.log",
		"/home/agent/.local/state/hermes-webui/webui.err",
		fmt.Sprintf("guest agent port %d", ports.AgentVM),
	} {
		if !strings.Contains(err.Error(), frag) {
			t.Errorf("error = %q, want %q", err, frag)
		}
	}
	if strings.Contains(err.Error(), fmt.Sprintf("port %d", webPort)) {
		t.Errorf("error = %q, must not name the AgentWeb proxy port %d", err, webPort)
	}
	if hits != 30 || atomic.LoadInt32(sleeps) > 30 {
		t.Errorf("hits=%d sleeps=%d, want 30 attempts on the AgentVM port", hits, atomic.LoadInt32(sleeps))
	}
	if n := atomic.LoadInt32(webHits); n != 0 {
		t.Errorf("readiness probe dialled the AgentWeb proxy %d times; want 0", n)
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
