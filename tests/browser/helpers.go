// Package browser is the web panel's end-to-end browser harness (Plan C
// Task 10) — the user's acceptance gate. It is its own Go module
// (asb-tests-browser) so the daemon's module stays stdlib-only: chromedp is
// allowed here and nowhere else, and a nested module is skipped by the root
// `go test ./...` automatically.
//
// The scenarios themselves (the binding names from decision 10) live in
// browser_test.go: (a) TestFirstRunSetup, (b) TestCreateWizardLive,
// (c) TestSandboxPageFlows, (d) TestServerPageFlows. This file holds only
// the harness: the fixture (fresh state dir + stub model endpoint + the real
// agentsandboxd), the Chrome launcher, the text-based DOM selectors, the
// per-step screenshots, and the air-gap / JS-dialog traps.
//
// NEVER boot VMs from a non-VM scenario: (a) and (d) are VM-free by design
// (no golden image seeded, no sandbox created). (b) and (c) boot one 4 GB
// sandbox each and are gated by MemAvailable + ASB_GOLDEN_FROM — see
// browser_test.go's header for the controller contract.
package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"asb-tests-browser/airgap"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	rt "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// --------------------------- environment -------------------------------

const (
	// defaultChromeRel is the cached Playwright Chromium verified launching
	// on this host (decision 10). ASB_BROWSER overrides it.
	defaultChromeRel = ".cache/ms-playwright/chromium-1255/chrome-linux64/chrome"
	// defaultShotsDir: every step's screenshot lands here (evidence for
	// Plan C's acceptance gate; live-matrix row 12 cites the paths).
	defaultShotsDir = "/tmp/opencode/browser-shots"

	stubModelA = "stub-model-a"
	stubModelB = "stub-model-b"

	// vmMemFloorMB: scenario (b) boots one 4 GB sandbox VM. The honest
	// self-gate fails fast (never a soft skip) when the host cannot show
	// this much free memory — the controller must free host memory first.
	vmMemFloorMB = 5500
)

// enabled reports whether the whole suite was asked for. The gate keeps
// `go test ./...` honest on hosts that must not run browsers.
func enabled() bool { return os.Getenv("ASB_BROWSER_E2E") == "1" }

func gate(t *testing.T) {
	t.Helper()
	if !enabled() {
		t.Skip("browser e2e gated: set ASB_BROWSER_E2E=1 (see tests/browser/README.md)")
	}
}

func chromePath() string {
	if p := os.Getenv("ASB_BROWSER"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return defaultChromeRel // stat check in chromeAllocator reports this
	}
	return filepath.Join(home, defaultChromeRel)
}

// repoRoot resolves the appliance repo root from this file
// (<root>/tests/browser/helpers.go), like tests/e2e/harness.go does.
func repoRoot() (string, error) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("cannot locate harness source")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(thisFile))), nil
}

// buildDaemon compiles the real agentsandboxd once. One link-time seam is
// stamped: main.monitorInterval=1h so the browser scenarios' seeded
// monitoring history stays the latest sample while the panel's own 10s poll
// is exercised (main.version is NOT stamped, so the build stays dev — the
// About card pin in scenario (d)). The output goes to a temp dir; the repo
// tree stays clean.
func buildDaemon() (string, error) {
	root, err := repoRoot()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "asb-web-e2e-bin-")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "agentsandboxd")
	cmd := exec.Command("go", "build", "-ldflags", "-X main.monitorInterval=1h", "-o", bin, "./cmd/agentsandboxd")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build agentsandboxd: %w: %s", err, out)
	}
	return bin, nil
}

// shotsDir is the screenshot target (ASB_SHOTS_DIR overrides); the helper
// creates it and never fatals on screenshot failures. Each TESTMAIN run
// writes into its own $ASB_SHOTS_DIR/<runid>/ subdir (UTC stamp), so
// consecutive runs keep distinct evidence instead of interleaving NN
// counters over the same files. ASB_SHOTS_RUNID overrides the run-id part
// (the visual gallery uses it for a deterministic, comparable directory
// per iteration); everything else — base dir, NN sequencing — is unchanged.
var (
	shotsOnce sync.Once
	shotsErr  error
	shotsPath string
	shotSeq   atomic.Uint32
	runID     string // set by TestMain; empty only outside a test run
)

func shotsDir() (string, error) {
	shotsOnce.Do(func() {
		base := os.Getenv("ASB_SHOTS_DIR")
		if base == "" {
			base = defaultShotsDir
		}
		id := runID
		if override := os.Getenv("ASB_SHOTS_RUNID"); override != "" {
			id = override
		}
		if id == "" {
			id = time.Now().UTC().Format("20060102-150405Z")
		}
		shotsPath = filepath.Join(base, id)
		shotsErr = os.MkdirAll(shotsPath, 0755)
	})
	return shotsPath, shotsErr
}

// ------------------------------ stub LLM --------------------------------

// stubLLM is the in-test OpenAI-compatible endpoint. probeModels only ever
// GETs /v1/models, and it ignores whatever the model's answer body looks
// like beyond {"data":[{id}…]} — two canned model names are all the panel's
// probes and the wizard's model select need.
func stubLLMHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{
			{"id": stubModelA, "object": "model"},
			{"id": stubModelB, "object": "model"},
		}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	return mux
}

// ------------------------------ fixture ---------------------------------

// modelCfg, when given, is pre-written into the fixture's config.json
// BEFORE the daemon boots (decision: config.json is pre-written only where
// a scenario needs the endpoint set before the UI touches it — (b)/(d)).
// The port is always the fixture's stub endpoint; host defaults to
// 127.0.0.1.
type modelCfg struct {
	host string
	key  string
}

type fixture struct {
	name      string // scenario label for log lines
	stateDir  string
	panelPort int
	baseURL   string
	stub      *httptest.Server
	stubPort  int
	daemon    *exec.Cmd
	logPath   string
	logFile   *os.File     // parent's copy of the daemon log fd; closed on teardown
	client    *http.Client // jar-backed; carries the Go-side session
	pass      string       // set by bootstrapPassphrase (teardown re-uses it)
}

// startFixture brings up: a fresh state dir on REAL disk (under
// ~/.local/share — /tmp is a small tmpfs here, and (b)/(c) hardlink
// multi-gigabyte qcow2 images into it), the stub LLM, and the daemon as OUR
// child process on a reserved port. Callers own teardown (deferred in each
// VM-free test; TestMain tears down the shared VM fixture).
func startFixture(t *testing.T, name string, cfg *modelCfg) *fixture {
	return startFixtureWithOptions(t, name, cfg, fixtureOptions{})
}

// fixtureOptions lets a test seed stateDir BEFORE the daemon starts — the
// daemon loads sandboxes.json exactly once at startup (sandbox.Open), so a
// registry seeded afterwards would never be seen. The hook runs after
// stateDir/config.json exist and before exec.Command(daemonBinary, ...)
// starts; on error the fixture cleans up and fails loudly (never skips).
type fixtureOptions struct {
	BeforeDaemon func(stateDir string, panelPort int) error
}

