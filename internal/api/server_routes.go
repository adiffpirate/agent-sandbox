package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/orchestrator"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// modelProbeTimeout is the whole budget for one /v1/models request, including
// DNS, connect, headers and body (the UI cannot wait longer than five seconds).
const modelProbeTimeout = 5 * time.Second

// buildMemoryFloorMB is the minimum MemAvailable a golden rebuild may run on.
// internal/build boots its provisioning VM with "-m 4G" (see the bootArgs in
// build.go); the ~600 MB headroom absorbs the control plane itself plus any
// VM this Go registry cannot see (a co-resident bash control plane's sandbox
// once turned a 3 G + 4 G + 4 G over-commit into an OOM kill). It is the one
// place this budget is written down.
const buildMemoryFloorMB = 4600

// buildMemoryMessage is the operator-facing refusal when the floor fails.
const buildMemoryMessage = "not enough free memory on this server to rebuild (about 4.6 GB free needed)."

// serverService owns the server-wide routes and their injectable seams. The
// sandbox service supplies the per-instance runner/boot/stop hooks so the
// rebuild job can back up a live guest or temporarily boot a stopped one.
type serverService struct {
	cfg      *config.ServerConfig
	reg      *sandbox.Registry
	stateDir string
	sessions *Sessions
	jobs     *jobs.Manager
	svc      *sandboxService

	instanceRunning func(string) bool
	runner          func(*sandbox.Sandbox, sandbox.Paths, func(string)) (guest.Runner, error)
	runState        func(*sandbox.Sandbox, func(string)) (orchestrator.RunState, error)
	run             func(*sandbox.Sandbox, orchestrator.RunState) error
	stop            func(*sandbox.Sandbox, sandbox.Paths, func(string)) error
	backup          func(guest.Runner, sandbox.Paths) (string, error)
	stopAllFn       func(func(string)) error

	buildGoldenFn func(context.Context, *config.ServerConfig, string, func(string), func() error, []string) error
	ensureUEFI    func(string, sandbox.Paths, func(string)) error
	pflashFn      func(sandbox.Paths) []string

	checkPrereqs func() []build.PrereqCheck
	readStamp    func(string) (build.Stamp, error)
	statfsFn     func(string, *syscall.Statfs_t) error
	memAvailable func() (int, error)

	// updateMu guards the cached release-channel verdict (Plan C Task 8)
	// shared by the update routes and GET /api/server/diagnostics.
	updateMu   sync.Mutex
	lastUpdate *lastUpdateCheck

	// restartPending latches once an update has been swapped in and a
	// restart requested: from that moment every further update job is
	// refused honestly until the restart lands (a fresh process starts
	// with it false, so the latch self-heals).
	restartPending atomic.Bool
}

// fillDefaults supplies production implementations for any seam a test did
// not override. The wrappers resolve the sandbox seams at call time, so tests
// may also replace those after NewHandler has been built.
func (s *serverService) fillDefaults(deps Deps, svc *sandboxService) {
	if s.cfg == nil {
		s.cfg = deps.Cfg
	}
	if s.reg == nil {
		s.reg = deps.Reg
	}
	if s.stateDir == "" {
		s.stateDir = deps.StateDir
	}
	if s.sessions == nil {
		s.sessions = deps.Sessions
	}
	if s.jobs == nil {
		s.jobs = deps.Jobs
	}
	if s.jobs == nil {
		s.jobs = svc.jobs
	}
	if s.svc == nil {
		s.svc = svc
	}
	if s.instanceRunning == nil {
		s.instanceRunning = vm.InstanceRunning
	}
	if s.runner == nil {
		s.runner = func(sb *sandbox.Sandbox, p sandbox.Paths, logf func(string)) (guest.Runner, error) {
			return svc.runner(sb, p, logf)
		}
	}
	if s.runState == nil {
		s.runState = func(sb *sandbox.Sandbox, logf func(string)) (orchestrator.RunState, error) {
			return svc.runState(sb, logf)
		}
	}
	if s.run == nil {
		s.run = func(sb *sandbox.Sandbox, st orchestrator.RunState) error { return svc.run(sb, st) }
	}
	if s.stop == nil {
		s.stop = func(sb *sandbox.Sandbox, p sandbox.Paths, logf func(string)) error {
			return svc.stop(sb, p, logf)
		}
	}
	if s.backup == nil {
		s.backup = orchestrator.BackupHome
	}
	if s.stopAllFn == nil {
		s.stopAllFn = func(logf func(string)) error {
			if s.reg == nil {
				return nil
			}
			for _, sb := range s.reg.List() {
				orchestrator.StopAll(svc.paths(sb), sb.Ports, logf)
			}
			return nil
		}
	}
	if s.buildGoldenFn == nil {
		s.buildGoldenFn = build.BuildGolden
	}
	if s.ensureUEFI == nil {
		s.ensureUEFI = vm.EnsureUEFICopies
	}
	if s.pflashFn == nil {
		s.pflashFn = vm.PFlashArgs
	}
	if s.checkPrereqs == nil {
		s.checkPrereqs = build.CheckPrereqs
	}
	if s.readStamp == nil {
		s.readStamp = build.ReadStamp
	}
	if s.statfsFn == nil {
		s.statfsFn = syscall.Statfs
	}
	if s.memAvailable == nil {
		s.memAvailable = vm.MemAvailableMB
	}
}

