package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/hostdocker"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/orchestrator"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// sandboxService owns the registry, job store and every injectable seam used
// by the sandbox routes. Handlers only parse input, call one of these methods
// and write the response.
type sandboxService struct {
	cfg      *config.ServerConfig
	reg      *sandbox.Registry
	stateDir string
	jobs     *jobs.Manager

	run             func(*sandbox.Sandbox, orchestrator.RunState) error
	stop            func(*sandbox.Sandbox, sandbox.Paths, func(string)) error
	reset           func(*sandbox.Sandbox, sandbox.Paths, bool, func(string)) error
	deleteSandbox   func(*sandbox.Sandbox, *sandbox.Registry, bool, sandbox.Paths) error
	backup          func(guest.Runner, sandbox.Paths) (string, error)
	prune           func(sandbox.Paths) error
	restoreInto     func(guest.Runner, sandbox.Paths, string) error
	canStart        func([]*sandbox.Sandbox, string, int, int) error
	instanceRunning func(string) bool
	memAvailable    func() (int, error)
	runner          func(*sandbox.Sandbox, sandbox.Paths, func(string)) (guest.Runner, error)
	loadEnv         func(string) (*sandbox.Env, error)
	writeEnv        func(string, *sandbox.Env) error
	randomSecret    func() string
	networkFor      func(*sandbox.Sandbox) (orchestrator.NetworkSetup, orchestrator.NetworkTeardown)
	startAgent      func(*sandbox.Sandbox, guest.Runner, sandbox.Ports, *sandbox.Env) error
	// web is the daemon-wide web container manager (orchestrator.WebServices,
	// ruling R8: exactly one, threaded from Deps). nil = no web pipe support.
	web orchestrator.WebServices
	// webBootInFlight reads the orchestrator's in-flight web-boot counter
	// (the reap-race guard); a seam so unit tests can stage the race.
	webBootInFlight func() bool
}

func newSandboxService(deps Deps) *sandboxService {
	mgr := deps.Jobs
	if mgr == nil {
		mgr = jobs.NewManager()
	}
	s := &sandboxService{
		cfg: deps.Cfg, reg: deps.Reg, stateDir: deps.StateDir, jobs: mgr,
		run:   orchestrator.Run,
		stop:  orchestrator.Stop,
		reset: orchestrator.Reset,
		deleteSandbox: func(sb *sandbox.Sandbox, reg *sandbox.Registry, keep bool, p sandbox.Paths) error {
			return orchestrator.Delete(sb, reg, keep, p)
		},
		backup:          orchestrator.BackupHome,
		prune:           orchestrator.PruneBackups,
		restoreInto:     orchestrator.RestoreHomeInto,
		canStart:        orchestrator.CanStart,
		instanceRunning: vm.InstanceRunning,
		memAvailable:    vm.MemAvailableMB,
		loadEnv:         sandbox.LoadEnv,
		writeEnv:        sandbox.WriteEnv,
		randomSecret:    sandbox.RandomSecret,
		networkFor:      orchestrator.NetworkFor,
	}
	if deps.Web != nil {
		// Keep the nil interface nil: assigning a nil *webservices.Manager to
		// the interface field would produce a non-nil interface with a nil
		// pointer, and every "do we have web services" guard would lie.
		s.web = deps.Web
	}
	s.webBootInFlight = orchestrator.WebBootInFlight
	s.runner = func(sb *sandbox.Sandbox, _ sandbox.Paths, logf func(string)) (guest.Runner, error) {
		key, err := build.EnsureSSHKey(s.stateDir)
		if err != nil {
			return nil, err
		}
		r := guest.NewSSHRunner(key, sb.Ports.SSH)
		if ssh, ok := r.(*guest.SSHRunner); ok {
			ssh.SetLogf(logf)
		}
		return r, nil
	}
	s.startAgent = func(sb *sandbox.Sandbox, r guest.Runner, ports sandbox.Ports, e *sandbox.Env) error {
		switch sb.Settings.Agent {
		case "hermes":
			return guest.StartHermes(r, ports, sb.Settings.Model, e, sb.Settings.Addons["web"])
		default:
			return guest.StartOpenCode(r, ports, sb.Settings.Model, sb.Settings.ContextSize, e, sb.Settings.Addons["web"])
		}
	}
	return s
}

func (s *sandboxService) paths(sb *sandbox.Sandbox) sandbox.Paths {
	return sandbox.PathsFor(s.stateDir, sb.ID)
}