// startFixtureWithOptions is startFixture plus the optional pre-daemon seed
// hook. Existing callers use startFixture; the hook exists for the
// Homebase assistant scenario (Task 4.2), which must register sandboxes and
// a fake running VM before the daemon reads the registry.
func startFixtureWithOptions(t *testing.T, name string, cfg *modelCfg, opts fixtureOptions) *fixture {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("home dir: %v", err)
	}
	shareDir := filepath.Join(home, ".local", "share")
	if err := os.MkdirAll(shareDir, 0700); err != nil {
		t.Fatalf("mkdir %s: %v", shareDir, err)
	}
	stateDir, err := os.MkdirTemp(shareDir, "asb-web-e2e-")
	if err != nil {
		t.Fatalf("state dir: %v", err)
	}

	stub := httptest.NewServer(stubLLMHandler())
	stubPort := stub.Listener.Addr().(*net.TCPAddr).Port

	panelPort, err := reservePort()
	if err != nil {
		stub.Close()
		t.Fatalf("panel port: %v", err)
	}

	if cfg != nil {
		// Same JSON shape internal/config writes (snake_case keys); the
		// daemon's Load() fills every other field with its defaults.
		host := cfg.host
		if host == "" {
			host = "127.0.0.1"
		}
		body := map[string]any{
			"panel_port": panelPort,
			"model_host": host,
			"model_port": stubPort,
		}
		if cfg.key != "" {
			body["model_key"] = cfg.key
		}
		raw, _ := json.MarshalIndent(body, "", "  ")
		if err := os.WriteFile(filepath.Join(stateDir, "config.json"), append(raw, '\n'), 0600); err != nil {
			stub.Close()
			t.Fatalf("write config.json: %v", err)
		}
	}

	logPath := filepath.Join(stateDir, "agentsandboxd.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		stub.Close()
		t.Fatalf("log file: %v", err)
	}

	// The pre-daemon seed hook (fixtureOptions.BeforeDaemon): stateDir and
	// config.json exist, the daemon has NOT been exec'd yet. On error, undo
	// everything — including any process the seed started (killProcsMatching
	// is a safety net for a leaked fake VM helper; the seed hook itself is
	// responsible for cleaning up its own children first).
	if opts.BeforeDaemon != nil {
		if err := opts.BeforeDaemon(stateDir, panelPort); err != nil {
			logFile.Close()
			stub.Close()
			killProcsMatching(stateDir)
			_ = os.RemoveAll(stateDir)
			t.Fatalf("seed %s before daemon start: %v", name, err)
		}
	}

	daemon := exec.Command(daemonBinary, "serve", "--state", stateDir, "--panel-port", strconv.Itoa(panelPort))
	daemon.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // own process group: one kill reaps children
	daemon.Stdout, daemon.Stderr = logFile, logFile
	if err := daemon.Start(); err != nil {
		logFile.Close()
		stub.Close()
		t.Fatalf("start agentsandboxd: %v", err)
	}

	f := &fixture{
		name:      name,
		stateDir:  stateDir,
		panelPort: panelPort,
		baseURL:   fmt.Sprintf("http://127.0.0.1:%d", panelPort),
		stub:      stub,
		stubPort:  stubPort,
		daemon:    daemon,
		logPath:   logPath,
		logFile:   logFile,
	}
	jar, _ := cookiejar.New(nil)
	f.client = &http.Client{Jar: jar, Timeout: 30 * time.Second}

	if err := f.waitReady(30 * time.Second); err != nil {
		f.teardown()
		t.Fatalf("agentsandboxd (%s) did not become ready: %v (daemon log: %s)", name, err, logPath)
	}
	t.Logf("%s fixture: panel %s state %s (stub LLM %s, daemon log %s)", name, f.baseURL, stateDir, stub.URL, logPath)
	return f
}

// teardown stops sandboxes (so the daemon's pidfile-tracked helpers die),
// then the daemon's process group, then anything still naming OUR state dir
// (VM helpers boot detached; the match string is this fixture's unique dir,
// so no foreign process can be touched — in particular the golden SOURCE
// dir is never in anyone's cmdline).
func (f *fixture) teardown() {
	if f == nil {
		return
	}
	if f.pass != "" {
		for _, sb := range f.state().Sandboxes {
			if sb.Status == "on" {
				_, _, _ = f.api(http.MethodPost, "/api/sandboxes/"+url.PathEscape(sb.ID)+"/stop", nil)
			}
		}
		time.Sleep(2 * time.Second)
	}
	stopGroup(f.daemon)
	f.daemon = nil
	killProcsMatching(f.stateDir)
	if f.logFile != nil {
		_ = f.logFile.Close()
		f.logFile = nil
	}
	if f.stub != nil {
		f.stub.Close()
		f.stub = nil
	}
	_ = os.RemoveAll(f.stateDir)
}

func (f *fixture) panelHost() string { return fmt.Sprintf("127.0.0.1:%d", f.panelPort) }

func (f *fixture) waitReady(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		resp, err := http.Get(f.baseURL + "/api/health")
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
			last = fmt.Errorf("%s: %s", resp.Status, f.tail())
		} else {
			last = err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return last
}

func (f *fixture) tail() string {
	raw, err := os.ReadFile(f.logPath)
	if err != nil {
		return "(no log)"
	}
	const max = 800
	if len(raw) > max {
		raw = raw[len(raw)-max:]
	}
	return strings.TrimSpace(string(raw))
}

// api drives the daemon with the jar-backed Go client (own session, kept
// separate from the browser's). Mutations carry the CSRF header like every
// browser call does.
func (f *fixture) api(method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, f.baseURL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-Requested-With", "fetch")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, err
}

// bootstrapPassphrase uses the first-run bootstrap route (allowed only
// while no passphrase exists) — the same write the first-run UI makes.
func (f *fixture) bootstrapPassphrase(t *testing.T, passphrase string) {
	t.Helper()
	code, body, err := f.api(http.MethodPost, "/api/server/passphrase", map[string]any{"passphrase": passphrase})
	if err != nil || code != http.StatusOK {
		t.Fatalf("bootstrap passphrase = %d (%v): %s (daemon log tail: %s)", code, err, body, f.tail())
	}
	f.pass = passphrase
}

// clientSignIn signs the GO client in (its own session; the browser keeps
// its own). Used by the state-polling helpers below.
func (f *fixture) clientSignIn(t *testing.T) {
	t.Helper()
	code, body, err := f.api(http.MethodPost, "/api/session", map[string]any{"passphrase": f.pass})
	if err != nil || code != http.StatusOK {
		t.Fatalf("go-side sign-in = %d (%v): %s", code, err, body)
	}
}

// --------------------------- state polling ------------------------------

type sandboxRow struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Agent        string `json:"agent"`
	AgentWebPort int    `json:"agentWebPort"`
}

type jobRow struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	SandboxID string `json:"sandboxId"`
}

type thinState struct {
	Sandboxes []sandboxRow `json:"sandboxes"`
	Jobs      []jobRow     `json:"jobs"`
	Golden    struct {
		Present bool `json:"present"`
	} `json:"golden"`
}

type jobSnapshot struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	SandboxID string   `json:"sandboxId"`
	Status    string   `json:"status"`
	Error     string   `json:"error"`
	Steps     []string `json:"steps"`
	Logs      []string `json:"logs"`
}

func (f *fixture) state() thinState {
	var st thinState
	code, body, err := f.api(http.MethodGet, "/api/state", nil)
	if err == nil && code == http.StatusOK {
		_ = json.Unmarshal(body, &st)
	}
	return st
}

// waitSandboxStatus polls GET /api/state until the named sandbox reaches
// `want` ("on"/"off") with no live job of its own. On timeout it pulls every
// job snapshot it ever saw for that sandbox, so the failure names the
// server's own sentence instead of shrugging.
func (f *fixture) waitSandboxStatus(t *testing.T, name, want string, timeout time.Duration) sandboxRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	seen := map[string]bool{}
	var last string
	for {
		st := f.state()
		var sb *sandboxRow
		for i := range st.Sandboxes {
			if st.Sandboxes[i].Name == name {
				sb = &st.Sandboxes[i]
			}
		}
		busy := false
		if sb != nil {
			for _, j := range st.Jobs {
				if j.SandboxID == sb.ID {
					busy = true
					seen[j.ID] = true
				}
			}
			if sb.Status == want && !busy {
				return *sb
			}
			last = fmt.Sprintf("status=%s busy=%v", sb.Status, busy)
		} else {
			last = "sandbox missing from state"
		}
		if time.Now().After(deadline) {
			var details []string
			for id := range seen {
				code, body, err := f.api(http.MethodGet, "/api/jobs/"+url.PathEscape(id), nil)
				var snap jobSnapshot
				if err == nil && code == http.StatusOK {
					_ = json.Unmarshal(body, &snap)
					details = append(details, fmt.Sprintf("job %s kind=%s status=%s error=%q", snap.ID, snap.Kind, snap.Status, snap.Error))
				}
			}
			b, _ := json.Marshal(st)
			t.Fatalf("sandbox %q never reached %q within %s (%s; last state: %s; jobs: %s; instance logs: %s; daemon log tail: %s)",
				name, want, timeout, last, b, strings.Join(details, "; "), instanceLogTails(f.stateDir), f.tail())
		}
		time.Sleep(2 * time.Second)
	}
}

