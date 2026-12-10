package e2e

// Web browse add-on boot proofs for the self-hosted pipe era. The whole
// suite is already gated by main_test.go's TestMain (E2E_LIVE=1 / -short),
// so these tests carry no per-test skip guard: like every sibling they
// simply do not run without the live env. Each test boots one sandbox, and
// the on/off family tests restart that same sandbox for the OFF phase,
// keeping the live matrix inside its time budget while still proving
// "off means off" on a real boot.
//
// Assertion placement follows the pipe's topology: the per-slot listener is
// host-side at 127.0.0.1:<ports.WebPipe>, and the guest reaches the SAME
// listener through the pinned QEMU guestfwd endpoint 10.0.2.100:8444
// (internal/vm.WebPipeGuestPort). Guest-side curls prove the guestfwd
// segment; host-side requests prove the listener and admission. Model-only
// is where the guest-side public-egress refusals belong (slirp restrict=on);
// sites-mode boxes carry public traffic on the 80/443 DNAT to the whitelist
// proxy instead — a different tunnel, so a different assertion per mode.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// In-guest paths. opencode.json and the helper are written by StartOpenCode
// (internal/guest/opencode.go); the helper path is webfetchMCPPath there.
// The MCP connect line lands in the unit's stdout/stderr appends, which is
// OpenCodeUnit's StandardOutput/StandardError pair. The Hermes paths are
// StartHermes' config patch target, the asb plugin dir, the agent-owned
// .env carrying the pipe endpoint, and the webui env file
// (internal/guest/hermes.go).
const (
	opencodeConfigPath = "/home/agent/.config/opencode/opencode.json"
	webfetchHelperPath = "/usr/local/bin/asb-webfetch-mcp.py"
	opencodeLogPath    = "/home/agent/.local/state/opencode/opencode.log"
	opencodeErrPath    = "/home/agent/.local/state/opencode/opencode.err"
	// OpenCode keeps its own structured log (where "mcp connected" lands),
	// separate from the unit's stdout/stderr redirects.
	opencodeInternalLogGlob = "/home/agent/.local/share/opencode/log/*"
	hermesConfigPath        = "/home/agent/.hermes/config.yaml"
	hermesWebuiEnvPath      = "/etc/hermes/webui.env"
	hermesPluginDir         = "/home/agent/.hermes/plugins/asb"
	hermesAgentEnvPath      = "/home/agent/.hermes/.env"
	hermesWebuiLogGlob      = "/home/agent/.local/state/hermes-webui/*"

	// webPipeGuestURL is the SAME per-slot listener the guest sees, pinned
	// by internal/vm's guestfwd segment (internal/guest/webfetchmcp.go
	// pins the helper to this literal; TestWebPipeGuestEndpointMatchesVM
	// pins the two halves agree).
	webPipeGuestURL = "http://10.0.2.100:8444"
)

// offLedgerRefusalSentence mirrors webpipe's §6 partner-directive body
// (internal/webpipe/admit.go offLedgerRefusal) VERBATIM. The unit test
// TestFetchOffListRefusedNoEgress pins the transport-free half; here the
// exact-match wire body over a live listener proves no transport ever ran,
// because no transport leg can produce this sentence.
const offLedgerRefusalSentence = "fetch refused: that URL was not returned by a recent search on this " +
	"sandbox. Search first with the web tool (a site: query works), then read one of the URLs it returns."