func (s *serverService) paths(sb *sandbox.Sandbox) sandbox.Paths {
	if s.svc != nil {
		return s.svc.paths(sb)
	}
	return sandbox.PathsFor(s.stateDir, sb.ID)
}

// runningNames lists every instance with a live pidfile, in registry order.
func (s *serverService) runningNames() []string {
	if s.reg == nil || s.instanceRunning == nil {
		return nil
	}
	var names []string
	for _, sb := range s.reg.List() {
		if s.instanceRunning(s.paths(sb).Dir) {
			names = append(names, sb.Name)
		}
	}
	return names
}

// passphraseMu makes the first-run check-and-set one critical section. The
// KDF window is long and SetPassphrase mutates the shared config pointer, so
// two callers must not both observe an empty hash and then race their Saves.
var passphraseMu sync.Mutex

// setPassphrase handles the one unauthenticated mutation: the first-run
// bootstrap. Auth exempts only this method+path while PassHash is unset.
func (h *handler) setPassphrase(w http.ResponseWriter, r *http.Request) {
	if h.srv.cfg == nil {
		WriteError(w, http.StatusInternalServerError, "server_error", "Configuration is not available.")
		return
	}
	// passphraseMu stays the bootstrap FLOW lock (one KDF-carrying
	// check-and-set critical section, per TestPassphraseConcurrentBootstrap);
	// the PassHash peek takes the leaf cfgMu. Lock order is always
	// passphraseMu -> cfgMu (inside SetPassphrase), never the reverse.
	passphraseMu.Lock()
	defer passphraseMu.Unlock()
	if livePassHash(h.srv.cfg) != "" {
		WriteError(w, http.StatusForbidden, "passphrase_set", "Passphrase already set.")
		return
	}
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	if body.Passphrase == "" {
		WriteError(w, http.StatusBadRequest, "invalid_passphrase", "Choose a passphrase.")
		return
	}
	if err := SetPassphrase(h.srv.cfg, h.srv.stateDir, body.Passphrase); err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", err)
		return
	}
	writeStatus(w)
}

// passphraseMinChangeLen is the shortest passphrase an authenticated change
// will store. The first-run bootstrap has no length floor (it is the one
// unauthenticated write and must never fail a household's own choice), but a
// change is an action with a confirm dialog in front of it, so it asks for
// something guessable-but-not-trivial and says so in its refusal.
const passphraseMinChangeLen = 4