// instanceLogTails returns the last 30 lines of the newest instance's
// qemu/serial console logs, for failure forensics — an "VM SSH did not come
// up" create job almost always has the guest's own console lines (cloud-init,
// sshd) right next door. internal/vm/qemu.go points the serial console AT
// qemu.log (-serial file:p.QEMULog), so that one file covers both today; the
// glob stays broad for a future split. Newest-mtime files first, max two.
func instanceLogTails(stateDir string) string {
	var files []string
	for _, pat := range []string{"instances/*/qemu*.log", "instances/*/*serial*.log"} {
		m, _ := filepath.Glob(filepath.Join(stateDir, pat))
		files = append(files, m...)
	}
	type entry struct {
		path string
		mod  time.Time
	}
	var es []entry
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f] {
			continue
		}
		seen[f] = true
		if info, err := os.Stat(f); err == nil {
			es = append(es, entry{f, info.ModTime()})
		}
	}
	sort.Slice(es, func(i, j int) bool { return es[i].mod.After(es[j].mod) })
	if len(es) > 2 {
		es = es[:2]
	}
	var out []string
	for _, e := range es {
		raw, err := os.ReadFile(e.path)
		if err != nil {
			out = append(out, filepath.Base(e.path)+": (unreadable: "+err.Error()+")")
			continue
		}
		lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
		if len(lines) > 30 {
			lines = lines[len(lines)-30:]
		}
		out = append(out, filepath.Base(e.path)+"[last 30]: "+strings.TrimSpace(strings.Join(lines, " | ")))
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, " ;; ")
}

// postJobQuiet starts a job verb and waits for its terminal snapshot
// (teardown paths: errors are returned, not fatal).
func (f *fixture) postJobQuiet(path string, body any, timeout time.Duration) error {
	code, raw, err := f.api(http.MethodPost, path, body)
	if err != nil {
		return err
	}
	var env struct {
		Job jobSnapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Job.ID == "" {
		return fmt.Errorf("POST %s = %d: %s", path, code, raw)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		code, raw, err := f.api(http.MethodGet, "/api/jobs/"+url.PathEscape(env.Job.ID), nil)
		var snap jobSnapshot
		if err == nil && code == http.StatusOK && json.Unmarshal(raw, &snap) == nil && snap.Status != "running" {
			if snap.Status == "error" {
				return fmt.Errorf("job %s: %s", snap.ID, snap.Error)
			}
			return nil
		}
		time.Sleep(1 * time.Second)
	}
	return fmt.Errorf("job %s did not finish within %s", env.Job.ID, timeout)
}

// ------------------------- VM self-gates & golden ------------------------

// memAvailableMB reads /proc/meminfo the way the daemon's own budget does.
func memAvailableMB() (int, error) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				break
			}
			kb, err := strconv.Atoi(fields[0])
			if err != nil {
				return 0, fmt.Errorf("parse MemAvailable %q: %w", rest, err)
			}
			return kb / 1024, nil
		}
	}
	return 0, fmt.Errorf("MemAvailable not found in /proc/meminfo")
}

// goldenSSHKeyName mirrors sshKeyName in internal/build/sshkey.go (unexported
// there): cloud-init bakes <stateDir>/agent-sandbox_ed25519.pub into the golden
// image's ssh_authorized_keys (internal/build/cloudinit.go), so the guest only
// ever accepts the BUILD-TIME keypair.
const goldenSSHKeyName = "agent-sandbox_ed25519"

