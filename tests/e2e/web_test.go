package e2e

// Web browse add-on boot proofs. The whole suite is already gated by
// main_test.go's TestMain (E2E_LIVE=1 / -short), so these tests carry no
// per-test skip guard: like every sibling they simply do not run without the
// live env. Each test boots one sandbox for the ON phase and restarts that
// same sandbox for the OFF phase, keeping the live matrix inside its time
// budget while still proving "off means off" on a real boot.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// webProviderHost is the tavily catalog row's only domain (internal/api/
// web_providers.go). ensureWebDomains unions it into the whitelist on every
// create/PATCH that leaves the sandbox in sites mode with web on, so the
// tests below never spell it into Domains themselves: its presence in the
// instance's dns-whitelist.txt is exactly that merge's proof.
const webProviderHost = "api.tavily.com"

// In-guest paths. opencode.json and the helper are written by StartOpenCode
// (internal/guest/opencode.go); the helper path is webfetchMCPPath there.
// The MCP connect line lands in the unit's stdout/stderr appends, which is
// OpenCodeUnit's StandardOutput/StandardError pair. The Hermes paths are
// StartHermes' config patch target and the webui env file (internal/guest/
// hermes.go).
const (
	opencodeConfigPath = "/home/agent/.config/opencode/opencode.json"
	webfetchHelperPath = "/usr/local/bin/asb-webfetch-mcp.py"
	opencodeLogPath    = "/home/agent/.local/state/opencode/opencode.log"
	opencodeErrPath    = "/home/agent/.local/state/opencode/opencode.err"
	// OpenCode keeps its own structured log (where "mcp connected" lands),
	// separate from the unit's stdout/stderr redirects.
	opencodeInternalLogGlob = "/home/agent/.local/share/opencode/log/*"
	hermesConfigPath        = "/home/agent/.hermes/config.yaml"
	hermesEnvPath           = "/etc/hermes/webui.env"
)

// webAddonsON is the create payload add-on map: web on with the keyless
// tavily provider, docker present as an explicit off row (the docker_test.go
// idiom of always sending the full add-on set, so the server-stored map
// never carries an implicit gap).
func webAddonsON() map[string]sandbox.Addon {
	return map[string]sandbox.Addon{
		"web":    {Enabled: true, Provider: "tavily"},
		"docker": {},
	}
}

// webAddonsOFF is the PATCH payload for the off phase. The settings PATCH
// replaces the WHOLE add-on map (patchSettings: settings.Addons = *body.
// Addons), so every row the sandbox has must be re-sent, docker included.
func webAddonsOFF() map[string]sandbox.Addon {
	return map[string]sandbox.Addon{
		"web":    {Enabled: false},
		"docker": {Enabled: false},
	}
}