func (s *sandboxService) goldenImage() string {
	return filepath.Join(s.stateDir, "vm-golden-image.qcow2")
}

// runState composes every Run dependency in one place: create, start, restart
// and rotate-password all go through it so the firewall hook is never skipped.
func (s *sandboxService) runState(sb *sandbox.Sandbox, logf func(string)) (orchestrator.RunState, error) {
	p := s.paths(sb)
	r, err := s.runner(sb, p, logf)
	if err != nil {
		return orchestrator.RunState{}, err
	}
	env, err := s.loadEnv(p.EnvFile)
	if err != nil {
		return orchestrator.RunState{}, err
	}
	setup, teardown := s.networkFor(sb)
	network := func(g guest.Runner) error { return teardown(g, p, logf) }
	if sb.Settings.NetworkMode == "sites" && setup != nil {
		// `sites` is the only mode with a whitelist, host proxy and guest
		// firewall to install; the other two clear a stale policy instead.
		network = func(g guest.Runner) error { return setup(g, p, sb.Ports, logf) }
	}
	return orchestrator.RunState{
		Paths: p, Ports: sb.Ports, Env: env, Cfg: s.cfg, Guest: r,
		GoldenImage: s.goldenImage(), Logf: logf, Network: network,
		WebServices: s.web, // the daemon-wide manager, threaded like StartAgent
		StartAgent: func(g guest.Runner, ports sandbox.Ports, e *sandbox.Env) error {
			return s.startAgent(sb, g, ports, e)
		},
	}, nil
}

// bootMu serializes the memory check and the VM boot across every sandbox.
// CanStart reads the live set (including qemu pidfiles) while Run creates one;
// without a global gate two concurrent boots can both pass on the stale set.
// Home use has at most ten sandboxes, so serializing boots is acceptable.
var bootMu sync.Mutex

// runJob performs a full Run (optionally stopping first) inside one job. The
// memory budget is checked here, after the caller has acquired the per-sandbox
// job lock, and under bootMu for the duration of the actual boot.
func (s *sandboxService) runJob(sb *sandbox.Sandbox, j *jobs.Job, stopFirst bool) error {
	j.AppendStep("Preparing VM")
	st, err := s.runState(sb, j.Log)
	if err != nil {
		return err
	}
	return s.bootJob(sb, j, st, stopFirst, true)
}

// runJobForBackup briefly boots a stopped sandbox without an agent so its
// home can be backed up. It shares runJob's bootMu gate, so the boot cannot
// race another VM's pidfile or rewrite firmware under a live guest. The
// memory budget check is skipped on purpose: the golden rebuild calls this
// only after stopAll has taken every VM down, so memory is provably free and
// there is no competing demand to measure.
func (s *sandboxService) runJobForBackup(sb *sandbox.Sandbox, j *jobs.Job) error {
	j.AppendStep("Preparing VM")
	st, err := s.runState(sb, j.Log)
	if err != nil {
		return err
	}
	st.StartAgent = nil
	return s.bootJob(sb, j, st, false, false)
}

// runJobForRestore briefly boots a stopped sandbox without an agent so its
// home can be restored (the restore-home route). Unlike runJobForBackup it
// MUST enforce the memory budget too: the route only refuses the restore
// TARGET being live, so other sandboxes can legitimately be running while
// this temporary boot happens. It shares runJob's bootMu gate either way.
func (s *sandboxService) runJobForRestore(sb *sandbox.Sandbox, j *jobs.Job) error {
	j.AppendStep("Preparing VM")
	st, err := s.runState(sb, j.Log)
	if err != nil {
		return err
	}
	st.StartAgent = nil
	return s.bootJob(sb, j, st, false, true)
}