// seedGolden seeds the fixture state dir from a built golden state dir
// (ASB_GOLDEN_FROM; hardlinks with a loud copy fallback — never a silent
// skip). It is seeded into an ALREADY STARTED fixture dir — golden presence is
// re-read per request/verb, not at boot.
//
// Seed completeness audit — what a BOOT (not a build) reads out of a state
// dir that was BUILT elsewhere (checked against internal/orchestrator,
// internal/vm, internal/sandbox/paths.go):
//   - vm-golden-image.qcow2, vm-image.stamp, vm-base-image.qcow2: the golden
//     triple, re-read per verb. Seeded.
//   - agent-sandbox_ed25519 + .pub: the guest transport resolves the SSH
//     private key from the state dir at verb time (api runner / orchestrator
//     instanceRunner -> build.EnsureSSHKey). Without the seeded pair,
//     EnsureSSHKey MINTS a fresh keypair the golden guest has never heard of
//     and every create dies on "VM SSH did not come up." Seeded (0600).
//   - NOT seeded, deliberately:
//   - OVMF_CODE.fd / OVMF_VARS.fd: vm.EnsureUEFICopies re-syncs BOTH the
//     state-dir code copy (UEFICodeCopy) and the per-instance variable store
//     from the SYSTEM firmware paths (or OVMF_*_SOURCE) on every boot, so the
//     build fixture's ~3.5 MB OVMF_CODE.fd is an incidental build artifact,
//     not boot state a foreign fixture needs.
//   - seed.iso / user-data / meta-data: build-time intermediates feeding the
//     ONE build boot; the authorized key is already baked into the guest FS.
//   - .lock (per-state-dir flock coordination), config.json, sandboxes.json,
//     sessions.json, instances/, projects/: runtime state the fixture owns.
//
// The source dir is read (and hardlinked FROM) only: nothing in this
// harness ever writes into ASB_GOLDEN_FROM, and VM scenarios are the only
// ones that run qemu at all.
func seedGolden(t *testing.T, stateDir string) {
	t.Helper()
	src := os.Getenv("ASB_GOLDEN_FROM")
	if src == "" {
		t.Fatalf("no golden image — run with ASB_GOLDEN_FROM pointing at a built state dir")
	}
	for _, name := range []string{"vm-golden-image.qcow2", "vm-image.stamp",
		goldenSSHKeyName, goldenSSHKeyName + ".pub"} {
		if _, err := os.Stat(filepath.Join(src, name)); err != nil {
			t.Fatalf("ASB_GOLDEN_FROM=%s has no %s — build a golden image first (%v)", src, name, err)
		}
	}
	names := []string{"vm-golden-image.qcow2", "vm-image.stamp"}
	if _, err := os.Stat(filepath.Join(src, "vm-base-image.qcow2")); err == nil {
		names = append(names, "vm-base-image.qcow2")
	}
	// Keypair guard: the SEEDED pair must win. Ordering is safe by
	// construction in this harness — seedGolden runs right after
	// startFixture, and `agentsandboxd serve` never calls EnsureSSHKey at
	// startup (only the create-verb runner does), so a fresh fixture has no
	// keypair yet. On a rerun over a reused state dir the fixture's own
	// (guest-untrusted) pair could exist: drop it BEFORE seeding.
	for _, name := range []string{goldenSSHKeyName, goldenSSHKeyName + ".pub"} {
		if err := os.Remove(filepath.Join(stateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("clear fixture's own %s before seeding the golden's: %v", name, err)
		}
	}
	for _, name := range append(names, goldenSSHKeyName, goldenSSHKeyName+".pub") {
		from, to := filepath.Join(src, name), filepath.Join(stateDir, name)
		if err := os.Link(from, to); err == nil {
			continue // hardlink shares the inode, so the key's 0600 comes along
		}
		if err := copyFile(from, to); err != nil { // copyFile writes 0600
			t.Fatalf("seed golden %s from %s: %v", name, src, err)
		}
	}
	t.Logf("golden seeded from %s into %s (image triple + build-time SSH keypair)", src, stateDir)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func stopGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM) // the daemon's own group
	done := make(chan struct{})
	go func() { _, _ = cmd.Process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
}

// killProcsMatching SIGKILLs only processes whose cmdline names OUR fixture
// state dir (qemu/virtiofsd/haproxy helpers outlive the daemon by design).
// The guard below keeps a wrong/empty path from matching the world.
func killProcsMatching(stateDir string) {
	if len(stateDir) < 20 || !strings.Contains(stateDir, "asb-web-e2e-") {
		return
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !strings.Contains(string(raw), stateDir) {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		fmt.Printf("killing leftover fixture process %d: %s\n", pid, strings.ReplaceAll(string(raw), "\x00", " "))
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func reservePort() (int, error) {
	// The sandbox port families and the defaults, kept off-limits.
	reserved := map[int]bool{7678: true, 8080: true}
	for slot := 0; slot < 10; slot++ {
		for _, base := range []int{2222, 11434, 9090, 19090, 5000, 14000} {
			reserved[base+slot*10] = true
		}
	}
	for attempt := 0; attempt < 50; attempt++ {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		if !reserved[port] {
			return port, nil
		}
	}
	return 0, fmt.Errorf("could not reserve a free host port")
}

// ------------------------------- browser --------------------------------

// daemonBinary is compiled once by TestMain (buildDaemon).
var daemonBinary string

func chromeAllocator(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	bin := chromePath()
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("chrome binary %s unreadable: %v (override the path with ASB_BROWSER)", bin, err)
	}
	// The brief's flag set exactly: headless, no-sandbox, disable-gpu,
	// disable-dev-shm-usage. These map onto the same command-line flags.
	return chromedp.NewExecAllocator(context.Background(),
		chromedp.ExecPath(bin),
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
		chromedp.Headless,
		chromedp.NoSandbox,
		chromedp.DisableGPU,
		chromedp.Flag("disable-dev-shm-usage", true),
	)
}

// responseRecord is one captured network.EventResponseReceived: URL, status,
// MIME type, and the response headers exactly as CDP delivered them. Repeated
// headers may arrive as one newline-joined value or an array — headerValues
// normalizes both shapes for the assertions.
type responseRecord struct {
	URL      string
	Status   int64
	MIMEType string
	Headers  network.Headers
}

// wsRecord is one WebSocket the framed page opened: the URL from
// network.EventWebSocketCreated plus the upgrade handshake status from
// network.EventWebSocketHandshakeResponseReceived (0 = no handshake seen
// yet). The OpenCode terminal carry-over pins WS-through-proxy this way:
// created on the agent origin + handshake 101.
type wsRecord struct {
	URL       string
	Created   bool
	Handshake bool
	Status    int64
}

// browserTab wraps one chromedp target with the two traps decision 10 pins:
// the air-gap request audit (every http(s) request must hit the active
// allowed origin(s): the panel's own host:port, plus the agent's exact
// origin only while a scenario opts in via setAgentOrigin) and the
// JS-dialog tripwire (any alert/prompt firing fails the scenario — that is
// the XSS pin's teeth).
type browserTab struct {
	t         *testing.T
	ctx       context.Context
	cancelTab context.CancelFunc
	panelHost string

	mu        sync.Mutex
	offOrigin []string
	dialogs   []string
	requests  []string // every http(s) request URL (audit trail; capped)

	responses  []responseRecord     // every EventResponseReceived (URL/status/MIME/headers; capped)
	wsByID     map[string]*wsRecord // RequestID -> WebSocket record (created + handshake)
	childNames []string             // auto-attached child targets (type/URL/session)

	policy airgap.Policy // active exact-origin policy; strict panel-only until setAgentOrigin
}

// requestCount counts recorded request URLs containing substr ("" counts
// all) — the request-audit side of the pins (the logs Refresh proof).
func (b *browserTab) requestCount(substr string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, u := range b.requests {
		if strings.Contains(u, substr) {
			n++
		}
	}
	return n
}

func openTab(t *testing.T, allocCtx context.Context, panelHost string) *browserTab {
	t.Helper()
	tabCtx, cancelTab := chromedp.NewContext(allocCtx)
	// Strict default: only the panel's own origin is allowed (AgentOrigin
	// empty). Scenarios opt into the agent's exact origin via
	// setAgentOrigin while an assistant route is active; the panelHost
	// format is a bare host:port, so bracketed IPv6 works via the prefix.
	policy, err := airgap.Parse("http://"+panelHost, "")
	if err != nil {
		t.Fatalf("browser harness misconfiguration: panel origin from %q: %v", panelHost, err)
	}
	b := &browserTab{
		t: t, ctx: tabCtx, cancelTab: cancelTab, panelHost: panelHost,
		policy: policy, wsByID: map[string]*wsRecord{},
	}
	chromedp.ListenTarget(tabCtx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			if e.Request == nil {
				return
			}
			u, err := url.Parse(e.Request.URL)
			if err != nil {
				return
			}
			if u.Scheme != "http" && u.Scheme != "https" {
				return // data:/about:/chrome: are not network fetches
			}
			b.mu.Lock()
			if len(b.requests) < 5000 {
				b.requests = append(b.requests, e.Request.URL)
			}
			if !b.policy.Allows(e.Request.URL) {
				b.offOrigin = append(b.offOrigin, e.Request.URL)
			}
			b.mu.Unlock()
		case *network.EventResponseReceived:
			// The response/header capture for the live assistant pins
			// (document 200, asset/API 200, SSE content-type, sanitized
			// CSP/XFO/Set-Cookie shapes). Same-site cross-origin iframe
			// traffic rides this target in this suite's 127.0.0.1 setup
			// (same site => same process; Task 4.2's audit proves frame
			// traffic lands here) — the child-target safety net below and
			// the scenarios' explicit "audit saw the frame" assertions are
			// the guard against a future Chrome moving it elsewhere.
			if e.Response == nil {
				return
			}
			hdrs := make(network.Headers, len(e.Response.Headers))
			for k, v := range e.Response.Headers {
				hdrs[k] = v
			}
			b.mu.Lock()
			if len(b.responses) < 5000 {
				b.responses = append(b.responses, responseRecord{
					URL:      e.Response.URL,
					Status:   e.Response.Status,
					MIMEType: e.Response.MimeType,
					Headers:  hdrs,
				})
			}
			b.mu.Unlock()
		case *network.EventWebSocketCreated:
			b.mu.Lock()
			rec := &wsRecord{URL: e.URL, Created: true}
			b.wsByID[string(e.RequestID)] = rec
			b.mu.Unlock()
		case *network.EventWebSocketHandshakeResponseReceived:
			if e.Response == nil {
				return
			}
			b.mu.Lock()
			if rec := b.wsByID[string(e.RequestID)]; rec != nil {
				rec.Handshake = true
				rec.Status = e.Response.Status
			}
			b.mu.Unlock()
		case *target.EventAttachedToTarget:
			// Auto-attach safety net (Task 4.4): if Chrome ever delivers
			// frame traffic on a child target instead of this page target,
			// the audit records the child's existence here so a scenario's
			// "the audit saw the frame traffic" assertion fails loudly
			// instead of passing on a silently narrower audit.
			if e.TargetInfo != nil {
				b.mu.Lock()
				b.childNames = append(b.childNames, fmt.Sprintf("%s %s (session %s)", e.TargetInfo.Type, e.TargetInfo.URL, e.SessionID))
				b.mu.Unlock()
			}
		case *page.EventJavascriptDialogOpening:
			b.mu.Lock()
			b.dialogs = append(b.dialogs, fmt.Sprintf("%s dialog: %q", e.Type, e.Message))
			b.mu.Unlock()
			go func() { // dismiss so the renderer can finish; the test fails on it anyway
				_ = chromedp.Run(tabCtx, chromedp.ActionFunc(func(ctx context.Context) error {
					return page.HandleJavaScriptDialog(false).Do(ctx)
				}))
			}()
		}
	})
	// A true-desktop default viewport so the evidence shots show the panel at
	// the width the owner reviews it at; the phone scenario overrides this.
	b.setViewport(1280, 800)
	// The Task 4.4 capture contract: same-site-but-cross-origin iframe
	// traffic MAY be delivered on a child target, so auto-attach with
	// flatten must be on. chromedp's attachTarget already enables
	// Target.setAutoAttach(true, flatten) on every new context; this
	// explicit, idempotent call states the requirement in the harness
	// itself (and fails loudly if the session refuses it).
	if err := chromedp.Run(tabCtx, target.SetAutoAttach(true, false).WithFlatten(true)); err != nil {
		t.Fatalf("enable Target.setAutoAttach(flatten) on the tab: %v", err)
	}
	return b
}

// setAgentOrigin opts this tab into the sandbox agent's exact origin — the
// panel's hostname on the given port. This is the ONE intentional
// relaxation of the panel-only air-gap rule (AGENTS.md principle 2/3):
// assistant scenarios (Task 4.2) call it only while the assistant route is
// active and pair it with clearAgentOrigin on leaving. A misconfigured
// origin fails the test loudly here; it can never widen the rule silently.
func (b *browserTab) setAgentOrigin(port int) {
	b.t.Helper()
	host, _, err := net.SplitHostPort(b.panelHost)
	if err != nil {
		b.t.Fatalf("agent origin: cannot split panelHost %q: %v", b.panelHost, err)
	}
	agentOrigin := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	policy, err := airgap.Parse("http://"+b.panelHost, agentOrigin)
	if err != nil {
		b.t.Fatalf("air-gap misconfiguration (agent origin %s): %v", agentOrigin, err)
	}
	b.mu.Lock()
	b.policy = policy
	b.mu.Unlock()
}

// clearAgentOrigin restores the strict panel-only policy (the default
// openTab installed). Idempotent; no error is expected because openTab
// validated the panel origin.
func (b *browserTab) clearAgentOrigin() {
	b.t.Helper()
	policy, err := airgap.Parse("http://"+b.panelHost, "")
	if err != nil {
		b.t.Fatalf("air-gap misconfiguration (panel origin %q): %v", b.panelHost, err)
	}
	b.mu.Lock()
	b.policy = policy
	b.mu.Unlock()
}

// requestURLs returns a copy of the recorded request URLs — the audit
// accessor for exact-origin assertions (requestCount is unchanged).
func (b *browserTab) requestURLs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.requests...)
}