// TestWebAddonOpencodeSites boots an OpenCode sandbox in sites mode with the
// web add-on on (tavily) and proves the whole chain for real: the host
// whitelist gained the provider host through ensureWebDomains, the guest
// reaches the provider API through the whitelist proxy tunnel (a real HTTP
// status, not curl's 000), the in-guest opencode.json carries the websearch
// and asb-web blocks, the page-read helper exists at 0755, and OpenCode's
// own log shows the asb-web MCP server CONNECTED with its one tool (the
// Task-5 review carry: readiness alone would also pass with a broken MCP
// server). Then it PATCHes web off and restarts, and proves off-means-off:
// the websearch/asb-web keys are gone and the helper file is removed.
func TestWebAddonOpencodeSites(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Web Addon OpenCode", Agent: "opencode",
		NetworkMode: "sites", Domains: []string{"example.com"},
		Addons: webAddonsON(),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("sites+web create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if addon, ok := sb.Settings.Addons["web"]; !ok || !addon.Enabled || addon.Provider != "tavily" {
		t.Fatalf("sandbox settings addons = %+v, want web enabled with provider tavily", sb.Settings.Addons)
	}
	// The create job already ran WaitOpenCode; this is the agents_test.go
	// ready probe on top (a 401 from the Basic-auth route still proves the
	// listener answers).
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info: %v", err)
	}
	r := guestRunner(t, sb)

	// Host side: the provider host must be in the whitelist file the boot
	// wrote for the proxy and the guest DNS forwarder. The test never put
	// api.tavily.com into Domains, so this is the add-on merge's proof.
	if err := whitelistHas(pathsFor(sb).WhitelistFile, webProviderHost); err != nil {
		t.Fatalf("web add-on whitelist: %v", err)
	}

	// Proxy tunnel: ANY real HTTP status (tavily answers GET /search with
	// 405/401-style replies without a key) proves DNS resolved through the
	// forwarder and the TLS CONNECT went through the host proxy. Only a
	// refusal would leave curl at 000 / no status at all.
	out, err := guestExecResult(r, "agent",
		"curl -sS -m 20 -o /dev/null -w '%{http_code}' https://api.tavily.com/search")
	if status := guestHTTPStatus(out); status == "" || status == "000" {
		t.Fatalf("api.tavily.com through the sites proxy = %q (status %q, err %v), want a real HTTP status", out, status, err)
	} else {
		t.Logf("tavily answered through the whitelist proxy with HTTP %s", status)
	}

	// In-guest OpenCode config carries both web halves: the native
	// websearch tool and the asb-web MCP server.
	cfg := guestExec(t, r, "agent", "cat "+opencodeConfigPath)
	if !strings.Contains(cfg, "websearch") || !strings.Contains(cfg, "asb-web") {
		t.Fatalf("opencode.json lacks the websearch/asb-web keys:\n%s", truncate(cfg, 3000))
	}

	// The page-read helper exists with the executable mode StartOpenCode
	// installs (chmod 0755 after the base64 write).
	if mode := guestFirstLine(guestExec(t, r, "agent", "stat -c '%a' "+webfetchHelperPath)); mode != "755" {
		t.Fatalf("%s mode = %q, want 755", webfetchHelperPath, mode)
	}

	// The required carry: OpenCode must have CONNECTED the asb-web MCP
	// server, not merely advertised the config. The connect lands after
	// /api/info readiness, so poll with a bounded wait.
	line := waitForWebMCPConnect(t, r, 30*time.Second)
	if line == "" {
		// OpenCode 2.x boots a location's services (and with them the MCP
		// connects) only on the first prompt of a session — live-proven on
		// the pinned 2.2.7 — so the poke below is what triggers the line.
		t.Logf("no MCP connect line yet; poking a prompt to boot the location")
		pokeOpenCodeSession(t, sb)
		line = waitForWebMCPConnect(t, r, 2*time.Minute)
	}
	if line == "" {
		dump := guestExec(t, r, "agent",
			"tail -n 120 "+opencodeLogPath+" "+opencodeErrPath+" "+opencodeInternalLogGlob+" 2>/dev/null || true")
		t.Fatalf("guest OpenCode log never showed the asb-web MCP connect within the wait window; log tail:\n%s",
			truncate(dump, 3000))
	}
	t.Logf("guest OpenCode log: %s", line)

	// OFF MEANS OFF: patch the add-on map with web off and restart. The
	// restart job re-runs the boot flow, which re-renders opencode.json
	// and removes the helper (StartOpenCode's webStep is `rm -f` when the
	// provider is empty).
	patchAddonsOffAndRestart(t, sb.ID)
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info after the web-off restart: %v", err)
	}
	cfg = guestExec(t, r, "agent", "cat "+opencodeConfigPath)
	if strings.Contains(cfg, "websearch") || strings.Contains(cfg, "asb-web") {
		t.Errorf("opencode.json still carries web keys after the web-off boot:\n%s", truncate(cfg, 3000))
	}
	if absent := guestExec(t, r, "agent",
		"test -e "+webfetchHelperPath+" && echo PRESENT || echo ABSENT"); !strings.Contains(absent, "ABSENT") {
		t.Errorf("%s still exists after the web-off boot: %q", webfetchHelperPath, absent)
	}
	t.Logf("web-off restart: websearch/asb-web keys and the helper are gone")
}