// webAddonsON is the create payload add-on map: web on (the row is
// {enabled} only now), docker present as an explicit off row (the
// docker_test.go idiom of always sending the full add-on set, so the
// server-stored map never carries an implicit gap).
func webAddonsON() map[string]sandbox.Addon {
	return map[string]sandbox.Addon{
		"web":    {Enabled: true},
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

// TestWebServiceStatus proves the host half of the pipe on a live web box
// WITHOUT touching the guest: rootless docker is a live prerequisite (like
// docker_test.go, no skip-guard — this host runs rootless docker, and if
// the daemon were down the web boot itself would have failed with the
// honest absence sentence). The status route must list all three services
// RUNNING, and the running sandbox's webpipe must answer a real search
// host-side on its slot port.
func TestWebServiceStatus(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Web Service Status", Agent: "opencode",
		NetworkMode: "model-only", Addons: webAddonsON(),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("web create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	code, raw := request(context.Background(), authClient, http.MethodGet, "/api/server/web-service", nil)
	var status struct {
		Available bool `json:"available"`
		Error     string
		Services  []struct {
			Name  string `json:"name"`
			State string `json:"state"`
			Image string `json:"image"`
		} `json:"services"`
	}
	decodeOK(t, code, raw, &status)
	if !status.Available {
		t.Fatalf("web-service reports the pipe unavailable: %q", status.Error)
	}
	want := map[string]bool{"asb-searxng": false, "asb-tor": false, "asb-reader": false}
	for _, svc := range status.Services {
		t.Logf("web-service row: %s state=%s image=%s", svc.Name, svc.State, svc.Image)
		if _, known := want[svc.Name]; known {
			want[svc.Name] = true
			if svc.State != "running" {
				t.Errorf("web-service %s state = %q, want running", svc.Name, svc.State)
			}
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("web-service status lists no row for %s: %s", name, raw)
		}
	}

	// The running sandbox's own listener, host-side: a real search answers
	// with results (no per-engine promises — only that the searxng leg
	// returned at least one usable row).
	reply, err := pipeGetSearch(sb, "open home server")
	if err != nil {
		t.Fatalf("host-side GET /search on slot webpipe: %v", err)
	}
	if len(reply.Results) == 0 {
		t.Fatalf("host-side search returned no results: %s", reply.raw)
	}
	t.Logf("host-side search on 127.0.0.1:%d returned %d results (first: %s)",
		sb.Ports.WebPipe, len(reply.Results), reply.Results[0].URL)
}

// TestWebModelOnlyPipe is the pipe's full model-only story on one boot:
// the guest reaches the pinned guestfwd endpoint and gets results; the
// guest's own public egress stays refused (slirp restrict — model-only is
// where guest refusals belong); the host-side listener refuses a URL no
// search returned with the §6 sentence and zero upstream egress; the SAME
// listener admits a URL its own search just returned (the ledger proof);
// and guest OpenCode CONNECTS the asb-web MCP server with its two tools.
func TestWebModelOnlyPipe(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Web Model Pipe", Agent: "opencode",
		NetworkMode: "model-only", Addons: webAddonsON(),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("model-only+web create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info: %v", err)
	}
	r := guestRunner(t, sb)

	// Guest side, guestfwd segment: the pinned endpoint answers a search.
	out := guestExecTimeout(t, r, "agent",
		"curl -sS -m 45 "+webPipeGuestURL+"/search?q=open+home+server", 90*time.Second)
	if !strings.Contains(out, "results") {
		t.Fatalf("in-guest curl %s/search lacks a results array:\n%s", webPipeGuestURL, truncate(out, 2000))
	}
	t.Logf("guest curl through guestfwd 8444 answered with a results payload")

	// Model-only air-gap stays true: the guest's OWN public egress is
	// refused at the hardware layer (restrict=on slirp — no proxy tunnel in
	// this mode), regardless of the add-on.
	cURL, cErr := guestExecResultTimeout(r, "agent",
		"curl -sS -m 15 -o /dev/null -w '%{http_code}' https://example.com", 30*time.Second)
	if status := guestHTTPStatus(cURL); status != "" && status != "000" {
		t.Fatalf("model-only guest reached the public web through curl (HTTP %s): %q", status, cURL)
	}
	// The refusal is curl's OWN exit 6 (could not resolve host): slirp's
	// restrict=on drops public DNS, so the process must die with exactly
	// that code — the explicit-exit pin mirrors the exit-7 hardening in
	// TestWebOffMeansOff. The exec error is the expected outcome here,
	// never a harness surprise.
	var airGapErr *exec.ExitError
	if !errors.As(cErr, &airGapErr) || airGapErr.ExitCode() != 6 || !strings.Contains(cURL, "000") {
		t.Fatalf("model-only guest curl https://example.com must fail with curl exit 6 (public DNS refused): out=%q err=%v",
			truncate(cURL, 500), cErr)
	}
	t.Logf("model-only guest curl refused as expected: %q (err=%v)", strings.TrimSpace(cURL), cErr)

	// Host-side ledger refusal: a URL no search on this sandbox ever
	// returned answers with the §6 sentence VERBATIM, and that body is
	// itself the zero-egress proof — admission runs before any transport,
	// and no tor/direct/wayback leg can produce this sentence (the unit
	// seam TestFetchOffListRefusedNoEgress pins the zero-dial behaviour).
	// The tight timing bound below is the live belt.
	missing := fmt.Sprintf("https://definitely-not-searched-%s.example/", randToken())
	started := time.Now()
	refused, err := pipePostFetch(sb, missing)
	if err != nil {
		t.Fatalf("host-side POST /fetch: %v", err)
	}
	elapsed := time.Since(started)
	if refused.Error != offLedgerRefusalSentence {
		t.Fatalf("off-ledger fetch body = %q, want the §6 sentence verbatim (%q); full reply: %s",
			refused.Error, offLedgerRefusalSentence, refused.raw)
	}
	if elapsed > 5*time.Second {
		t.Errorf("off-ledger refusal took %s — a transport attempt would not answer that fast", elapsed)
	}
	t.Logf("off-ledger /fetch refused verbatim in %s (no egress)", elapsed)

	// Ledger proof end to end: a host-side search records its results, and
	// /fetch of a URL that search returned is admitted and answers with
	// page text. Live engines vary, so walk a few results and fail with
	// every reply body if none extracts — never softer.
	search, err := pipeGetSearch(sb, "open home server")
	if err != nil {
		t.Fatalf("host-side GET /search: %v", err)
	}
	if len(search.Results) == 0 {
		t.Fatalf("host-side search returned no results: %s", search.raw)
	}
	var tried []string
	fetchedOK := false
	for _, res := range search.Results[:min(len(search.Results), 4)] {
		res2, ferr := pipePostFetch(sb, res.URL)
		if ferr != nil {
			tried = append(tried, fmt.Sprintf("%s: %v", res.URL, ferr))
			continue
		}
		if res2.Error != "" {
			tried = append(tried, fmt.Sprintf("%s: error %q", res.URL, res2.Error))
			continue
		}
		if strings.TrimSpace(res2.Text) == "" {
			tried = append(tried, fmt.Sprintf("%s: empty text via %s", res.URL, res2.Via))
			continue
		}
		fetchedOK = true
		t.Logf("/fetch of searched URL %s admitted via %s: %d bytes of text",
			res.URL, res2.Via, len(res2.Text))
		break
	}
	if !fetchedOK {
		t.Fatalf("no searched result survived /fetch with text (admission end-to-end proof failed):\n%s",
			strings.Join(tried, "\n"))
	}

	// In-guest OpenCode config carries both web halves, and the helper is
	// on disk at the mode StartOpenCode installs.
	cfg := guestExec(t, r, "agent", "cat "+opencodeConfigPath)
	if !strings.Contains(cfg, "websearch") || !strings.Contains(cfg, "asb-web") {
		t.Fatalf("opencode.json lacks the websearch/asb-web keys:\n%s", truncate(cfg, 3000))
	}
	if mode := guestFirstLine(guestExec(t, r, "agent", "stat -c '%a' "+webfetchHelperPath)); mode != "755" {
		t.Fatalf("%s mode = %q, want 755", webfetchHelperPath, mode)
	}

	// OpenCode must have CONNECTED the asb-web MCP server, not merely
	// advertised the config. The connect lands after /api/info readiness,
	// so poll with a bounded wait; the pinned 2.2.7 boots a location's
	// services (and with them the MCP connects) only on the first prompt
	// of a session, so the poke is what triggers the line.
	line := waitForWebMCPConnect(t, r, 30*time.Second)
	if line == "" {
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
}

// TestWebSitesBoxWhitelistAdmission proves sites-mode pipe admission is
// ledger OR whitelist: a user-whitelisted host is fetched WITHOUT any prior
// search, a URL the pipe's own search just returned is fetched even though
// no whitelist lists it (the add-on promise — searching must never require
// whitelisting), and a host off-ledger AND off-whitelist is refused with the
// §6 sentence, never a whitelist plea. The whitelist edit that moves
// example.com in lands through the domains PATCH — which BOUNCES the live
// box (the pipe re-boots with the new list). Both guest tunnels are pinned
// separately: public 443 rides the whitelist proxy DNAT, the pipe rides
// guestfwd 8444.
func TestWebSitesBoxWhitelistAdmission(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Web Sites Admission", Agent: "opencode",
		NetworkMode: "sites", Domains: []string{"example.net"},
		Addons: webAddonsON(),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("sites+web create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info: %v", err)
	}
	r := guestRunner(t, sb)

	// Pre-PATCH baseline: the stored whitelist (example.net) admits its
	// host unsearched, and example.com — off-ledger AND off-whitelist —
	// is refused with the §6 sentence.
	netReply, err := pipePostFetch(sb, "https://example.net/")
	if err != nil {
		t.Fatalf("host-side POST /fetch example.net: %v", err)
	}
	if netReply.Error != "" || strings.TrimSpace(netReply.Text) == "" {
		t.Fatalf("whitelisted example.net fetch = %q (via %q), want text with no error", netReply.Error, netReply.Via)
	}
	t.Logf("whitelisted example.net admitted unsearched via %s (%d bytes)", netReply.Via, len(netReply.Text))
	comReply, err := pipePostFetch(sb, "https://example.com/")
	if err != nil {
		t.Fatalf("host-side POST /fetch example.com: %v", err)
	}
	if comReply.Error != offLedgerRefusalSentence {
		t.Fatalf("pre-PATCH example.com reply = %q, want the §6 sentence verbatim", comReply.raw)
	}

	// Move example.com into the whitelist. A Domains write bounces the
	// live box (patchSettings bounce ladder), and the restarted pipe boots
	// with the new list — this wait is that restart job. The box is live
	// (we just created it), so a bounce-free write here would mean the
	// domains rule changed.
	patch := patchSettings(t, sb.ID, map[string]any{"domains": []string{"example.com"}})
	if patch.ID == "" {
		t.Fatal("a live-box domains PATCH must bounce the sandbox and return the restart job")
	}
	if done := waitJob(t, patch.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("domains PATCH restart = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info after the domains bounce: %v", err)
	}

	// User-whitelisted example.com now passes WITHOUT a prior search — the
	// whitelist stays a search-free channel; the ledger is the add-on's own
	// channel, pinned below.
	comReply, err = pipePostFetch(sb, "https://example.com/")
	if err != nil {
		t.Fatalf("host-side POST /fetch example.com post-PATCH: %v", err)
	}
	if comReply.Error != "" || strings.TrimSpace(comReply.Text) == "" {
		t.Fatalf("whitelisted example.com fetch = %q (via %q), want text with no error", comReply.Error, comReply.Via)
	}
	t.Logf("user-whitelisted example.com admitted unsearched via %s (%d bytes)",
		comReply.Via, len(comReply.Text))

	// example.org was never whitelisted nor searched: refused with the §6
	// sentence — the refusal must teach the flow, not ask for domains.
	orgReply, err := pipePostFetch(sb, "https://example.org/")
	if err != nil {
		t.Fatalf("host-side POST /fetch example.org: %v", err)
	}
	if orgReply.Error != offLedgerRefusalSentence {
		t.Fatalf("example.org reply = %q, want the §6 sentence verbatim", orgReply.raw)
	}

	// The add-on promise on a sites box (the manual-test regression): a URL
	// this pipe's own search returned is admitted even though NO whitelist
	// lists it — searching must never require whitelisting the whole web.
	// Live engines vary, so walk a few results and fail with every reply
	// body if none extracts — never softer.
	search, err := pipeGetSearch(sb, "site admission proof")
	if err != nil {
		t.Fatalf("host-side GET /search: %v", err)
	}
	if len(search.Results) == 0 {
		t.Fatalf("host-side search returned no results: %s", search.raw)
	}
	var tried []string
	admitted := false
	for _, res := range search.Results[:min(len(search.Results), 4)] {
		res2, ferr := pipePostFetch(sb, res.URL)
		if ferr != nil {
			tried = append(tried, fmt.Sprintf("%s: %v", res.URL, ferr))
			continue
		}
		if res2.Error != "" {
			tried = append(tried, fmt.Sprintf("%s: error %q", res.URL, res2.Error))
			continue
		}
		if strings.TrimSpace(res2.Text) == "" {
			tried = append(tried, fmt.Sprintf("%s: empty text via %s", res.URL, res2.Via))
			continue
		}
		admitted = true
		t.Logf("searched URL %s admitted on a sites box via %s (%d bytes), whitelist untouched",
			res.URL, res2.Via, len(res2.Text))
		break
	}
	if !admitted {
		t.Fatalf("no searched result survived /fetch on a sites box (add-on promise failed):\n%s",
			strings.Join(tried, "\n"))
	}

	// Guest tunnels, one assertion per spec: public traffic rides the
	// whitelist proxy (80/443 DNAT) and answers with example.com's real
	// HTTP 200...
	proxy := guestExec(t, r, "agent",
		"curl -sS -m 30 -o /dev/null -w '%{http_code}' https://example.com")
	if status := guestHTTPStatus(proxy); status != "200" {
		t.Fatalf("example.com through the sites proxy = %q (%q), want HTTP 200", status, proxy)
	}
	// ...while the pipe reaches the guest over the guestfwd segment.
	out := guestExecTimeout(t, r, "agent",
		"curl -sS -m 45 "+webPipeGuestURL+"/search?q=site+admission+proof", 90*time.Second)
	if !strings.Contains(out, "results") {
		t.Fatalf("in-guest curl %s/search lacks a results array:\n%s", webPipeGuestURL, truncate(out, 2000))
	}
	t.Logf("sites box: proxy tunnel answered 200, guestfwd 8444 answered a search")
}

// TestWebAddonHermesOnOff boots Hermes with web on and asserts the whole
// single-tool era chain: the config.yaml carries NO owned web backend key
// (the plugin registers no provider, so hermes' built-in web_search /
// web_extract stay dark — a stale row from an older boot would misroute),
// the plugins.enabled allow-list row is there, the two plugin files are in
// ~/.hermes/plugins/asb (the flat-directory shape the real v0.23.5 loader
// accepts), the pipe endpoint is in the agent-owned .env, and an in-guest
// probe imports the plugin, asserts it registers exactly the one `web` tool
// (no provider), and drives a real search through the live pipe. webui.env
// carries NO web keys at all (HermesWebuiEnvText never writes any). Then
// PATCHes web off, restarts, and asserts asb's own row is gone while a user
// plugin row survives untouched — the patch is ownership-precise — and the
// .env line is deleted.
func TestWebAddonHermesOnOff(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Web Addon Hermes", Agent: "hermes",
		NetworkMode: "sites", Domains: []string{"example.com"},
		Addons: webAddonsON(),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("hermes+web create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/health", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("Hermes /health: %v", err)
	}
	r := guestRunner(t, sb)

	cfg := guestExec(t, r, "agent", "cat "+hermesConfigPath)
	// The built-in web tools stay dark: the daemon owns exactly the four
	// web keys (the three backends plus keyless_fallback), and a web-on boot
	// must leave no backend key behind while carrying its own posture rows.
	// The baked config carries terminal.backend: local legitimately, so only
	// the owned spellings are banned here — the web-off phase below bans
	// the broader strings once asb itself is gone.
	for _, banned := range []string{"search_backend", "extract_backend", "backend: asb"} {
		if strings.Contains(cfg, banned) {
			t.Fatalf("config.yaml carries %q after a web-on boot — the built-in web tools must stay dark:\n%s",
				banned, truncate(cfg, 3000))
		}
	}
	for _, want := range []string{"keyless_fallback: false", "allow_tool_override: true"} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("config.yaml lacks %q after a web-on boot:\n%s", want, truncate(cfg, 3000))
		}
	}
	// The gate itself, on the guest: hermes' own check_web_api_key must
	// answer False — that is what keeps the built-in web_search/web_extract
	// off the model's surface (the keyless cloud tier is what used to light
	// them up on a keyless guest).
	agentPython, agentDir, err := guest.ReadHermesBuildInfo(r)
	if err != nil {
		t.Fatalf("read %s for the gate probe: %v", "/etc/hermes/build-info", err)
	}
	gateOut, gateErr := guestExecResultTimeout(r, "agent",
		fmt.Sprintf("PYTHONPATH='%s' '%s' -c \"import tools.web_tools as w; print('GATE', w.check_web_api_key())\"",
			agentDir, agentPython), 2*time.Minute)
	if gateErr != nil || !strings.Contains(gateOut, "GATE False") {
		t.Fatalf("hermes gate probe: err=%v output:\n%s", gateErr, truncate(gateOut, 1500))
	}
	t.Logf("hermes gate probe: %s", strings.TrimSpace(guestFirstLine(gateOut)))
	// plugins.enabled must list asb — pinned to the block, not a bare line
	// match: the row only counts inside plugins: → enabled: → "- asb"
	// (safe_dump's block shape), so a stray "- asb" anywhere else in the
	// file cannot satisfy the pin.
	if !yamlEnabledRow(cfg, "plugins", "asb") {
		t.Fatalf("config.yaml plugins.enabled does not list asb:\n%s", truncate(cfg, 3000))
	}

	// The plugin dir carries exactly the two files the boot writes; the
	// loader imports the flat directory as one module.
	for _, f := range []string{"plugin.yaml", "__init__.py"} {
		if absent := guestExec(t, r, "agent",
			"test -f "+hermesPluginDir+"/"+f+" && echo PRESENT || echo ABSENT"); !strings.Contains(absent, "PRESENT") {
			t.Fatalf("%s/%s missing after a web-on boot: %q", hermesPluginDir, f, absent)
		}
	}

	// The endpoint lives in the agent's own .env (the plugin's pipe_base
	// reads it), pinned to the guestfwd endpoint.
	envLine := guestExec(t, r, "agent", "grep -c '^ASB_WEB_URL="+webPipeGuestURL+"$' "+hermesAgentEnvPath)
	if guestFirstLine(envLine) != "1" {
		t.Fatalf("%s lacks exactly one ASB_WEB_URL=%s line: %q", hermesAgentEnvPath, webPipeGuestURL, envLine)
	}

	assertHermesWebToolProbe(t, r)

	// OFF MEANS OFF for Hermes.
	patchAddonsOffAndRestart(t, sb.ID)
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/health", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("Hermes /health after the web-off restart: %v", err)
	}
	cfg = guestExec(t, r, "agent", "cat "+hermesConfigPath)
	// Ban only web-own strings: the baked config legitimately carries
	// terminal.backend: local, so a bare "backend" would false-alarm.
	// This ban IS the R11 shape of the off-pin: the three asb web keys
	// and the asb plugins.enabled id must be gone (absence asserted, not
	// the list's exact contents — hermes normalizes that list itself).
	//
	// R11 (do not "restore" the pre-migration survival assertion): on the
	// live pinned hermes v0.23.5 the guest's OWN startup config migration
	// rewrites config.yaml (observed: `_config_version: 56` plus the full
	// normalized schema) and prunes keys and plugin ids it does not
	// recognize. A planted non-owned key therefore cannot survive a real
	// bounce+restart no matter what the daemon does — the bar was never
	// satisfiable on a live guest. HermesConfigPatchPy's surgical
	// per-key ownership (its own three web keys, its own plugins row,
	// everything else untouched) stays pinned at the unit level, by the
	// seed fixtures (tests/fixtures/hermes-config-seed keepme/legacy
	// rows). Verify R11 again before ever weakening or re-adding an
	// e2e survival pin.
	for _, banned := range []string{"asb", "search_backend", "extract_backend"} {
		if strings.Contains(cfg, banned) {
			t.Errorf("config.yaml still mentions %q after the web-off boot:\n%s", banned, truncate(cfg, 3000))
		}
	}

	if absent := guestExec(t, r, "agent",
		"test -e "+hermesPluginDir+" && echo PRESENT || echo ABSENT"); !strings.Contains(absent, "ABSENT") {
		t.Errorf("%s still exists after the web-off boot: %q", hermesPluginDir, absent)
	}
	// grep -c exits 1 exactly when the count is zero — the expected
	// outcome here — so this probe must not ride the fatal-on-error
	// helper (that made a correct "gone" read look like an exec error).
	still := guestExecResultQuiet(r, "agent", "grep -c '^ASB_WEB_URL=' "+hermesAgentEnvPath)
	if guestFirstLine(still) != "0" {
		t.Errorf("ASB_WEB_URL line survived the web-off boot in %s: %q", hermesAgentEnvPath, still)
	}

	// HermesWebuiEnvText owns no web keys at all; a regression that moved
	// the endpoint into the unit env would surface here. The file is
	// root-owned 0600, so read it as root. No secret is echoed either way.
	envFile := guestExec(t, r, "root", "cat "+hermesWebuiEnvPath)
	for _, banned := range []string{"asb", "search_backend", "extract_backend"} {
		if strings.Contains(strings.ToLower(envFile), banned) {
			t.Errorf("%s carries a web key %q after the web-off boot", hermesWebuiEnvPath, banned)
		}
	}
	t.Logf("web-off restart: config.yaml web keys popped around the user's keys, plugin dir and .env line are gone, webui.env stayed web-free")
}