// --------------------- response / header capture ---------------------------

// responseFor returns every recorded response whose URL starts with
// originPrefix and whose URL path starts with pathPrefix (either prefix may
// be empty to mean "any"). The records are copies; the capture keeps running.
func (b *browserTab) responseFor(originPrefix, pathPrefix string) []responseRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []responseRecord
	for _, r := range b.responses {
		if originPrefix != "" && !strings.HasPrefix(r.URL, originPrefix) {
			continue
		}
		if pathPrefix != "" {
			u, err := url.Parse(r.URL)
			if err != nil || !strings.HasPrefix(u.Path, pathPrefix) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// waitForResponse polls the recorded responses until pred matches one, up to
// timeout. It returns the match and true; on deadline it returns the zero
// record and false (the caller shapes the failure).
func (b *browserTab) waitForResponse(pred func(responseRecord) bool, timeout time.Duration) (responseRecord, bool) {
	deadline := time.Now().Add(timeout)
	for {
		b.mu.Lock()
		for _, r := range b.responses {
			if pred(r) {
				b.mu.Unlock()
				return r, true
			}
		}
		b.mu.Unlock()
		if time.Now().After(deadline) {
			return responseRecord{}, false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// headerValues returns every value of one response header, case-insensitively.
// CDP delivers repeated headers either as one newline-joined value (the shape
// the spike wire captures showed for multiple CSP policies) or as an array;
// both shapes are normalized here so an assertion never silently sees only
// the first policy.
func headerValues(r responseRecord, name string) []string {
	var out []string
	for k, v := range r.Headers {
		if !strings.EqualFold(k, name) {
			continue
		}
		switch tv := v.(type) {
		case string:
			for _, line := range strings.Split(tv, "\n") {
				if line != "" {
					out = append(out, line)
				}
			}
		case []any:
			for _, item := range tv {
				out = append(out, fmt.Sprint(item))
			}
		default:
			if v != nil {
				out = append(out, fmt.Sprint(v))
			}
		}
	}
	return out
}

// responseAudit renders the recorded responses for a failure message: every
// agent-origin response (status + MIME + the security headers that matter),
// so a timeout failure names what the proxy actually answered.
func (b *browserTab) responseAudit(originPrefix string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var lines []string
	for _, r := range b.responses {
		if originPrefix != "" && !strings.HasPrefix(r.URL, originPrefix) {
			continue
		}
		line := fmt.Sprintf("%d %s %s", r.Status, r.MIMEType, r.URL)
		if len(lines) < 200 {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "(no responses recorded)"
	}
	return strings.Join(lines, "\n  ")
}

// --------------------------- WebSocket capture ------------------------------

// webSocketRecords returns copies of every WebSocket record (URL, created,
// handshake status) keyed by nothing — order is creation order per request.
func (b *browserTab) webSocketRecords() []wsRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]wsRecord, 0, len(b.wsByID))
	for _, rec := range b.wsByID {
		out = append(out, *rec)
	}
	return out
}

// waitForWebSocket polls until a recorded WebSocket matches pred (e.g. an
// agent-origin URL with a 101 handshake), up to timeout.
func (b *browserTab) waitForWebSocket(pred func(wsRecord) bool, timeout time.Duration) (wsRecord, bool) {
	deadline := time.Now().Add(timeout)
	for {
		for _, rec := range b.webSocketRecords() {
			if pred(rec) {
				return rec, true
			}
		}
		if time.Now().After(deadline) {
			return wsRecord{}, false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// --------------------------- in-frame evaluation ----------------------------

// findFrameWithURLPrefix walks a frame tree and returns the first frame whose
// document URL starts with prefix.
func findFrameWithURLPrefix(tree *page.FrameTree, prefix string) (cdp.FrameID, bool) {
	if tree == nil || tree.Frame == nil {
		return "", false
	}
	if strings.HasPrefix(tree.Frame.URL, prefix) {
		return tree.Frame.ID, true
	}
	for _, child := range tree.ChildFrames {
		if id, ok := findFrameWithURLPrefix(child, prefix); ok {
			return id, true
		}
	}
	return "", false
}

// inFrame evaluates expr inside the child frame whose document URL starts
// with frameURLPrefix, in an ISOLATED world ("homebase-e2e"): the frame is
// found via page.GetFrameTree, the world via page.CreateIsolatedWorld, and
// the expression via runtime.Evaluate with that context ID (awaits promises,
// return-by-value). The isolated world is a test-only CDP capability: it has
// DOM and network access to the real framed page but never touches production
// code paths (the panel never uses CDP). Main-world globals set by the page's
// own scripts are NOT visible here — DOM and same-origin fetch are.
func (b *browserTab) inFrame(frameURLPrefix, expr string) (any, error) {
	b.t.Helper()
	var frameID cdp.FrameID
	err := chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		tree, err := page.GetFrameTree().Do(ctx)
		if err != nil {
			return fmt.Errorf("get frame tree: %w", err)
		}
		id, ok := findFrameWithURLPrefix(tree, frameURLPrefix)
		if !ok {
			return fmt.Errorf("no frame whose URL starts with %q in the frame tree", frameURLPrefix)
		}
		frameID = id
		return nil
	}))
	if err != nil {
		return nil, err
	}
	var ctxID rt.ExecutionContextID
	err = chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		id, err := page.CreateIsolatedWorld(frameID).WithWorldName("homebase-e2e").Do(ctx)
		if err != nil {
			return fmt.Errorf("create isolated world: %w", err)
		}
		ctxID = id
		return nil
	}))
	if err != nil {
		return nil, err
	}
	var out any
	err = chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		res, exc, err := rt.Evaluate(expr).
			WithContextID(ctxID).
			WithAwaitPromise(true).
			WithReturnByValue(true).
			Do(ctx)
		if err != nil {
			return fmt.Errorf("in-frame evaluate: %w", err)
		}
		if exc != nil {
			detail := exc.Text
			if exc.Exception != nil && exc.Exception.Description != "" {
				detail += ": " + exc.Exception.Description
			}
			return fmt.Errorf("in-frame exception: %s", detail)
		}
		if res == nil || len(res.Value) == 0 {
			return nil // undefined / no value
		}
		if err := json.Unmarshal(res.Value, &out); err != nil {
			out = string(res.Value)
		}
		return nil
	}))
	if err != nil {
		return nil, err
	}
	return out, nil
}