// bootJob is the shared tail of runJob, runJobForBackup and runJobForRestore.
// checkMemory is false only for the post-stopAll agentless boots described
// above.
func (s *sandboxService) bootJob(sb *sandbox.Sandbox, j *jobs.Job, st orchestrator.RunState, stopFirst, checkMemory bool) error {
	if stopFirst {
		j.AppendStep("Stopping previous instance")
		err := s.stop(sb, st.Paths, j.Log)
		// A StopAll path like any other: even a restart that ends web-OFF
		// must leave the containers down when it was the last web box (the
		// web-ON restart below just Ensures them back — churn the last-box
		// case makes honest).
		s.stopWebIfIdle(j.Log)
		if err != nil {
			return err
		}
	}
	bootMu.Lock()
	defer bootMu.Unlock()
	if checkMemory {
		j.AppendStep("Checking memory budget")
		avail, err := s.memAvailable()
		if err != nil {
			return fmt.Errorf("probe available memory: %w", err)
		}
		// The sandbox being (re)started is excluded: its old VM is being
		// stopped or is about to fail ErrAlreadyRunning, so it adds no new
		// demand. The web pipe's three pinned containers (512+256+384 MB at
		// their --memory caps) come off the same budget whenever the starting
		// sandbox or any RUNNING one has the web add-on on: they are shared,
		// so the appliance reserves them exactly once.
		running := s.runningSandboxesExcept(sb.ID)
		reserve := 0
		if webReserveNeeded(sb, running) {
			reserve = webContainerReserveMB
		}
		if err := s.canStart(running, sb.Settings.Memory, avail, reserve); err != nil {
			return err
		}
	}
	j.AppendStep("Starting VM")
	if err := s.run(sb, st); err != nil {
		// Run already unwound its partial boot through StopAll (one of the
		// three StopAll paths): if that left no running web box, reap the
		// host containers too.
		s.stopWebIfIdle(j.Log)
		return err
	}
	j.AppendStep("Sandbox ready")
	return nil
}

// runningSandboxesExcept reports live sandboxes by their qemu pidfiles.
func (s *sandboxService) runningSandboxesExcept(id string) []*sandbox.Sandbox {
	var out []*sandbox.Sandbox
	for _, sb := range s.reg.List() {
		if sb.ID == id {
			continue
		}
		if s.instanceRunning(s.paths(sb).Dir) {
			out = append(out, sb)
		}
	}
	return out
}

// webContainerReserveMB is the boot-time host memory reservation for the web
// pipe's three pinned containers: their --memory caps are 512 (searxng) +
// 256 (tor) + 384 (reader). One reservation covers every web box — the
// containers are host-global.
const webContainerReserveMB = 512 + 256 + 384

// webReserveNeeded reports whether the boot budget must carry the web
// containers: true when the starting sandbox or any running one has the
// web add-on switched on.
func webReserveNeeded(starting *sandbox.Sandbox, running []*sandbox.Sandbox) bool {
	if starting != nil && starting.Settings.Addons["web"].Enabled {
		return true
	}
	for _, sb := range running {
		if sb != nil && sb.Settings.Addons["web"].Enabled {
			return true
		}
	}
	return false
}

// webStopTimeout bounds the best-effort container reap. docker stop waits per
// container by default; three containers plus inspects must never hang a
// stop job indefinitely. It is a var so tests can shrink it.
var webStopTimeout = 2 * time.Minute