// R11 removed the plantUserKeys helper and its survival pin: on the live
// pinned hermes the startup config migration prunes unknown keys and
// plugin ids from config.yaml, so a planted row can never survive a real
// restart (see the R11 comment inside TestWebAddonHermesOnOff for the full
// forensics). Ownership stays unit-pinned by the seed fixtures. (The
// base64-over-Exec idiom a future guest-side script needs lives in
// internal/guest/hermes.go's boot chain — SSHRunner.Exec flattens
// newlines out of every command.)

// hermesWebToolProbe is the in-guest proof of the single-tool era, written
// to the guest base64-over-Exec (the house idiom: the payload never rides an
// echoed, shell-escaped command). It imports the plugin file STANDALONE —
// the single-tool plugin imports nowhere but the standard library, so this
// is exactly what the hermes loader does, minus the loader — registers it
// against a capturing ctx, and asserts: zero web providers (a registered
// provider is what lights hermes' built-ins up — the decoy the era removes),
// exactly one override-registered web_search tool (the built-in name is the
// only direct surface a plugin can claim), and a real search answered
// through the live pipe by that tool's own handler.
const hermesWebToolProbe = `import importlib.util, sys

spec = importlib.util.spec_from_file_location("asb_probe", %s)
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)


class Ctx:
    def __init__(self):
        self.tools = []
        self.providers = 0

    def register_tool(self, name, toolset, schema, handler, override=False, **kw):
        self.tools.append((name, toolset, handler, bool(override)))

    def register_web_search_provider(self, provider):
        self.providers += 1


ctx = Ctx()
mod.register(ctx)
if ctx.providers != 0:
    print("PROBE-FAIL: a web provider was registered — the built-in web tools would light up")
    sys.exit(1)
if len(ctx.tools) != 1 or ctx.tools[0][0] != "web_search" or not ctx.tools[0][3]:
    print("PROBE-FAIL: tools=%%r, want exactly one override-registered web_search tool" %% (ctx.tools,))
    sys.exit(1)
name, toolset, handler, _ = ctx.tools[0]
out = handler({"query": "open home server"})
if not out or out.startswith("web failed:") or out.startswith("ASB_WEB_URL"):
    print("PROBE-FAIL: search through the live pipe failed: %%r" %% (out[:200],))
    sys.exit(1)
print("PROBE-OK tool=%%s toolset=%%s answer=%%d chars: %%s" %% (name, toolset, len(out), out.splitlines()[0]))
`