// waitInFrame polls an in-frame expression until it yields the boolean true
// (strictly: the expression must return true when ready — named not-ready
// strings like 'NOROOT'/'STATUS:403' keep polling and surface in the
// failure); frame-not-found counts as not-ready (the frame may still be
// navigating), not as an error. The deadline failure carries an evidence
// screenshot and the last value/error.
func (b *browserTab) waitInFrame(frameURLPrefix, expr, what string, timeout time.Duration) any {
	b.t.Helper()
	deadline := time.Now().Add(timeout)
	var last any
	var lastErr error
	for {
		v, err := b.inFrame(frameURLPrefix, expr)
		if err == nil {
			last = v
			if v == true {
				return v
			}
			lastErr = nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			b.shot("FAILED-inframe-" + snippet(what, 30))
			if lastErr != nil {
				b.t.Fatalf("in-frame wait for %s did not succeed within %s (last error: %v)", what, timeout, lastErr)
			}
			b.t.Fatalf("in-frame wait for %s did not become true within %s (last value: %v)", what, timeout, last)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// --------------------- credential-prompt assertions -------------------------

// ensureNoBrowserCredentialsPrompt pins the credential-free browser contract
// for a framed agent (Task 4.4): called while the assistant route is framed
// (the active policy must carry the agent origin), it fails the scenario on
// any of
//
//   - an agent-origin response with status 401 (the proxy must never forward
//     an auth challenge),
//   - a www-authenticate header on any agent-origin response (same reason),
//   - a set-cookie header on any agent-origin response (the proxy strips
//     every upstream cookie),
//   - a browser navigation to a login path on the agent origin (/login… or
//     /api/auth/login — the proxy's session keeps the frame off the login
//     form; only the upstream document itself is a legitimate navigation),
//   - any of bannedCookies substrings present in the PANEL's document.cookie
//     (the browser must hold no agent session cookie).
func (b *browserTab) ensureNoBrowserCredentialsPrompt(bannedCookies ...string) {
	b.t.Helper()
	b.mu.Lock()
	agentOrigin := b.policy.AgentOrigin
	responses := append([]responseRecord(nil), b.responses...)
	requests := append([]string(nil), b.requests...)
	b.mu.Unlock()
	if agentOrigin == "" {
		b.shot("FAILED-credentials-prompt")
		b.t.Fatalf("ensureNoBrowserCredentialsPrompt: no agent origin is set — call it while the assistant route is framed (setAgentOrigin)")
	}
	var problems []string
	for _, r := range responses {
		if !strings.HasPrefix(r.URL, agentOrigin) {
			continue
		}
		if r.Status == http.StatusUnauthorized {
			problems = append(problems, fmt.Sprintf("agent-origin response 401: %s", r.URL))
		}
		for _, v := range headerValues(r, "www-authenticate") {
			problems = append(problems, fmt.Sprintf("agent-origin response carries www-authenticate %q: %s", v, r.URL))
		}
		for _, v := range headerValues(r, "set-cookie") {
			problems = append(problems, fmt.Sprintf("agent-origin response carries set-cookie %q: %s", v, r.URL))
		}
	}
	for _, u := range requests {
		if !strings.HasPrefix(u, agentOrigin) {
			continue
		}
		parsed, err := url.Parse(u)
		if err != nil {
			continue
		}
		p := parsed.Path
		if p == "/login" || strings.HasPrefix(p, "/login/") || p == "/api/auth/login" {
			problems = append(problems, fmt.Sprintf("browser navigation to a login path: %s", u))
		}
	}
	docCookie := b.jsStr(`document.cookie`)
	for _, banned := range bannedCookies {
		if banned != "" && strings.Contains(docCookie, banned) {
			problems = append(problems, fmt.Sprintf("panel document.cookie exposes %q", banned))
		}
	}
	if len(problems) > 0 {
		b.shot("FAILED-credentials-prompt")
		b.t.Fatalf("browser credential contract violated:\n  %s", strings.Join(problems, "\n  "))
	}
}

// jsHelpers is the text-based selector library. The panel deliberately owns
// NO test-only attributes: every lookup is by the visible label/copy strings
// the mockup digest pins, which is what the user sees and what the UI
// contract promises. (Decision recorded in the task report: no data-testid
// attributes added to production code.) It is re-injected with every
// evaluation, so page reloads cannot lose it.
const jsHelpers = `
function norm(s){return (s==null?'':String(s)).replace(/\s+/g,' ').trim();}
function all(sel){return Array.from(document.querySelectorAll(sel));}
function matchEl(list,label,contains){return list.find(function(x){var t=norm(x.textContent);return contains?t.includes(label):t===label;});}
function doClick(sel,label,contains){var el=matchEl(all(sel),label,contains);if(!el)return 'NOTFOUND:'+sel+':'+label;el.click();return 'OK';}
function cardByTitle(title){return all('section.card').find(function(c){var t=c.querySelector('.card-title');return t&&norm(t.textContent)===title;});}
function cardClick(title,label,contains){var c=cardByTitle(title);if(!c)return 'NOCARD:'+title;var el=matchEl(Array.from(c.querySelectorAll('button,a')),label,contains);if(!el)return 'NOBTN:'+title+':'+label;if(el.disabled)return 'DISABLED:'+title+':'+label+' (button exists but is disabled — the view is not ready; wait for a detail-rendered marker before clicking)';el.click();return 'OK';}
function cardText(title){var c=cardByTitle(title);return c?norm(c.innerText):null;}
function modalDo(label){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var el=matchEl(Array.from(m.querySelectorAll('button')),label,false);if(!el)return 'NOMODALBTN:'+label;el.click();return 'OK';}
function modalText(){var m=document.querySelector('.modal');return m?norm(m.innerText):'';}
function modalClass(){var m=document.querySelector('.modal');return m?String(m.className):'';}
function fieldNode(label){return all('label.field').find(function(x){var s=x.querySelector('.field-label');return s&&norm(s.textContent)===label;});}
function setField(label,value){var l=fieldNode(label);if(!l)return 'NOFIELD:'+label;var inp=l.querySelector('input,select,textarea');if(!inp)return 'NOINPUT:'+label;inp.value=String(value);inp.dispatchEvent(new Event('input',{bubbles:true}));inp.dispatchEvent(new Event('change',{bubbles:true}));return 'OK';}
function fieldValue(label){var l=fieldNode(label);if(!l)return null;var inp=l.querySelector('input,select,textarea');return inp?String(inp.value):null;}
function fieldOptionLabels(label){var l=fieldNode(label);if(!l)return null;var sel=l.querySelector('select');return sel?Array.from(sel.options).map(function(o){return o.label;}):null;}
function pickTile(title){var t=all('label.wiz-tile').find(function(x){var b=x.querySelector('.tile-title');return b&&norm(b.textContent)===title;});if(!t)return 'NOTILE:'+title;t.click();return 'OK';}
function selectedTile(){var t=document.querySelector('label.wiz-tile.is-selected .tile-title');return t?norm(t.textContent):'';}
function jsClick(sel){var el=document.querySelector(sel);if(!el)return 'NOEL:'+sel;el.click();return 'OK';}
function attr(sel,name){var el=document.querySelector(sel);return el?String(el.getAttribute(name)):'NOATTR:'+sel;}
`

// js evaluates expr (with the helpers in scope) and returns the by-value
// result. Fatal on any error, with an evidence screenshot.
func (b *browserTab) js(expr string) any {
	b.t.Helper()
	out, err := b.jsErr(expr)
	if err != nil {
		b.shot("FAILED-js")
		b.t.Fatalf("js eval failed (%s): %v", snippet(expr, 120), err)
	}
	return out
}

func (b *browserTab) jsErr(expr string) (any, error) {
	var out any
	full := "(function(){" + jsHelpers + "return (" + expr + ");})()"
	return out, chromedp.Run(b.ctx, chromedp.Evaluate(full, &out))
}

// jsAsync awaits a promise-returning expression (the in-page auth pin).
func (b *browserTab) jsAsync(expr string) any {
	b.t.Helper()
	var out any
	full := "(function(){" + jsHelpers + "return (" + expr + ");})()"
	err := chromedp.Run(b.ctx, chromedp.Evaluate(full, &out, func(p *rt.EvaluateParams) *rt.EvaluateParams {
		return p.WithAwaitPromise(true)
	}))
	if err != nil {
		b.shot("FAILED-js-async")
		b.t.Fatalf("js async eval failed (%s): %v", snippet(expr, 120), err)
	}
	return out
}

func (b *browserTab) jsStr(expr string) string {
	b.t.Helper()
	v := b.js(expr)
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

// call runs a helper that returns 'OK' and fails on the helper's honest
// NOTFOUND-style status.
func (b *browserTab) call(expr, slug string) {
	b.t.Helper()
	res := b.jsStr(expr)
	if res != "OK" {
		b.shot("FAILED-" + slug)
		b.t.Fatalf("page action failed: %s (expression: %s)", res, snippet(expr, 140))
	}
}

func q(s string) string { return strconv.Quote(s) }

func (b *browserTab) navigate(url string) {
	b.t.Helper()
	if err := chromedp.Run(b.ctx, chromedp.Navigate(url)); err != nil {
		b.t.Fatalf("navigate %s: %v", url, err)
	}
}

func (b *browserTab) reload() {
	b.t.Helper()
	if err := chromedp.Run(b.ctx, chromedp.Reload()); err != nil {
		b.t.Fatalf("reload: %v", err)
	}
}

// setViewport emulates a device viewport (phone widths included) so a
// scenario can pin the responsive layout (Task 8).
func (b *browserTab) setViewport(w, h int) {
	b.t.Helper()
	if err := chromedp.Run(b.ctx, chromedp.EmulateViewport(int64(w), int64(h))); err != nil {
		b.t.Fatalf("set viewport %dx%d: %v", w, h, err)
	}
}

// pressKey dispatches a REAL CDP keyboard event — a kb-encoded special
// key (kb.ArrowDown, kb.Enter, kb.Escape, …; the literal control strings,
// NOT the words) or a plain character — through Chrome's real input
// pipeline (never a synthetic JS KeyboardEvent), with optional modifiers
// named "ctrl", "meta", "shift", "alt".
//
// pressKey sends the keyDown/keyUp pair ONLY — it never inserts text;
// typeText is the text-typing path. Two reasons the char event stays out:
//
//   - Production listens on keydown only (the palette's arrows/Enter, the
//     global Ctrl/⌘+K, the drawer/overlay Escape); a keyUp-only pair is
//     exactly what a real browser delivers to the app for a shortcut.
//   - A char event dispatched AFTER the key event can activate whatever
//     gained focus mid-sequence: the palette's Enter closes the dialog and
//     focuses #command-trigger, and chromedp's Enter char ("\r") would
//     then synthesize a button click that REOPENS the palette — a harness
//     artifact a real browser never produces (a default-prevented keydown
//     suppresses the keypress/char event).
//
// Modified chords (Ctrl/⌘+K) ride the same path with the modifier bit set
// on keyDown/keyUp, so the chord provably types no stray character.
func (b *browserTab) pressKey(key string, mods ...string) {
	b.t.Helper()
	var modifiers input.Modifier
	for _, m := range mods {
		switch strings.ToLower(m) {
		case "ctrl", "control":
			modifiers |= input.ModifierCtrl
		case "meta", "cmd", "command":
			modifiers |= input.ModifierMeta
		case "shift":
			modifiers |= input.ModifierShift
		case "alt":
			modifiers |= input.ModifierAlt
		default:
			b.t.Fatalf("pressKey: unknown modifier %q (want ctrl/meta/shift/alt)", m)
		}
	}
	var actions []chromedp.Action
	for _, r := range key {
		for _, k := range kb.Encode(r) {
			if k.Type == input.KeyChar {
				continue // pressKey never inserts text (see the doc above)
			}
			k.Modifiers |= modifiers
			actions = append(actions, chromedp.ActionFunc(func(ctx context.Context) error {
				return k.Do(ctx)
			}))
		}
	}
	if len(actions) == 0 {
		b.t.Fatalf("pressKey(%q): no key events to dispatch", key)
	}
	if err := chromedp.Run(b.ctx, actions...); err != nil {
		b.shot("FAILED-presskey")
		b.t.Fatalf("pressKey(%q, %v): %v", key, mods, err)
	}
}

// typeText types text into the element that CURRENTLY holds focus, through
// real CDP key events (keyDown/char/keyUp per character — chromedp's
// canonical text encoding). The palette scenario relies on openPalette
// having focused the search input; callers pin that focus before typing
// (a bare key sequence goes to whatever holds focus).
func (b *browserTab) typeText(text string) {
	b.t.Helper()
	if err := chromedp.Run(b.ctx, chromedp.KeyEvent(text)); err != nil {
		b.shot("FAILED-typetext")
		b.t.Fatalf("typeText(%q): %v", text, err)
	}
}

// parkPointer moves the real pointer to a neutral corner of the viewport so
// the next shot is rest state (a hover left parked leaks :hover into later
// evidence frames).
func (b *browserTab) parkPointer() {
	b.t.Helper()
	if err := chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return input.DispatchMouseEvent(input.MouseMoved, 2, 2).Do(ctx)
	})); err != nil {
		b.shot("FAILED-parkpointer")
		b.t.Fatalf("parkPointer: %v", err)
	}
}

// hoverSelector moves the REAL pointer (CDP mouseMoved) to the centre of the
// first element matching sel, so :hover is genuine Chrome state (never a JS
// synthesis). Callers parkPointer() afterwards when rest state is needed.
func (b *browserTab) hoverSelector(sel, slug string) {
	b.t.Helper()
	posExpr := fmt.Sprintf(`(function(){var el=document.querySelector(%s);if(!el)return 'NOEL';var r=el.getBoundingClientRect();if(r.width===0||r.height===0)return 'NORECT';return Math.round(r.left+r.width/2)+','+Math.round(r.top+r.height/2);})()`, q(sel))
	pos := b.jsStr(posExpr)
	var x, y float64
	if _, err := fmt.Sscanf(pos, "%f,%f", &x, &y); err != nil {
		b.shot("FAILED-" + slug)
		b.t.Fatalf("hover target %q not located: %s", sel, pos)
	}
	if err := chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return input.DispatchMouseEvent(input.MouseMoved, x, y).Do(ctx)
	})); err != nil {
		b.shot("FAILED-" + slug)
		b.t.Fatalf("hover %q: mouseMoved: %v", sel, err)
	}
}