// changePassphrase handles POST /api/server/change-passphrase: the
// authenticated sibling of the first-run bootstrap. It verifies the caller's
// current passphrase against PassHash exactly the way sign-in does, writes a
// fresh salted hash for the new one, and signs every OTHER browser out
// (Sessions tokens are random, not keyed on the passphrase, so they would
// otherwise survive the change). The caller's own session cookie stays valid:
// the panel keeps you signed in on the machine where you changed it.
//
// It rides the ordinary auth path: no exemption in Auth.Wrap, so a session
// cookie and the CSRF header are both required. Lock order matches the
// bootstrap (passphraseMu -> cfgMu); Sessions keeps its own leaf lock and
// nothing takes passphraseMu while holding it.
func (h *handler) changePassphrase(w http.ResponseWriter, r *http.Request) {
	if h.srv.cfg == nil {
		WriteError(w, http.StatusInternalServerError, "server_error", "Configuration is not available.")
		return
	}
	passphraseMu.Lock()
	defer passphraseMu.Unlock()
	if livePassHash(h.srv.cfg) == "" {
		// Reachable only in a test: the middleware demands a session, and a
		// session cannot exist before a passphrase does.
		WriteError(w, http.StatusBadRequest, "passphrase_unset",
			"No passphrase is set on this server yet. The setup screen sets the first one.")
		return
	}
	var body struct {
		Current string `json:"current"`
		Next    string `json:"next"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	if len(body.Next) < passphraseMinChangeLen {
		WriteError(w, http.StatusBadRequest, "invalid_passphrase",
			"Choose a new passphrase of at least 4 characters.")
		return
	}
	if !VerifyPassphrase(h.srv.cfg, body.Current) {
		WriteError(w, http.StatusForbidden, "passphrase_wrong",
			"That is not the current passphrase. Nothing was changed.")
		return
	}
	if err := SetPassphrase(h.srv.cfg, h.srv.stateDir, body.Next); err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", err)
		return
	}
	// Keep this browser's token, drop the rest. If the store cannot be
	// written the passphrase really did change: say that plainly instead of
	// answering an error that would imply it did not.
	token := ""
	if cookie, err := r.Cookie(cookieName); err == nil {
		token = cookie.Value
	}
	sessions := h.srv.sessions
	if sessions == nil {
		sessions = h.deps.Sessions
	}
	if _, err := sessions.RevokeAllExcept(token); err != nil {
		WriteError(w, http.StatusInternalServerError, "sessions_not_revoked",
			"Passphrase changed, but the other sessions could not be signed out: "+err.Error())
		return
	}
	writeStatus(w)
}

// validHost accepts an IPv4 literal or a DNS hostname (single label allowed,
// as with "localhost"). IPv6 literals are left to a later task: the panel's
// model URL builder is IPv4/hostname-only.
func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.To4() != nil
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 ||
			!isHostChar(label[0]) || !isHostChar(label[len(label)-1]) {
			return false
		}
		for i := 0; i < len(label); i++ {
			if !isHostChar(label[i]) && label[i] != '-' {
				return false
			}
		}
	}
	return true
}

func isHostChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func (h *handler) saveModel(w http.ResponseWriter, r *http.Request) {
	if h.srv.cfg == nil {
		WriteError(w, http.StatusInternalServerError, "server_error", "Configuration is not available.")
		return
	}
	// TOCTOU backstop, mirroring setPassphrase's self-refusal: a request
	// admitted by the middleware's first-run exemption must not land a
	// write if a bootstrap committed in between. The session check runs
	// BEFORE cfgMu (Sessions takes its own lock; cfgMu holds none), and the
	// PassHash re-check happens inside the same cfgMu section as the
	// mutation, so the check-and-write is one critical section.
	session := h.hasValidSession(r)
	var body struct {
		Host string `json:"host"`
		Port int    `json:"port"`
		Key  string `json:"key"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	host := strings.TrimSpace(body.Host)
	if !validHost(host) {
		WriteError(w, http.StatusBadRequest, "invalid_host", "Use an IPv4 address or hostname for the model server.")
		return
	}
	if body.Port < 1 || body.Port > 65535 {
		WriteError(w, http.StatusBadRequest, "invalid_port", "Port must be between 1 and 65535.")
		return
	}
	if err := sandbox.ValidateAPIKey(body.Key); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid_key", err.Error())
		return
	}
	cfgMu.Lock()
	if !session && h.srv.cfg.PassHash != "" {
		cfgMu.Unlock()
		WriteError(w, http.StatusUnauthorized, "sign_in_required", "Sign in first.")
		return
	}
	previous := *h.srv.cfg
	h.srv.cfg.ModelHost, h.srv.cfg.ModelPort, h.srv.cfg.ModelKey = host, body.Port, body.Key
	err := h.srv.cfg.Save(filepath.Join(h.srv.stateDir, "config.json"))
	if err != nil {
		*h.srv.cfg = previous // a failed save must not leave a half-edited config
	}
	cfgMu.Unlock()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", err)
		return
	}
	writeStatus(w)
}

// modelEndpointDTO is GET /api/server/model's stable shape. The This-server
// card and its Change dialog need the endpoint (host, port) and the fact of a
// key; the key's VALUE never travels to the browser, so the dialog's key
// field starts empty and the honest copy says what an empty save does (the
// POST replaces the key wholesale, so empty clears — see saveModel).
type modelEndpointDTO struct {
	ModelHost string `json:"modelHost"`
	ModelPort int    `json:"modelPort"`
	KeySet    bool   `json:"keySet"`
}