// assertHermesWebToolProbe runs the plugin probe in the guest and keeps the
// loader's honest complaint channel: if the v0.23.5 plugins loader rejected
// the asb directory, an error naming it lands in the web UI's boot logs.
func assertHermesWebToolProbe(t *testing.T, r guest.Runner) {
	t.Helper()
	probe := fmt.Sprintf(hermesWebToolProbe, "'"+hermesPluginDir+"/__init__.py'")
	b64 := base64.StdEncoding.EncodeToString([]byte(probe))
	cmd := fmt.Sprintf("printf '%%s' '%s' | base64 -d > /tmp/asb-webtool-probe.py && python3 /tmp/asb-webtool-probe.py; rm -f /tmp/asb-webtool-probe.py", b64)
	out, err := guestExecResultTimeout(r, "agent", cmd, 2*time.Minute)
	if err != nil || !strings.Contains(out, "PROBE-OK") {
		t.Fatalf("hermes web-tool probe failed (exec err=%v):\n%s", err, truncate(out, 2000))
	}
	t.Logf("hermes web-tool probe: %s", strings.TrimSpace(guestFirstLine(out)))

	complaint := guestExecResultQuiet(r, "agent",
		"tail -n 300 "+hermesWebuiLogGlob+" 2>/dev/null | grep -i -E '(asb|plugin).*(error|fail|invalid|refus|traceback)|(error|fail|invalid|refus|traceback).*(asb|plugin)' || true")
	if strings.Contains(strings.ToLower(complaint), "asb") {
		t.Errorf("hermes web UI log complains about the asb plugin after a web-on boot:\n%s", truncate(complaint, 1500))
	}
}