// stopWebIfIdle is the container stop policy (spec §6): after any StopAll
// path, when NO running sandbox has the web add-on enabled, the host web
// containers come down too — best effort: a failed Manager.Stop is logged,
// never a failed stop job. The liveness probe is the qemu pidfile, so a stop
// that did not land keeps its sandbox counted and the containers up.
//
// Reap-vs-boot race guard: a web-enabled boot under bootMu Ensures the
// containers long before its qemu pidfile appears (minutes on a cold pull),
// so the running set can lie mid-boot. The orchestrator's in-flight web-boot
// counter closes that window: while it is nonzero the reap is SKIPPED with an
// honest log line — the boot itself Ensures, and that boot's own future stop
// reaps, so skipping never strands the containers.
//
// Placement ruling: this ONE helper is called from each api-layer site that
// can tear a sandbox down (stop/reset/delete/restore jobs, bootJob's
// pre-boot stop and its fail-unwind, and the rebuild's stopAll paths)
// instead of being pushed into orchestrator.Stop's signature — the registry
// and the manager live here, and the route seams stay stable.
func (s *sandboxService) stopWebIfIdle(logf func(string)) {
	if s.web == nil || s.reg == nil {
		return
	}
	for _, sb := range s.reg.List() {
		if sb != nil && sb.Settings.Addons["web"].Enabled && s.instanceRunning(s.paths(sb).Dir) {
			return // a live web box still needs the pipe
		}
	}
	if s.webBootInFlight != nil && s.webBootInFlight() {
		if logf != nil {
			logf("web reap skipped — web boot in flight")
		}
		return
	}
	emit := func(line string) {
		if logf != nil {
			logf(line)
		}
	}
	emit("Stopping web services...")
	ctx, cancel := context.WithTimeout(context.Background(), webStopTimeout)
	defer cancel()
	if err := s.web.Stop(ctx); err != nil {
		emit("web services stop failed: " + err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeErr(w http.ResponseWriter, status int, code string, err error) {
	WriteError(w, status, code, jobs.Redact(err.Error()))
}

func decodeBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (h *handler) sandboxOr404(w http.ResponseWriter, r *http.Request) (*sandbox.Sandbox, bool) {
	id := r.PathValue("id")
	sb, err := h.svc.reg.Get(id)
	if errors.Is(err, sandbox.ErrNotFound) {
		WriteError(w, http.StatusNotFound, "not_found", "Sandbox not found")
		return nil, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "registry_error", err)
		return nil, false
	}
	return sb, true
}

func queueJob(w http.ResponseWriter, mgr *jobs.Manager, kind, sandboxID string, fn func(*jobs.Job) error) *jobs.Job {
	j, err := mgr.Start(kind, sandboxID, fn)
	if errors.Is(err, jobs.ErrJobRunning) {
		WriteError(w, http.StatusConflict, "job_running", errJobRunningText)
		return nil
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "job_error", err)
		return nil
	}
	return j
}

// errJobRunningText is the operator-facing version of jobs.ErrJobRunning.
const errJobRunningText = "A job is already running for this sandbox. Wait for it to finish."

func withJob(j *jobs.Job) map[string]any {
	return map[string]any{"job": j.Snapshot()}
}

type createSandboxRequest struct {
	Name        string                   `json:"name"`
	Folder      string                   `json:"folder"`
	Agent       string                   `json:"agent"`
	Model       string                   `json:"model"`
	Context     int                      `json:"context"`
	Memory      string                   `json:"memory"`
	NetworkMode string                   `json:"networkMode"`
	Domains     []string                 `json:"domains"`
	WorkdirRO   bool                     `json:"workdirRO"`
	Addons      map[string]sandbox.Addon `json:"addons"`
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// normalizeDomain folds a whitelist entry for comparison the way
// net.WriteWhitelist folds it for the proxy: every whitespace character is
// stripped and empties fall out; the fold is additionally case-insensitive
// so "API.Example.COM" counts as the same host as "api.example.com".
// Stored entries are never rewritten — only comparisons use the fold.
func normalizeDomain(d string) string {
	return strings.ToLower(strings.Join(strings.Fields(d), ""))
}

func validateSettings(s sandbox.Settings) (string, string) {
	switch s.Agent {
	case "opencode", "hermes":
	default:
		return "invalid_agent", "Agent must be opencode or hermes."
	}
	switch s.NetworkMode {
	case "model-only", "sites", "all":
	default:
		return "invalid_network_mode", "Network mode must be model-only, sites or all."
	}
	switch s.Memory {
	case "4G", "8G":
	default:
		return "invalid_memory", "Memory must be 4G or 8G."
	}
	if s.ContextSize <= 0 {
		return "invalid_context", "Context size must be positive."
	}
	if code, message := validateAddons(s.Addons); code != "" {
		return code, message
	}
	if s.Addons["web"].Enabled && s.NetworkMode == "model-only" {
		// Web browse with no internet would be a dead toggle: refuse rather
		// than silently flip the mode, whichever direction the request
		// comes from (UI consent always sends the mode change alongside).
		return "web_needs_internet", webNeedsInternetMessage
	}
	return "", ""
}

// webNeedsInternetMessage is the honest refusal line from the spec, pinned
// verbatim by TestWebModelOnlyRefused.
const webNeedsInternetMessage = "Web browse needs internet access. Switch this sandbox to 'Only these sites' or 'Everything' first."

// knownAddons are the add-ons this daemon understands; the settings API
// refuses anything else so a typo can never look like a saved success.
var knownAddons = map[string]bool{"docker": true, "web": true}

// validateAddons checks the add-on selection with the route's bad_request
// code style: known names only, image names through the same guard the
// docker routes use, no images parked on a disabled add-on, and for the
// provider-driven web add-on a catalog provider plus no images at all. Map
// iteration is sorted so the reported offender is deterministic.
func validateAddons(addons map[string]sandbox.Addon) (string, string) {
	names := make([]string, 0, len(addons))
	for name := range addons {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		addon := addons[name]
		if !knownAddons[name] {
			return "bad_request", fmt.Sprintf("Unknown add-on %q. This server supports the add-ons %s.", name, addOnNames())
		}
		if name == "web" {
			// Web is provider-driven: enabling it without a catalog
			// provider would leave the guest agents with nothing to
			// configure, and images are a docker-only concept.
			if addon.Enabled {
				if addon.Provider == "" {
					return "bad_request", fmt.Sprintf("The web add-on needs a provider. Choose one of %s.", webProviderNames())
				}
				if _, ok := webProviderByID(addon.Provider); !ok {
					return "bad_request", fmt.Sprintf("Unknown web provider %q. Choose one of %s.", addon.Provider, webProviderNames())
				}
			}
			if len(addon.Images) > 0 {
				return "bad_request", fmt.Sprintf("Add-on %q never attaches images. Clear the images.", name)
			}
			continue
		}
		if !addon.Enabled && len(addon.Images) > 0 {
			return "bad_request", fmt.Sprintf("Add-on %q is off but still lists images. Clear the images or enable the add-on.", name)
		}
		for _, image := range addon.Images {
			if err := hostdocker.ValidImageName(image); err != nil {
				return "bad_request", err.Error()
			}
		}
	}
	return "", ""
}

// ensureWebDomains re-unions the chosen provider's catalog hosts into the
// whitelist on every create/PATCH that leaves the sandbox in sites mode
// with web on, so a sites-editor full-replacement save can never drop them
// (Review Focus #2). User entries are stored as entered and never rewritten
// or reordered; only missing provider hosts are appended. Presence is
// judged with the same fold net.WriteWhitelist applies when writing the
// proxy list (all whitespace stripped), plus lowercase, so whitespace or
// case variants of the provider host never double up. Idempotent, and a
// no-op unless web is enabled in sites mode — mode all has no whitelist and
// disabling web never removes entries (the sites editor owns removal).
// Call it only after validateSettings: an enabled web add-on then always
// carries a catalog provider.
func ensureWebDomains(s *sandbox.Settings) {
	addon := s.Addons["web"]
	if !addon.Enabled || s.NetworkMode != "sites" {
		return
	}
	row, ok := webProviderByID(addon.Provider)
	if !ok {
		return
	}
	seen := make(map[string]bool, len(s.Domains))
	for _, d := range s.Domains {
		seen[normalizeDomain(d)] = true
	}
	for _, d := range row.Domains {
		key := normalizeDomain(d)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		s.Domains = append(s.Domains, d)
	}
}

// domainsGrew reports whether after carries a normalized entry that before
// lacks — the trigger for the merge-driven settings bounce. Fold-set
// comparison keeps it whitespace/dup-safe.
func domainsGrew(before, after []string) bool {
	known := make(map[string]bool, len(before))
	for _, d := range before {
		if n := normalizeDomain(d); n != "" {
			known[n] = true
		}
	}
	for _, d := range after {
		if n := normalizeDomain(d); n != "" && !known[n] {
			return true
		}
	}
	return false
}

// webRowChanged reports whether a settings write flips the web add-on
// row's (Enabled, Provider) tuple against the stored settings — the
// 2026-12-02 amended bounce rule: web browse is a per-sandbox safety
// kill-switch, so a LIVE sandbox must restart (in both directions) for
// "off" to stop browsing now and "on" or a provider switch to configure
// now. A missing row reads as the zero value, so adding or dropping the
// row counts exactly when one of the two bits flips; images are a
// docker-only concept (validateAddons refuses them on web), so they never
// factor in. Docker rows keep the never-bounce rule; when a provider
// switch also grows the whitelist, domainsGrew already covers the bounce —
// the two booleans simply OR.
func webRowChanged(before, after map[string]sandbox.Addon) bool {
	b, a := before["web"], after["web"]
	return b.Enabled != a.Enabled || b.Provider != a.Provider
}

// createSandbox handles POST /api/sandboxes and returns the sandbox plus a
// "create" job that runs the VM in the background.
func (h *handler) createSandbox(w http.ResponseWriter, r *http.Request) {
	var body createSandboxRequest
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	contextSize := body.Context
	if contextSize == 0 {
		contextSize = 124000
	}
	settings := sandbox.Settings{
		Agent:       orDefault(body.Agent, "opencode"),
		Model:       orDefault(body.Model, "code"),
		ContextSize: contextSize,
		Memory:      orDefault(body.Memory, "4G"),
		NetworkMode: orDefault(body.NetworkMode, "model-only"),
		Domains:     body.Domains,
		WorkdirRO:   body.WorkdirRO,
		Addons:      body.Addons,
	}
	if code, message := validateSettings(settings); code != "" {
		WriteError(w, http.StatusBadRequest, code, message)
		return
	}
	// The wizard payload may omit the provider host; union it in before the
	// first persist so a web-on sites sandbox is a working box from boot one.
	ensureWebDomains(&settings)
	// Reject an escaped folder before consuming a name or port slot.
	folder := ""
	if body.Folder != "" {
		var err error
		folder, err = sandbox.ConfineFolder(h.svc.stateDir, body.Folder)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "bad_folder", err.Error())
			return
		}
	}
	sb, err := h.svc.reg.Create(body.Name, "", settings)
	switch {
	case errors.Is(err, sandbox.ErrBadName):
		WriteError(w, http.StatusBadRequest, "bad_name", err.Error())
		return
	case errors.Is(err, sandbox.ErrNameTaken):
		WriteError(w, http.StatusBadRequest, "name_taken", err.Error())
		return
	case errors.Is(err, sandbox.ErrNoSlots):
		WriteError(w, http.StatusConflict, "no_slots", err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "registry_error", err)
		return
	}
	if folder == "" {
		folder = filepath.Join(sandbox.ProjectsDir(h.svc.stateDir), sb.ID)
	}
	sb.Folder = folder
	if err := h.svc.reg.Update(sb); err != nil {
		_ = h.svc.reg.Remove(sb.ID) // rollback: never keep a half-created sandbox
		writeErr(w, http.StatusInternalServerError, "registry_error", err)
		return
	}
	if err := os.MkdirAll(folder, 0700); err != nil {
		_ = h.svc.reg.Remove(sb.ID) // rollback (TRIVIAL-1)
		writeErr(w, http.StatusInternalServerError, "folder_error", err)
		return
	}
	j := queueJob(w, h.svc.jobs, "create", sb.ID, func(j *jobs.Job) error {
		j.Log("Creating sandbox " + sb.Name)
		return h.svc.runJob(sb, j, false)
	})
	if j == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb, "job": j.Snapshot()})
}