func (h *handler) getModel(w http.ResponseWriter, _ *http.Request) {
	cfg := h.srv.cfg
	if cfg == nil {
		cfg = h.deps.Cfg
	}
	host, port, key := "", 0, ""
	if cfg != nil {
		cfgMu.Lock()
		host, port, key = cfg.ModelHost, cfg.ModelPort, cfg.ModelKey
		cfgMu.Unlock()
	}
	writeJSON(w, http.StatusOK, modelEndpointDTO{
		ModelHost: host,
		ModelPort: port,
		KeySet:    key != "",
	})
}

// probeModels asks an OpenAI-compatible /v1/models endpoint for model ids.
// Every failure is reported to callers as "unreachable"; neither the key nor
// the response body of a broken server is echoed.
func probeModels(ctx context.Context, cfg *config.ServerConfig) ([]string, error) {
	if cfg == nil {
		return nil, errors.New("model server is not configured")
	}
	// Snapshot the endpoint fields: a concurrent saveModel must not tear
	// them while we build the URL or the Authorization header.
	cfgMu.Lock()
	host, port, key := cfg.ModelHost, cfg.ModelPort, cfg.ModelKey
	cfgMu.Unlock()
	if host == "" || port <= 0 {
		return nil, errors.New("model server is not configured")
	}
	url := "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := (&http.Client{Timeout: modelProbeTimeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("model server returned %s", resp.Status)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("parse model list: %w", err)
	}
	names := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		if item.ID != "" {
			names = append(names, item.ID)
		}
	}
	return names, nil
}

func modelUnreachable(w http.ResponseWriter, cfg *config.ServerConfig) {
	host, port := "", 0
	if cfg != nil {
		cfgMu.Lock()
		host, port = cfg.ModelHost, cfg.ModelPort
		cfgMu.Unlock()
	}
	message := fmt.Sprintf("Could not reach %s:%d. Check the address and that the model server is running.", host, port)
	WriteError(w, http.StatusBadGateway, "model_unreachable", message)
}

func (h *handler) testModel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), modelProbeTimeout)
	defer cancel()
	if _, err := probeModels(ctx, h.deps.Cfg); err != nil {
		modelUnreachable(w, h.deps.Cfg)
		return
	}
	writeStatus(w)
}