// TestWebOffMeansOff is the hardware-level kill-switch proof: a live
// model-only web box PATCHed to web off (the amended web-row rule bounces
// it through the PATCH itself) ends with NO guestfwd segment — an in-guest
// curl to 10.0.2.100:8444 is CONNECTION REFUSED at the slirp layer, not
// answered by a stale pipe — the host-side slot listener is closed, and the
// guest artifacts (helper, opencode.json keys) are gone.
func TestWebOffMeansOff(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Web Off Means Off", Agent: "opencode",
		NetworkMode: "model-only", Addons: webAddonsON(),
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("model-only+web create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info: %v", err)
	}
	r := guestRunner(t, sb)

	// ON first, so the bounce proves a change instead of an absent feature:
	// the guest reaches the pipe through guestfwd...
	out := guestExecTimeout(t, r, "agent",
		"curl -sS -m 45 "+webPipeGuestURL+"/search?q=open+home+server", 90*time.Second)
	if !strings.Contains(out, "results") {
		t.Fatalf("pre-bounce in-guest curl %s/search lacks a results array:\n%s", webPipeGuestURL, truncate(out, 2000))
	}
	// ...and the host listener answers on the slot port.
	if probe, err := pipeGetSearch(sb, "open home server"); err != nil || len(probe.Results) == 0 {
		t.Fatalf("pre-bounce host-side webpipe probe = %+v (err %v), want results", probe, err)
	}

	patchAddonsOffAndRestart(t, sb.ID)
	if err := waitHTTP(fmt.Sprintf("http://127.0.0.1:%d/api/info", sb.Ports.AgentWeb), 60*time.Second); err != nil {
		t.Fatalf("OpenCode /api/info after the web-off restart: %v", err)
	}

	// Hardware-level off: with no 8444 guestfwd segment the in-guest curl
	// is refused by slirp itself. curl signals that as exit 7, and its
	// wording varies by version ("Connection refused", "Couldn't connect
	// to server", "Failed to connect ..."), so the pin is the exit status
	// plus any of the known refusal phrasings — the exec error is the
	// expected outcome here, not an unexpected failure.
	cURL, cErr := guestExecResultTimeout(r, "agent",
		"curl -sS -m 15 "+webPipeGuestURL+"/search?q=off-means-off+probe", 30*time.Second)
	var exitErr *exec.ExitError
	refused := errors.As(cErr, &exitErr) && exitErr.ExitCode() == 7
	if !refused ||
		!(strings.Contains(cURL, "Connection refused") ||
			strings.Contains(cURL, "Couldn't connect to server") ||
			strings.Contains(cURL, "Failed to connect")) {
		t.Fatalf("in-guest curl to %s after the web-off bounce must be refused (curl exit 7 + refusal wording): out=%q err=%v",
			webPipeGuestURL, truncate(cURL, 500), cErr)
	}
	t.Logf("guest curl to the pinned endpoint refused at the guestfwd layer: %q", strings.TrimSpace(cURL))

	// Host-side: the per-slot listener is closed too (the bounce's StopAll
	// ran StopPort before qemu started the new VM).
	if _, err := pipeGetSearch(sb, "off-means-off probe"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "connection refused") {
		t.Fatalf("host-side listener 127.0.0.1:%d after the web-off bounce must refuse: err=%v",
			sb.Ports.WebPipe, err)
	}
	t.Logf("host-side slot listener closed after the web-off bounce")

	// Guest artifacts gone: the helper file and both config keys.
	if absent := guestExec(t, r, "agent",
		"test -e "+webfetchHelperPath+" && echo PRESENT || echo ABSENT"); !strings.Contains(absent, "ABSENT") {
		t.Errorf("%s still exists after the web-off boot: %q", webfetchHelperPath, absent)
	}
	cfg := guestExec(t, r, "agent", "cat "+opencodeConfigPath)
	if strings.Contains(cfg, "websearch") || strings.Contains(cfg, "asb-web") {
		t.Errorf("opencode.json still carries web keys after the web-off boot:\n%s", truncate(cfg, 3000))
	}
	t.Logf("web-off bounce: guestfwd segment, host listener, helper and config keys all gone")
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