// startSandbox queues the start first so ErrJobRunning always wins; the
// memory budget is enforced inside the job under the global boot lock.
// sandboxDetailView is the full non-secret view served by GET /api/sandboxes/{id}.
// Settings is embedded as sandbox.Settings itself, so the JSON shape can never
// drift from the persisted one. Folder, ports and host paths stay out (the
// panel builds the assistant URL from the browser's own host plus agentWebPort),
// and the .env values are served only by the explicit password reveal route.
type sandboxDetailView struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Status       string           `json:"status"`
	Agent        string           `json:"agent"`
	AgentWebPort int              `json:"agentWebPort"`
	Settings     sandbox.Settings `json:"settings"`
}

// sandboxDetail answers the sandbox page's demand for the whole settings
// picture that the thin GET /api/state rows cannot carry. Status rides the
// same liveness probe every other sandbox route uses.
func (h *handler) sandboxDetail(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	status := "off"
	if h.svc.instanceRunning(h.svc.paths(sb).Dir) {
		status = "on"
	}
	writeJSON(w, http.StatusOK, sandboxDetailView{
		ID:           sb.ID,
		Name:         sb.Name,
		Status:       status,
		Agent:        sb.Settings.Agent,
		AgentWebPort: sb.Ports.AgentWeb,
		Settings:     sb.Settings,
	})
}