func (h *handler) listModels(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), modelProbeTimeout)
	defer cancel()
	names, err := probeModels(ctx, h.deps.Cfg)
	if err != nil {
		// The wizard falls back to typing a name when the endpoint is silent.
		writeJSON(w, http.StatusOK, map[string]any{"manual": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": names})
}

// buildPins accepts both the config's snake_case names and the panel's
// camelCase spelling. A nil field means "keep the configured value"; an
// explicit empty string clears a pin for this build only.
type buildPins struct {
	OpenCodePin    *string `json:"opencode_pin"`
	OpenCodeTarget *string `json:"opencode_target"`
	HermesPin      *string `json:"hermes_pin"`
	HermesWebuiPin *string `json:"hermes_webui_pin"`
	OpenCodePinAlt *string `json:"openCodePin"`
	TargetAlt      *string `json:"openCodeTarget"`
	HermesPinAlt   *string `json:"hermesPin"`
	WebuiPinAlt    *string `json:"hermesWebuiPin"`
}

func (p buildPins) apply(cfg *config.ServerConfig) {
	for _, pair := range []struct {
		a, b *string
		dst  *string
	}{
		{p.OpenCodePin, p.OpenCodePinAlt, &cfg.OpenCodePin},
		{p.OpenCodeTarget, p.TargetAlt, &cfg.OpenCodeTarget},
		{p.HermesPin, p.HermesPinAlt, &cfg.HermesPin},
		{p.HermesWebuiPin, p.WebuiPinAlt, &cfg.HermesWebuiPin},
	} {
		if value := pair.a; value != nil {
			*pair.dst = *value
		} else if pair.b != nil {
			*pair.dst = *pair.b
		}
	}
}

type buildRequest struct {
	Pins        buildPins `json:"pins"`
	BackupFirst bool      `json:"backupFirst"`
	StopAll     bool      `json:"stopAll"`
}

func (h *handler) buildGolden(w http.ResponseWriter, r *http.Request) {
	if h.srv.cfg == nil {
		WriteError(w, http.StatusInternalServerError, "server_error", "Configuration is not available.")
		return
	}
	var body buildRequest
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	names := h.srv.runningNames()
	if len(names) > 0 && !body.StopAll {
		sort.Strings(names)
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]any{
				"code":      "sandboxes_running",
				"message":   "Sandbox(es) still running: " + strings.Join(names, ", ") + ". Stop them first or send stopAll:true.",
				"sandboxes": names,
			},
		})
		return
	}
	// No Len() probe here: Manager.Start owns a manager-wide barrier that
	// refuses a global job while any sandbox job is in flight (and vice
	// versa), atomically with registering the job. queueJob maps its
	// ErrJobRunning to 409 "job_running".
	// Copy the whole config under cfgMu so a concurrent saveModel or
	// passphrase write cannot tear the snapshot; body pins are per-build
	// only, never persisted.
	cfgMu.Lock()
	buildCfg := *h.srv.cfg
	cfgMu.Unlock()
	body.Pins.apply(&buildCfg)
	j := queueJob(w, h.srv.jobs, "build", "", func(j *jobs.Job) error {
		return h.srv.runBuild(j, &buildCfg, body.BackupFirst)
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}

// runBuild is the golden-image rebuild ledger: optional home backups (before
// anything is destroyed), best-effort stop of every instance, firmware
// staging, BuildGolden, and — only on success — the per-instance session-file
// wipe. A failure at any earlier step leaves the old overlays untouched.
//
// Backups run in two phases around stopAll. A live guest can only be backed
// up over SSH while it is still running; a stopped guest must be booted
// temporarily, and that boot must happen only after every VM is down so it
// cannot rewrite shared firmware under a live guest.
func (s *serverService) runBuild(j *jobs.Job, cfg *config.ServerConfig, backupFirst bool) error {
	j.AppendStep("Preparing rebuild")
	if s.reg == nil {
		return errors.New("sandbox registry is not available")
	}
	// Gate first, before any backup, stop or boot: stopAllFn only owns
	// Go-registry sandboxes, so a co-resident VM (e.g. the bash control
	// plane's) can already hold the memory the 4 GiB build VM needs. A
	// refusal here must leave every sandbox file exactly as it was.
	avail, err := s.memAvailable()
	if err != nil {
		return fmt.Errorf("probe available memory before rebuild: %w", err)
	}
	if avail < buildMemoryFloorMB {
		return errors.New(buildMemoryMessage)
	}
	sandboxes := s.reg.List()

	// Phase 1: live homes only. ssh cannot reach a guest once it is stopped.
	liveBacked := make(map[string]bool)
	if backupFirst {
		j.AppendStep("Backing up running sandbox homes")
		for _, sb := range sandboxes {
			p := s.paths(sb)
			if !s.instanceRunning(p.Dir) {
				continue
			}
			if err := s.backupLive(sb, p, j); err != nil {
				return err
			}
			liveBacked[sb.ID] = true
		}
	}

	j.AppendStep("Stopping sandboxes")
	if err := s.stopAllFn(j.Log); err != nil {
		return fmt.Errorf("stop sandboxes before build: %w", err)
	}
	s.svc.stopWebIfIdle(j.Log) // a StopAll path: reap the web containers if no web box is left

	// Phase 2: every VM is down now, so temporary boots are safe. Sandboxes
	// backed up live in phase 1 are skipped; a stopped sandbox with a session
	// image still has an unbacked-up home.
	if backupFirst {
		j.AppendStep("Backing up stopped sandbox homes")
		for _, sb := range sandboxes {
			if liveBacked[sb.ID] {
				continue
			}
			p := s.paths(sb)
			_, err := os.Stat(p.SessionImage)
			if errors.Is(err, os.ErrNotExist) {
				j.Log("Skipping home backup for " + sb.Name + ": no session image.")
				continue
			}
			if err != nil {
				return fmt.Errorf("check session image for %s: %w", sb.Name, err)
			}
			if err := s.backupTemporary(sb, p, j); err != nil {
				return err
			}
		}
	}

	j.AppendStep("Preparing UEFI firmware")
	// BuildGolden cleans <stateDir>/OVMF_CODE.fd before its post-clean pflash
	// stat guard, so stage this build's firmware in a subdirectory that the
	// clean step does not touch. The next normal start refreshes the real
	// per-instance copies via vm.EnsureUEFICopies.
	staging := filepath.Join(s.stateDir, "build-firmware")
	if err := os.MkdirAll(staging, 0700); err != nil {
		return fmt.Errorf("create firmware staging directory: %w", err)
	}
	defer os.RemoveAll(staging)
	fwPaths := sandbox.Paths{
		Dir:      filepath.Join(staging, "instances", "build"),
		OVMFVars: filepath.Join(staging, "instances", "build", "OVMF_VARS.fd"),
	}
	if err := s.ensureUEFI(staging, fwPaths, j.Log); err != nil {
		return fmt.Errorf("prepare UEFI firmware: %w", err)
	}
	pflash := s.pflashFn(fwPaths)

	j.AppendStep("Building golden image")
	stopAll := func() error {
		if err := s.stopAllFn(j.Log); err != nil {
			return err
		}
		s.svc.stopWebIfIdle(j.Log)
		return nil
	} // best effort, as in bash
	if err := s.buildGoldenFn(context.Background(), cfg, s.stateDir, j.Log, stopAll, pflash); err != nil {
		return err
	}

	// clean_session_files parity: stale qcow2 overlays on top of a new golden
	// image would corrupt the chain. Keep sandboxes.json, .env and folders.
	j.AppendStep("Clearing old sandbox state")
	for _, sb := range sandboxes {
		p := s.paths(sb)
		erased := false
		for _, target := range []struct{ label, path string }{
			{"session image", p.SessionImage},
			{"UEFI variable store", p.OVMFVars},
		} {
			if err := os.Remove(target.path); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("delete %s for %s: %w", target.label, sb.Name, err)
			}
			j.Log("Deleting " + target.label + " for " + sb.Name + ": " + filepath.Base(target.path))
			erased = true
		}
		if erased {
			j.Log("Wiped VM state for " + sb.Name + "; settings and shared folder kept.")
		}
	}
	j.AppendStep("Golden image rebuilt")
	return nil
}