// parkPointerAway moves the real pointer to the top-right corner of the
// viewport — safely outside the fixed LEFT sidebar so a hover-expanded
// assistant rail folds back to its rest state.
func (b *browserTab) parkPointerAway() {
	b.t.Helper()
	pos := b.jsStr(`String(window.innerWidth-5)+','+String(5)`)
	var x, y float64
	if _, err := fmt.Sscanf(pos, "%f,%f", &x, &y); err != nil {
		b.t.Fatalf("parkPointerAway: bad position %q", pos)
	}
	if err := chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return input.DispatchMouseEvent(input.MouseMoved, x, y).Do(ctx)
	})); err != nil {
		b.shot("FAILED-parkpointeraway")
		b.t.Fatalf("parkPointerAway: %v", err)
	}
}

// hoverModalButton moves the REAL pointer onto the open modal's button with
// the given label — a CDP mouseMoved at the element's centre, so :hover is
// genuine Chrome state, never a JS synthesis — and VERIFIES the hover landed
// when expectToken names a CSS custom property: it reads the button's
// computed background back and compares it with that token's resolved value
// (a dead hover would otherwise shoot a rest-state frame and call it
// evidence). The pointer stays on the element afterwards; callers park it
// away when the next shot must be rest state.
func (b *browserTab) hoverModalButton(label, expectToken, slug string) {
	b.t.Helper()
	posExpr := fmt.Sprintf(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL';var el=matchEl(Array.from(m.querySelectorAll('button')), %s, false);if(!el)return 'NOBTN:'+%s;var r=el.getBoundingClientRect();if(r.width===0||r.height===0)return 'NORECT';return Math.round(r.left+r.width/2)+','+Math.round(r.top+r.height/2);})()`, q(label), q(label))
	pos := b.jsStr(posExpr)
	var x, y float64
	if _, err := fmt.Sscanf(pos, "%f,%f", &x, &y); err != nil {
		b.shot("FAILED-" + slug)
		b.t.Fatalf("hover target %q not located: %s", label, pos)
	}
	if err := chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return input.DispatchMouseEvent(input.MouseMoved, x, y).Do(ctx)
	})); err != nil {
		b.shot("FAILED-" + slug)
		b.t.Fatalf("hover %q: mouseMoved: %v", label, err)
	}
	if expectToken == "" {
		return
	}
	// Readback (POLLED): the renderer processes input events asynchronously,
	// and the hover background transitions over var(--dur) — a mid-transition
	// frame reads the interpolated color, never the target. Poll until the
	// computed background EQUALS the resolved token; a hover that never lands
	// fails instead of shooting a rest-state frame.
	readExpr := fmt.Sprintf(`(function(){var m=document.querySelector('.modal');if(!m)return 'NOMODAL|?|false';var el=matchEl(Array.from(m.querySelectorAll('button')), %s, false);if(!el)return 'NOBTN|?|false';var tok=String(getComputedStyle(document.documentElement).getPropertyValue(%s)).trim();var got=getComputedStyle(el).backgroundColor;if(tok.charAt(0)!=='#')return got+'|'+tok+'|'+String(got===tok);var h=tok.slice(1);if(h.length===3)h=h[0]+h[0]+h[1]+h[1]+h[2]+h[2];var want='rgb('+parseInt(h.slice(0,2),16)+', '+parseInt(h.slice(2,4),16)+', '+parseInt(h.slice(4,6),16)+')';return got+'|'+want+'|'+String(got===want);})()`, q(label), q(expectToken))
	deadline := time.Now().Add(3 * time.Second)
	for {
		res := b.jsStr(readExpr)
		parts := strings.Split(res, "|")
		if len(parts) == 3 && parts[2] == "true" {
			return
		}
		if time.Now().After(deadline) {
			got, want := res, "?"
			if len(parts) >= 2 {
				got, want = parts[0], parts[1]
			}
			b.shot("FAILED-" + slug)
			b.t.Fatalf("hover %q did not land: computed background %q, %s resolves to %q — the shot would document the rest state", label, got, expectToken, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (b *browserTab) clickText(sel, label, slug string) {
	b.call(fmt.Sprintf("doClick(%s,%s,false)", q(sel), q(label)), slug)
}

func (b *browserTab) clickTextLike(sel, needle, slug string) {
	b.call(fmt.Sprintf("doClick(%s,%s,true)", q(sel), q(needle)), slug)
}

// cardAction clicks a card's action verb, POLLING while the matched button
// EXISTS but is disabled: a detail DTO still in flight renders the view with
// every verb gated (busy || !ready), and text "ready markers" proved to be
// lies — run 10 died on cardClick's DISABLED report even though
// "Docker: off" had been satisfied, because the Add-ons card renders that
// default from a THIN state ((st.addons||{}).docker||{}, sandbox.js).
// The JS status contract is unchanged: NOCARD:/NOBTN: return PROMPTLY
// (structural absence is a test bug, not a race to poll); at the deadline
// the DISABLED:<card>:<label> report with its explanatory suffix is the
// failure. Bounded at 10 s per click.
const cardReadyTimeout = 10 * time.Second

func (b *browserTab) cardAction(cardTitle, label, slug string) {
	b.t.Helper()
	expr := fmt.Sprintf("cardClick(%s,%s,false)", q(cardTitle), q(label))
	deadline := time.Now().Add(cardReadyTimeout)
	var res string
	for {
		res = b.jsStr(expr)
		if res == "OK" || !strings.HasPrefix(res, "DISABLED:") || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if res != "OK" {
		b.shot("FAILED-" + slug)
		b.t.Fatalf("page action failed: %s (expression: %s)", res, snippet(expr, 140))
	}
}

func (b *browserTab) modalClick(label, slug string) {
	b.call(fmt.Sprintf("modalDo(%s)", q(label)), slug)
}

func (b *browserTab) setField(label, value string) {
	b.call(fmt.Sprintf("setField(%s,%s)", q(label), q(value)), "field-"+snippet(label, 20))
}

func (b *browserTab) pickTile(title string) {
	b.call(fmt.Sprintf("pickTile(%s)", q(title)), "tile-"+snippet(title, 20))
}

func (b *browserTab) bodyText() (string, error) {
	var out string
	err := chromedp.Run(b.ctx, chromedp.Evaluate("document.body ? document.body.innerText : ''", &out))
	return out, err
}

func (b *browserTab) wantText(needle, slug string) string {
	return b.wantTextTimeout(needle, slug, 20*time.Second)
}

// wantTextTimeout waits for VISIBLE text (innerText skips hidden lines, so
// an error line only satisfies once the UI reveals it). It returns the page
// text at success and fails (with a screenshot) at the deadline.
func (b *browserTab) wantTextTimeout(needle, slug string, timeout time.Duration) string {
	b.t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for {
		txt, err := b.bodyText()
		if err == nil {
			last = txt
			if strings.Contains(txt, needle) {
				return txt
			}
		}
		if time.Now().After(deadline) {
			b.shot("FAILED-" + slug)
			b.t.Fatalf("text %q did not become visible within %s; page text:\n%s", needle, timeout, last)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// wantAbsent waits until `needle` is gone from the visible text.
func (b *browserTab) wantAbsent(needle, slug string, timeout time.Duration) {
	b.t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for {
		txt, err := b.bodyText()
		if err == nil {
			last = txt
			if !strings.Contains(txt, needle) {
				return
			}
		}
		if time.Now().After(deadline) {
			b.shot("FAILED-" + slug)
			b.t.Fatalf("text %q still visible after %s; page text:\n%s", needle, timeout, last)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// settle waits for in-flight animations (the overlay's entrance rise/fade, a
// job chip's transitions) to finish before an evidence shot, so a screenshot
// never catches a panel mid-fade and reads as a rendering bug. It polls
// document.getAnimations() for any still-running animation and gives up after
// cap, so a perpetually-running animation can never hang a scenario. Under
// prefers-reduced-motion there are no animations and this returns at once.
func (b *browserTab) settle(cap time.Duration) {
	b.t.Helper()
	deadline := time.Now().Add(cap)
	for {
		n := b.jsStr(`(function(){try{return String(document.getAnimations().filter(function(a){return a.playState==='running';}).length);}catch(e){return '0';}})()`)
		if n == "0" || time.Now().After(deadline) {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
}

// shot captures the viewport as NN-<slug>.png. It NEVER fatals: evidence
// gathering must not change the verdict of the step it documents.
func (b *browserTab) shot(slug string) string {
	dir, err := shotsDir()
	if err != nil {
		b.t.Logf("screenshot %s skipped: %v", slug, err)
		return ""
	}
	var buf []byte
	if err := chromedp.Run(b.ctx, chromedp.CaptureScreenshot(&buf)); err != nil {
		b.t.Logf("screenshot %s failed: %v", slug, err)
		return ""
	}
	n := shotSeq.Add(1)
	path := filepath.Join(dir, fmt.Sprintf("%02d-%s.png", n, slug))
	if err := os.WriteFile(path, buf, 0644); err != nil {
		b.t.Logf("screenshot %s write failed: %v", slug, err)
		return ""
	}
	b.t.Logf("screenshot: %s", path)
	return path
}

// setUploadFiles drives the hidden <input type=file> through CDP — exactly
// the path the operator's picker takes (change event included), no production
// affordances needed.
func (b *browserTab) setUploadFiles(selector string, files []string) {
	b.t.Helper()
	var nodes []*cdp.Node
	if err := chromedp.Run(b.ctx, chromedp.Nodes(selector, &nodes, chromedp.AtLeast(1))); err != nil {
		b.shot("FAILED-upload-query")
		b.t.Fatalf("find %s: %v", selector, err)
	}
	if err := chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return dom.SetFileInputFiles(files).WithBackendNodeID(nodes[0].BackendNodeID).Do(ctx)
	})); err != nil {
		b.shot("FAILED-upload-set")
		b.t.Fatalf("set files on %s: %v", selector, err)
	}
}

// checkAirGap enforces the air-gap rule over everything the tab fetched:
// any http(s) request outside the active allowed origin(s) fails the
// scenario. The allowed set is the panel's own origin plus — only while a
// scenario has opted in via setAgentOrigin — the agent's exact origin. The
// failure names every active allowed origin, so a widened (or misconfigured)
// policy is obvious in the verdict.
func (b *browserTab) checkAirGap() {
	b.t.Helper()
	b.mu.Lock()
	offOrigin := append([]string(nil), b.offOrigin...)
	allowed := []string{b.policy.PanelOrigin}
	if b.policy.AgentOrigin != "" {
		allowed = append(allowed, b.policy.AgentOrigin)
	}
	b.mu.Unlock()
	if len(offOrigin) > 0 {
		b.shot("FAILED-airgap")
		b.t.Fatalf("air-gap rule violated — these requests left the allowed origin(s) (%s):\n  %s",
			strings.Join(allowed, ", "), strings.Join(offOrigin, "\n  "))
	}
}

// checkNoDialogs fails if any JS dialog ever fired (the XSS tripwire).
func (b *browserTab) checkNoDialogs() {
	b.t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.dialogs) > 0 {
		b.shot("FAILED-dialog")
		b.t.Fatalf("a JS dialog fired during the scenario (XSS tripwire):\n  %s", strings.Join(b.dialogs, "\n  "))
	}
}

// signInUI drives the panel's own sign-in form (the browser session).
func (b *browserTab) signInUI(passphrase string) {
	b.t.Helper()
	b.wantText("Sign in", "sign-in-screen")
	b.setField("Passphrase", passphrase)
	b.clickText("button", "Sign in", "sign-in-submit")
}

// snippet collapses whitespace and truncates to n RUNES (multibyte copy in
// this UI — byte slicing would print broken characters).
func snippet(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