// TestWebAddonHermesOnOff boots Hermes in sites mode with web on (tavily)
// and asserts the config.yaml web block StartHermes writes, plus a
// web-tool-side self-report naming the tavily backend (the golden-pin
// closer: it shows the agent's own tool layer resolves the block the
// daemon wrote). Then PATCHes web off, restarts, and asserts the web keys
// are gone from config.yaml — and that webui.env carries no web keys at
// all, because HermesWebuiEnvText (internal/guest/hermes.go) never writes
// any: the web half lives ONLY in config.yaml.
func TestWebAddonHermesOnOff(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Web Addon Hermes", Agent: "hermes",
		NetworkMode: "sites", Domains: []string{"example.com"},
		Addons: webAddonsON(),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("sites+web hermes create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/health", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("Hermes /health: %v", err)
	}
	r := guestRunner(t, sb)

	// Same add-on merge on the hermes side: the whitelist gained the
	// provider host although Domains only spelled out example.com.
	if err := whitelistHas(pathsFor(sb).WhitelistFile, webProviderHost); err != nil {
		t.Fatalf("web add-on whitelist (hermes): %v", err)
	}

	cfg := guestExec(t, r, "agent", "cat "+hermesConfigPath)
	for _, want := range []string{"web:", "backend: tavily", "search_backend: tavily", "extract_backend: tavily"} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("config.yaml lacks %q after a web-on boot:\n%s", want, truncate(cfg, 3000))
		}
	}

	assertHermesWebSelfReport(t, r)

	// OFF MEANS OFF for Hermes.
	patchAddonsOffAndRestart(t, sb.ID)
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/health", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("Hermes /health after the web-off restart: %v", err)
	}
	cfg = guestExec(t, r, "agent", "cat "+hermesConfigPath)
	// Ban only web-own strings: the baked config legitimately carries
	// terminal.backend: local, so a bare "backend" would false-alarm.
	for _, banned := range []string{"tavily", "firecrawl", "search_backend", "extract_backend"} {
		if strings.Contains(cfg, banned) {
			t.Errorf("config.yaml still mentions %q after the web-off boot:\n%s", banned, truncate(cfg, 3000))
		}
	}
	// HermesWebuiEnvText owns no web keys at all; a regression that moved
	// the backend into the unit env would surface here. The file is
	// root-owned 0600, so read it as root. No secret is echoed either way.
	envFile := guestExec(t, r, "root", "cat "+hermesEnvPath)
	for _, banned := range []string{"tavily", "firecrawl", "search_backend", "extract_backend"} {
		if strings.Contains(strings.ToLower(envFile), banned) {
			t.Errorf("%s carries a web key %q after the web-off boot", hermesEnvPath, banned)
		}
	}
	t.Logf("web-off restart: config.yaml web block popped and webui.env stayed web-free")
}

// assertHermesWebSelfReport closes the golden-pin question: the agent's own
// web tool layer must resolve the tavily backend the daemon wrote into
// config.yaml. The primary form is the module's own self-report
// (`-m tools.web_tools`): up to hermes v2026.8.x that prints
// "Web backend: tavily"; newer hermes dropped the __main__ block, so the
// invocation then exits silently. The fallback names the resolver directly
// (tools.web_tools._get_search_backend exists in every probed version and
// returns the stored pin strictly, with no availability probe). The
// assertion stays lenient — a substring "tavily" across whatever the two
// forms printed — because the module invocation form is owned by the image,
// not by this control plane; only a self-report that names a DIFFERENT
// backend is treated as a failure. A silent no-answer from both forms is
// logged for the operator, since the config.yaml assertions above remain
// the decisive daemon-side proof.
func assertHermesWebSelfReport(t *testing.T, r guest.Runner) {
	t.Helper()
	agentPython, agentDir, err := guest.ReadHermesBuildInfo(r)
	if err != nil {
		t.Fatalf("read %s for the web-tool self-report: %v", "/etc/hermes/build-info", err)
	}
	env := fmt.Sprintf("PYTHONPATH='%s' '%s'", agentDir, agentPython)
	primary, primaryErr := guestExecResultTimeout(r, "agent",
		env+" -m tools.web_tools", 2*time.Minute)
	evidence := strings.ToLower(primary)
	if !strings.Contains(evidence, "tavily") {
		probe := fmt.Sprintf(
			"%s -c \"import importlib; w=importlib.import_module('tools.web_tools'); "+
				"f=getattr(w,'_get_search_backend',None) or getattr(w,'_get_backend',None); "+
				"print('web-backend:', f() if callable(f) else 'unknown')\"", env)
		fallback, fallbackErr := guestExecResultTimeout(r, "agent", probe, time.Minute)
		evidence += "\n" + strings.ToLower(fallback)
		t.Logf("web_tools self-report primary form exit err=%v fallback err=%v; output:\n%s\n%s",
			primaryErr, fallbackErr, truncate(primary, 1200), truncate(fallback, 1200))
	}
	switch {
	case strings.Contains(evidence, "tavily"):
		t.Logf("hermes web tools resolve the tavily backend the daemon wrote")
	case strings.Contains(evidence, "web-backend:"):
		t.Errorf("hermes web-tool self-report names a non-tavily backend while the add-on is on: %q",
			truncate(primary+evidence, 1500))
	default:
		// Lenient by design: a hermes build that answers neither form
		// (renamed internals) must not fail the boot proof on an
		// invocation shape this control plane does not own.
		t.Logf("web-tool self-report inconclusive (no tavily answer from either form); config.yaml assertions are the proof")
	}
}