// backupLive saves a running guest's home over SSH. It must run before
// stopAll, while the guest can still answer. A failing backup aborts the
// build.
func (s *serverService) backupLive(sb *sandbox.Sandbox, p sandbox.Paths, j *jobs.Job) error {
	r, err := s.runner(sb, p, j.Log)
	if err != nil {
		return fmt.Errorf("prepare home backup for %s: %w", sb.Name, err)
	}
	path, err := s.backup(r, p)
	if err != nil {
		return fmt.Errorf("back up sandbox %s: %w", sb.Name, err)
	}
	j.Log("Home backup saved for " + sb.Name + ": " + filepath.Base(path))
	return nil
}

// backupTemporary saves a stopped guest's home by booting it without an
// agent, backing up, then stopping it again. The boot goes through the sandbox
// service's job path so bootMu is held (see runJobForBackup); the memory check
// is skipped there because stopAll has already freed every VM's memory. The
// guest is left stopped on both success and failure.
func (s *serverService) backupTemporary(sb *sandbox.Sandbox, p sandbox.Paths, j *jobs.Job) error {
	j.Log("Booting " + sb.Name + " temporarily to back up its home")
	if err := s.svc.runJobForBackup(sb, j); err != nil {
		return fmt.Errorf("temporary boot of %s: %w", sb.Name, err)
	}
	booted := true
	defer func() {
		if booted {
			_ = s.stop(sb, p, j.Log)
			s.svc.stopWebIfIdle(j.Log)
		}
	}()
	r, err := s.runner(sb, p, j.Log)
	if err != nil {
		return fmt.Errorf("prepare home backup for %s: %w", sb.Name, err)
	}
	path, err := s.backup(r, p)
	if err != nil {
		return fmt.Errorf("back up sandbox %s: %w", sb.Name, err)
	}
	j.Log("Home backup saved for " + sb.Name + ": " + filepath.Base(path))
	if err := s.stop(sb, p, j.Log); err != nil {
		return fmt.Errorf("stop temporary VM for %s: %w", sb.Name, err)
	}
	s.svc.stopWebIfIdle(j.Log)
	booted = false
	return nil
}

// notice serves GET /api/server/notice: the appliance's standing instruction
// notice — the default content of a sandbox's global instructions. The panel's
// instructions editor prefills from it (and its Reset-to-default restores it),
// so the text lives here once and is never copied into the browser. Static
// constant: no per-sandbox data, no secrets.
func (h *handler) notice(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"notice": guest.SandboxNoticeMd})
}