// pipeReply is one webpipe answer: the success halves (results / text),
// the body-driven error half, and the raw body for failure reports. The
// pipe answers 200 for both (writeJSON body-driven contract), so routing
// faults come back as non-200 statuses instead.
type pipeReply struct {
	Results []struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Content string `json:"content"`
	} `json:"results"`
	URL   string `json:"url"`
	Text  string `json:"text"`
	Via   string `json:"via"`
	Title string `json:"title"`
	Stale bool   `json:"stale"`
	Error string `json:"error"`
	raw   string
}

// pipeRequest drives one host-side call to the sandbox slot's webpipe
// listener (127.0.0.1:ports.WebPipe).
func pipeRequest(sb liveSandbox, method, path string, body []byte) (pipeReply, error) {
	var reply pipeReply
	if sb.Ports.WebPipe == 0 {
		return reply, fmt.Errorf("sandbox create response carried no webPipe port")
	}
	target := fmt.Sprintf("http://127.0.0.1:%d%s", sb.Ports.WebPipe, path)
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		return reply, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 75 * time.Second}).Do(req)
	if err != nil {
		return reply, fmt.Errorf("%s %s: %w", method, target, err)
	}
	defer resp.Body.Close()
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return reply, fmt.Errorf("%s %s = HTTP %d: %s", method, target, resp.StatusCode, data)
	}
	if rerr != nil {
		return reply, fmt.Errorf("%s %s read: %w", method, target, rerr)
	}
	reply.raw = string(data)
	if err := json.Unmarshal(data, &reply); err != nil {
		return reply, fmt.Errorf("%s %s reply unparseable: %w (%s)", method, target, err, truncate(reply.raw, 300))
	}
	return reply, nil
}