func (h *handler) startSandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	j := queueJob(w, h.svc.jobs, "start", sb.ID, func(j *jobs.Job) error {
		return h.svc.runJob(sb, j, false)
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}

func (h *handler) stopSandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	p := h.svc.paths(sb)
	j := queueJob(w, h.svc.jobs, "stop", sb.ID, func(j *jobs.Job) error {
		j.AppendStep("Stopping VM")
		err := h.svc.stop(sb, p, j.Log)
		h.svc.stopWebIfIdle(j.Log)
		if err != nil {
			return err
		}
		j.AppendStep("Stopped")
		return nil
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}

func (h *handler) restartSandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	j := queueJob(w, h.svc.jobs, "restart", sb.ID, func(j *jobs.Job) error {
		return h.svc.runJob(sb, j, true)
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}

func (h *handler) resetSandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	var body struct {
		BackupFirst bool `json:"backupFirst"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	p := h.svc.paths(sb)
	j := queueJob(w, h.svc.jobs, "reset", sb.ID, func(j *jobs.Job) error {
		// Order mirrors orchestrator Reset: the home backup runs FIRST,
		// while the VM is still up (SSH needs a live guest), and a failed
		// backup aborts before anything is destroyed.
		if body.BackupFirst {
			j.AppendStep("Backing up agent home")
		}
		j.AppendStep("Stopping VM")
		err := h.svc.reset(sb, p, body.BackupFirst, j.Log)
		h.svc.stopWebIfIdle(j.Log)
		if err != nil {
			return err
		}
		j.AppendStep("Clean state restored")
		return nil
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}

func (h *handler) deleteSandbox(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	var body struct {
		Purge bool `json:"purge"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	j := queueJob(w, h.svc.jobs, "delete", sb.ID, func(j *jobs.Job) error {
		j.AppendStep("Deleting sandbox")
		err := h.svc.deleteSandbox(sb, h.svc.reg, !body.Purge, h.svc.paths(sb))
		h.svc.stopWebIfIdle(j.Log)
		if err != nil {
			return err
		}
		j.AppendStep("Sandbox deleted")
		return nil
	})
	if j == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "purgeFolder": body.Purge, "job": j.Snapshot()})
}

func (h *handler) rotatePassword(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	var body struct {
		Which string `json:"which"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	if body.Which != "" && body.Which != "agent" {
		WriteError(w, http.StatusBadRequest, "invalid_which", "Only the active agent password can be rotated.")
		return
	}
	p := h.svc.paths(sb)
	// The restart uses the same Stop+Run job as a settings bounce, so the new
	// secret is installed by the Start* hook. Writing it inside the job keeps
	// a 409 from rotating the password. Nothing here echoes the secret.
	j := queueJob(w, h.svc.jobs, "rotate-password", sb.ID, func(j *jobs.Job) error {
		env, err := h.svc.loadEnv(p.EnvFile)
		if err != nil {
			return err
		}
		if sb.Settings.Agent == "hermes" {
			env.HermesPassword = h.svc.randomSecret()
		} else {
			env.OpenCodePassword = h.svc.randomSecret()
		}
		if err := h.svc.writeEnv(p.EnvFile, env); err != nil {
			return err
		}
		return h.svc.runJob(sb, j, true)
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}

func (h *handler) password(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	env, err := h.svc.loadEnv(h.svc.paths(sb).EnvFile)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "settings_error", err)
		return
	}
	secret := env.OpenCodePassword
	if sb.Settings.Agent == "hermes" {
		secret = env.HermesPassword
	}
	writeJSON(w, http.StatusOK, map[string]string{"password": secret})
}

type patchSettingsRequest struct {
	Agent       *string                   `json:"agent"`
	Model       *string                   `json:"model"`
	Context     *int                      `json:"context"`
	Memory      *string                   `json:"memory"`
	NetworkMode *string                   `json:"networkMode"`
	Domains     *[]string                 `json:"domains"`
	WorkdirRO   *bool                     `json:"workdirRO"`
	Addons      *map[string]sandbox.Addon `json:"addons"`
}

// patchSettings persists first, then bounces only if this instance is live.
func (h *handler) patchSettings(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	var body patchSettingsRequest
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	bounce := false
	settings := sb.Settings
	if body.Agent != nil {
		settings.Agent = *body.Agent
		bounce = true
	}
	if body.Model != nil {
		settings.Model = *body.Model
		bounce = true
	}
	if body.Context != nil {
		settings.ContextSize = *body.Context
		bounce = true
	}
	if body.Memory != nil {
		settings.Memory = *body.Memory
		bounce = true
	}
	if body.NetworkMode != nil {
		settings.NetworkMode = *body.NetworkMode
		bounce = true
	}
	if body.Domains != nil {
		settings.Domains = *body.Domains
		bounce = true
	}
	if body.WorkdirRO != nil {
		settings.WorkdirRO = *body.WorkdirRO
		bounce = true
	}
	if body.Addons != nil {
		// The docker row deliberately never bounces: add-on selection
		// only takes effect at the next boot (the sync step inside Run).
		// The web row is the exception (2026-12-02 amendment): it is a
		// per-sandbox safety kill-switch, and the bounce ladder below
		// restarts a live instance whenever the row's (Enabled, Provider)
		// tuple changes (webRowChanged) so off stops browsing now and on
		// configures now.
		settings.Addons = *body.Addons
	}
	if settings.Model == "" {
		settings.Model = "code"
	}
	if code, message := validateSettings(settings); code != "" {
		WriteError(w, http.StatusBadRequest, code, message)
		return
	}
	// Re-union the provider hosts after the merge, before either persist
	// path, so no write can drop them (see ensureWebDomains). Two bounce
	// triggers, both against the STORED settings (sb.Settings is still the
	// old value here): the merge actually added whitelist entries this
	// patch did not spell out (domainsGrew — the changed whitelist must
	// reach the live proxy/firewall), or the web add-on row's Enabled bit
	// or Provider value changed (webRowChanged — the kill-switch bounce).
	// Neither fires means the write stays bounce-free.
	ensureWebDomains(&settings)
	if domainsGrew(sb.Settings.Domains, settings.Domains) || webRowChanged(sb.Settings.Addons, settings.Addons) {
		bounce = true
	}
	if !bounce || !h.svc.instanceRunning(h.svc.paths(sb).Dir) {
		// No restart, so no job lock to serialize against.
		sb.Settings = settings
		if err := h.svc.reg.Update(sb); err != nil {
			writeErr(w, http.StatusInternalServerError, "registry_error", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"restart": false})
		return
	}
	j := queueJob(w, h.svc.jobs, "restart", sb.ID, func(j *jobs.Job) error {
		// Persist only after the lock is held: a 409 leaves settings untouched.
		sb.Settings = settings
		if err := h.svc.reg.Update(sb); err != nil {
			return err
		}
		return h.svc.runJob(sb, j, true)
	})
	if j == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restart": true, "job": j.Snapshot()})
}

func (h *handler) homeBackups(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	matches, err := filepath.Glob(filepath.Join(h.svc.paths(sb).HomeBackups, "*.tar.gz"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "backup_list", err)
		return
	}
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	names := make([]string, 0, len(matches))
	for _, path := range matches {
		names = append(names, filepath.Base(path))
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": names})
}

// restoreHome refuses a live sandbox (SSH cannot reach a stopped guest the
// other way around either). For a stopped one the job briefly boots the VM
// without an agent — full network composition, WaitSSH included — installs the
// archive with CopyToVM, extracts it with a quiet Exec, then stops the VM so
// the sandbox is left exactly as the user left it.
func (h *handler) restoreHome(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	var body struct {
		File string `json:"file"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	if body.File == "" {
		WriteError(w, http.StatusBadRequest, "bad_request", "Choose a backup file to restore.")
		return
	}
	p := h.svc.paths(sb)
	if h.svc.instanceRunning(p.Dir) {
		WriteError(w, http.StatusConflict, "sandbox_running", "Stop the sandbox before restoring.")
		return
	}
	j := queueJob(w, h.svc.jobs, "restore", sb.ID, func(j *jobs.Job) error {
		j.AppendStep("Booting temporary VM")
		// Same gated boot path as every other VM start: bootMu held and the
		// memory budget evaluated against the live set (other sandboxes may
		// run while this one is stopped — only its own liveness was refused
		// above). No agent: the restored home supplies it on the next normal
		// start. Run includes WaitSSH.
		if err := h.svc.runJobForRestore(sb, j); err != nil {
			return err
		}
		booted := true
		defer func() {
			if booted { // never leave a temporary VM running after a failure
				_ = h.svc.stop(sb, p, j.Log)
				h.svc.stopWebIfIdle(j.Log)
			}
		}()
		j.AppendStep("Installing home backup")
		r, err := h.svc.runner(sb, p, j.Log)
		if err != nil {
			return err
		}
		if err := h.svc.restoreInto(r, p, body.File); err != nil {
			return err
		}
		j.AppendStep("Extracted home backup")
		j.AppendStep("Stopping temporary VM")
		if err := h.svc.stop(sb, p, j.Log); err != nil {
			return err
		}
		h.svc.stopWebIfIdle(j.Log)
		booted = false
		j.AppendStep("Sandbox left stopped")
		return nil
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}

func (h *handler) getJob(w http.ResponseWriter, r *http.Request) {
	j, ok := h.svc.jobs.Get(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "not_found", "Job not found")
		return
	}
	writeJSON(w, http.StatusOK, j.Snapshot())
}

// jobEvents streams one `data: <snapshot>` frame per update and a terminal
// `event: done` frame. It never blocks the manager (Subscribe drops stale
// frames for slow readers) and stops when the client disconnects.
func (h *handler) jobEvents(w http.ResponseWriter, r *http.Request) {
	j, ok := h.svc.jobs.Get(r.PathValue("id"))
	if !ok {
		WriteError(w, http.StatusNotFound, "not_found", "Job not found")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		WriteError(w, http.StatusInternalServerError, "sse_unavailable", "Streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	ch, cancel := h.svc.jobs.Subscribe(j.ID)
	defer cancel()
	for {
		select {
		case raw, open := <-ch:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
			flusher.Flush()
			var snap jobs.Snapshot
			if json.Unmarshal([]byte(raw), &snap) == nil && snap.Status != jobs.StatusRunning {
				_, _ = fmt.Fprintf(w, "event: done\ndata: %s\n\n", raw)
				flusher.Flush()
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}