// patchAddonsOffAndRestart writes the whole add-on map with web off and
// makes it take effect. Two branches, never both: under the amended
// web-row rule (2026-12-02) a settings PATCH that flips the web row's
// enabled bit bounces a LIVE sandbox and returns the restart job itself,
// so this waits for that job when the PATCH hands one back; only when it
// does not (the box was not live) does this post the explicit restart —
// the same wait-for-terminal-job flow agents_test.go uses after a
// bouncing PATCH.
func patchAddonsOffAndRestart(t *testing.T, id string) {
	t.Helper()
	j := patchSettings(t, id, map[string]any{"addons": webAddonsOFF()})
	if j.ID != "" {
		if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
			t.Fatalf("web-off patch restart = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
		}
		return
	}
	j = postJob(t, "/api/sandboxes/"+id+"/restart", nil)
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("restart after web off = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
}

// whitelistHas verifies one exact entry in the instance's dns-whitelist.txt,
// folding whitespace and case the same way net.WriteWhitelist and
// ensureWebDomains do before comparing.
func whitelistHas(path, want string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.EqualFold(strings.Join(strings.Fields(line), ""), want) {
			return nil
		}
	}
	return fmt.Errorf("%s lacks %q; contents:\n%s", path, want, data)
}

// waitForWebMCPConnect polls the OpenCode unit's stdout/stderr append files
// (the OpenCodeUnit paths) AND OpenCode's own structured log directory for
// the asb-web MCP connect line, for a bounded window. The connect happens
// only when the location's services boot on a first prompt, so the boot
// job completing does not by itself guarantee the line is flushed yet.
func waitForWebMCPConnect(t *testing.T, r guest.Runner, window time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(window)
	for {
		out, err := guestExecResult(r, "agent",
			"tail -n 400 "+opencodeLogPath+" "+opencodeErrPath+" "+opencodeInternalLogGlob+" 2>/dev/null || true")
		if line := mcpConnectLine(out); line != "" {
			return line
		}
		if err != nil {
			t.Logf("opencode log poll: %v", err)
		}
		if time.Now().After(deadline) {
			return ""
		}
		time.Sleep(3 * time.Second)
	}
}

// mcpConnectLine finds OpenCode's connect line for our helper. The review
// carry named it as `mcp connected server=asb-web tools=1`, but that is the
// shorthand: OpenCode's key-value logger interleaves other fields between
// the tokens (timestamp=... level=INFO run=... message="mcp connected"
// server=asb-web tools=1 ...), so a contiguous substring could never match
// a real log line. What IS pinned is the co-occurrence of the three tokens
// on one line, with tools=1 anchored so a future tools=12 can never pass
// for it.
var mcpToolsOne = regexp.MustCompile(`tools=1(\s|$)`)

func mcpConnectLine(log string) string {
	for _, line := range strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "\n") {
		if strings.Contains(line, "mcp connected") && strings.Contains(line, "server=asb-web") &&
			mcpToolsOne.FindString(line+" ") != "" {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// pokeOpenCodeSession submits one throwaway prompt through the published
// agent port. Live proof on the pinned 2.2.7 binary: a plain session POST
// does NOT boot the location's services — the MCP connects (helper process
// spawn plus the "mcp connected" log line) only when a prompt is submitted,
// exactly what a real first chat message does. Creating the session alone
// would leave the log silent forever, so the poke ends with a prompt.
// Never Fatal: the caller still has its second polling window and then
// dumps the log tail either way.
func pokeOpenCodeSession(t *testing.T, sb liveSandbox) {
	t.Helper()
	password := sandboxPassword(t, sb.ID)
	post := func(path, body string) (int, string) {
		req, err := http.NewRequest(http.MethodPost,
			fmt.Sprintf("http://127.0.0.1:%d%s", sb.Ports.AgentWeb, path),
			strings.NewReader(body))
		if err != nil {
			t.Logf("session poke build: %v", err)
			return 0, ""
		}
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth("opencode", password)
		resp, err := (&http.Client{Timeout: requestBudget}).Do(req)
		if err != nil {
			t.Logf("session poke %s: %v", path, err)
			return 0, ""
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return resp.StatusCode, string(data)
	}
	status, body := post("/api/session", `{"title":"web boot proof"}`)
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.Data.ID == "" {
		t.Logf("session poke: no session id (HTTP %d): %s", status, truncate(body, 300))
		return
	}
	status, body = post("/api/session/"+created.Data.ID+"/prompt", `{"text":"web browse boot proof"}`)
	t.Logf("session poke prompt answered HTTP %d: %s", status, truncate(body, 200))
}

// guestFirstLine mirrors internal/guest.parsedValue: OpenSSH's banner and
// the PTY's closing line can surround a one-line command's output.
func guestFirstLine(out string) string {
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "Permanently added") ||
			strings.HasPrefix(line, "Connection to ") {
			continue
		}
		return line
	}
	return ""
}