func pipeGetSearch(sb liveSandbox, query string) (pipeReply, error) {
	return pipeRequest(sb, http.MethodGet, "/search?q="+url.QueryEscape(query), nil)
}

func pipePostFetch(sb liveSandbox, url string) (pipeReply, error) {
	body, err := json.Marshal(map[string]string{"url": url})
	if err != nil {
		return pipeReply{}, err
	}
	return pipeRequest(sb, http.MethodPost, "/fetch", body)
}

// randToken is a short random hex marker (live refusals must not hit a URL
// a previous scenario's ledger ever recorded).
func randToken() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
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

// mcpConnectLine finds OpenCode's connect line for our helper. That is the
// shorthand `mcp connected server=asb-web tools=1`, but OpenCode's
// key-value logger interleaves other fields between the tokens
// (timestamp=... level=INFO run=... message="mcp connected" server=asb-web
// tools=1 ...), so a contiguous substring could never match a real log
// line. What IS pinned is the co-occurrence of the three tokens on one
// line, with tools=1 anchored so a future tools=12 can never pass for it
// (the helper answers tools/list statically, so the catalog is the one tool
// even when the pipe is briefly down — the connect line cannot hinge on the
// pipe).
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

// guestExecResultQuiet runs a best-effort guest command and hands back the
// output whether or not the command exited clean (the errors are the
// point in log-tail probes, never a reason to fail the exec itself).
func guestExecResultQuiet(r guest.Runner, user, cmd string) string {
	out, _ := guestExecResult(r, user, cmd)
	return out
}

// yamlEnabledRow reports whether the top-level YAML block named key carries
// an enabled list containing exactly row, in safe_dump's block shape
// (top-level key at column 0, "enabled:" indented, list rows "- <value>"
// under it). Anchoring the row to that block is what keeps a stray "- asb"
// elsewhere in config.yaml from satisfying the plugins.enabled pin.
func yamlEnabledRow(cfg, key, row string) bool {
	// The live transport (SSHRunner.Exec) forces a PTY (-tt), whose line
	// discipline turns every LF into CRLF — normalize first or the block
	// header reads as "plugins:\r" and the block is never entered (found
	// live by webe2e-run4; pinned by TestYamlEnabledRowBlockAnchor). Same
	// house pattern as guestHTTPStatus and guestFirstLine.
	cfg = strings.ReplaceAll(cfg, "\r\n", "\n")
	inBlock, sawEnabled := false, false
	for _, line := range strings.Split(cfg, "\n") {
		if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			inBlock, sawEnabled = line == key+":", false
			continue
		}
		if !inBlock {
			continue
		}
		switch trimmed := strings.TrimSpace(line); {
		case trimmed == "enabled:":
			sawEnabled = true
		case sawEnabled && trimmed == "- "+row:
			return true
		}
	}
	return false
}

// TestYamlEnabledRowBlockAnchor is the pure unit pin for the helper above
// (parser_test.go precedent: pure-helper tests live in the live-gated
// package and ride any live invocation). Three shapes matter: the LF dump,
// the CRLF dump the live transport ACTUALLY feeds (SSHRunner.Exec forces
// -tt, so the remote PTY's ONLCR turns every LF into CRLF — webe2e-run4
// showed the first live pass fail on this alone, reading "plugins:\r" as a
// non-block while its own failure dump carried the asb row), and the stray
// "- asb" outside the plugins block, which must never satisfy the pin.
func TestYamlEnabledRowBlockAnchor(t *testing.T) {
	lf := "Warning: Permanently added ...\n" +
		"_config_version: 56\n" +
		"plugins:\n" +
		"  clone_timeout_seconds: 300\n" +
		"  enabled:\n" +
		"  - asb\n" +
		"model:\n" +
		"  default: stub-model\n" +
		"Connection to 127.0.0.1 closed.\n"
	if !yamlEnabledRow(lf, "plugins", "asb") {
		t.Error("LF-shaped dump: the plugins.enabled asb row was missed")
	}
	if !yamlEnabledRow(strings.ReplaceAll(lf, "\n", "\r\n"), "plugins", "asb") {
		t.Error("CRLF-shaped dump (the live PTY shape): the plugins.enabled asb row was missed")
	}
	stray := "plugins:\n  enabled:\n  - keepme\nplatform_toolsets:\n  cli:\n  - asb\n"
	if yamlEnabledRow(stray, "plugins", "asb") ||
		yamlEnabledRow(strings.ReplaceAll(stray, "\n", "\r\n"), "plugins", "asb") {
		t.Error(`a stray "- asb" OUTSIDE the plugins block satisfied the pin`)
	}
	if yamlEnabledRow(lf, "web", "asb") {
		t.Error(`the pin must key on the named block, not any block's list ("web" block has no asb row)`)
	}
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
