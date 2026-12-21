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
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/hostdocker"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	asbnet "github.com/adiffpirate/agent-sandbox/internal/net"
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
	// lanIP resolves the host's LAN address for the injected notice section;
	// a field so tests can pin it deterministically.
	lanIP func() string
	// web is the daemon-wide web container manager (orchestrator.WebServices,
	// ruling R8: exactly one, threaded from Deps). nil = no web pipe support.
	web orchestrator.WebServices
	// webBootInFlight reads the orchestrator's in-flight web-boot counter
	// (the reap-race guard); a seam so unit tests can stage the race.
	webBootInFlight func() bool
	// agentProxies is the daemon's agent-proxy manager (Deps.AgentProxies):
	// createSandbox binds the sandbox's session-gated listener through it,
	// the delete job releases it, and the settings PATCH rebuilds it when the
	// agent really switches (the listener captures the agent at bind time).
	// Nil means no proxy — every call is a tolerated no-op, which is what the
	// unit tests run with.
	//
	// Listeners deliberately OUTLIVE the VM: stop, reset, a plain restart,
	// the golden rebuild's stopAll and backup/restore's temporary boots
	// never touch them, so a stopped box keeps its gate up (401 without the
	// household cookie, 502 once the guest is gone) and a rebuild or
	// restore never has to re-bind. Only delete releases a listener for
	// good; a real agent switch releases and immediately re-binds it
	// (rebuildAgentProxy).
	agentProxies AgentProxyManager
}

func newSandboxService(deps Deps) *sandboxService {
	mgr := deps.Jobs
	if mgr == nil {
		mgr = jobs.NewManager()
	}
	s := &sandboxService{
		cfg: deps.Cfg, reg: deps.Reg, stateDir: deps.StateDir, jobs: mgr,
		agentProxies: deps.AgentProxies,
		run:          orchestrator.Run,
		stop:         orchestrator.Stop,
		reset:        orchestrator.Reset,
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
		lanIP:           asbnet.LANIP,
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
		// The instruction file is rendered here so the injected mapping
		// section carries this box's resolved forwards, the LAN toggle, and
		// the host address the daemon sees — the guest agent quotes it to
		// the user instead of guessing.
		notice := guest.NoticeContext{
			Forwards: sandbox.ForwardHostPorts(ports, sb.Settings.Forwards),
			LAN:      sb.Settings.ForwardsLAN,
			LANIP:    s.lanIP(),
			User:     sb.Settings.Instructions,
		}
		switch sb.Settings.Agent {
		case "hermes":
			return guest.StartHermes(r, ports, sb.Settings.Model, e, sb.Settings.Addons["web"], notice)
		default:
			return guest.StartOpenCode(r, ports, sb.Settings.Model, sb.Settings.ContextSize, e, sb.Settings.Addons["web"], notice)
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
		// demand. Each counted VM is charged a 2 GB baseline, not its
		// configured 4G/8G ceiling (see orchestrator.CanStart). The web
		// pipe's shared containers (steady RSS ~512 MB at their expected
		// sizes; the 512+256+384 MB --memory caps stay the containers' own
		// limits) come off the same budget ONLY when this boot faces them
		// cold — with a running web box they are already up and their RSS is
		// already out of MemAvailable.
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
// pipe's three pinned containers. It is deliberately NOT the sum of their
// --memory caps (512+256+384=1152 MB — those caps stay as the containers' own
// hard limits): it is their EXPECTED STEADY RSS, ~512 MB (searxng ~400 +
// tor ~60 + reader ~30). Charging the caps would refuse boots the host can
// actually afford; charging nothing would boot a VM over the containers'
// real footprint. One reservation covers every web box — the containers are
// host-global.
const webContainerReserveMB = 512

// webReserveNeeded reports whether the boot budget must carry the web
// containers: only when the starting sandbox has the web add-on on AND no
// RUNNING (pidfile-alive) sandbox has it. A running web box means the
// containers are already up — their RSS is already spent out of
// MemAvailable, so paying the reserve again would double-charge the same
// megabytes (and the last-web-box stop reap guarantees a non-running web
// row really does face cold containers).
func webReserveNeeded(starting *sandbox.Sandbox, running []*sandbox.Sandbox) bool {
	if starting == nil || !starting.Settings.Addons["web"].Enabled {
		return false
	}
	for _, sb := range running {
		if sb != nil && sb.Settings.Addons["web"].Enabled {
			return false
		}
	}
	return true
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
	return "", ""
}

// maxForwards caps the declared list; the 20000+slot*10 family has ten
// positions per slot and the headroom is deliberate.
const maxForwards = 8

// validateForwards refuses anything the boot could not wire honestly: ports
// outside 1024-65535, duplicates, the web pipe's fixed 8444 endpoint, and
// the box's OWN agent port (slot-dependent: ports.AgentVM, not a literal
// 19090 — another slot's agent port is not this box's service). It is called
// from the settings PATCH only: the create route carries no forwards, so
// there is nothing there to refuse.
func validateForwards(forwards []int, ports sandbox.Ports) (string, string) {
	if len(forwards) > maxForwards {
		return "invalid_forwards", fmt.Sprintf("At most %d port forwards per sandbox.", maxForwards)
	}
	seen := map[int]bool{}
	for _, port := range forwards {
		if port < 1024 || port > 65535 {
			return "invalid_forwards", fmt.Sprintf("Port %d is out of range: forwarded ports must be between 1024 and 65535.", port)
		}
		if seen[port] {
			return "invalid_forwards", fmt.Sprintf("Port %d is listed twice.", port)
		}
		seen[port] = true
		if port == 8444 {
			return "invalid_forwards", "Port 8444 is reserved by the sandbox's web pipe."
		}
		if port == ports.AgentVM {
			return "invalid_forwards", fmt.Sprintf("Port %d is this sandbox's own agent port.", port)
		}
	}
	return "", ""
}

// maxInstructionsRunes bounds the operator's global instruction text: it
// rides into every boot's instruction file, so it is guidance, not an essay.
const maxInstructionsRunes = 8000

// validateInstructions refuses only the length cap; the text itself is the
// operator's prompt for their own sandbox's agent and is stored verbatim
// (guest.RenderNotice trims it at render time). Create carries no
// instructions (as with forwards), so this refusal lives on the settings
// PATCH only.
func validateInstructions(instructions string) (string, string) {
	if len([]rune(instructions)) > maxInstructionsRunes {
		return "invalid_instructions", fmt.Sprintf("Global instructions are limited to %d characters.", maxInstructionsRunes)
	}
	return "", ""
}

// knownAddons are the add-ons this daemon understands; the settings API
// refuses anything else so a typo can never look like a saved success.
// The web add-on is legal in EVERY network mode (partner ruling): the host
// web pipe it enables is the sandbox's own exit path, gated per fetch by
// the webpipe app itself, not by the sandbox's whitelist.
var knownAddons = map[string]bool{"docker": true, "web": true}

// quoteList renders names as a deterministic quoted "a", "b" and "c" run
// for the validation messages.
func quoteList(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = `"` + name + `"`
	}
	switch len(quoted) {
	case 0:
		return ""
	case 1:
		return quoted[0]
	default:
		return strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
	}
}

// addOnNames quotes the known add-on names for a validation message,
// sorted so the offered list is deterministic like validateAddons' walk.
func addOnNames() string {
	names := make([]string, 0, len(knownAddons))
	for name := range knownAddons {
		names = append(names, name)
	}
	sort.Strings(names)
	return quoteList(names)
}

// validateAddons checks the add-on selection with the route's bad_request
// code style: known names only, image names through the same guard the
// docker routes use, no images parked on a disabled add-on, and no images
// at all on the provider-free web add-on. Map iteration is sorted so the
// reported offender is deterministic.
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
			// Web is the {enabled} bit and nothing else: images are a
			// docker-only concept.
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

// webRowChanged reports whether a settings write flips the web add-on
// row's Enabled bit against the stored settings — the amended bounce rule:
// web browse is a per-sandbox safety kill-switch, so a LIVE sandbox must
// restart (in both directions) for "off" to stop browsing now (the per-slot
// pipe listener, the 8444 guestfwd and the guest artifacts all come down
// with the boot) and "on" to wire the pipe now. A missing row reads as the
// zero value, so adding or dropping the row counts exactly when the bit
// flips; images are a docker-only concept (validateAddons refuses them on
// web), so they never factor in. Docker rows keep the never-bounce rule.
func webRowChanged(before, after map[string]sandbox.Addon) bool {
	b, a := before["web"], after["web"]
	return b.Enabled != a.Enabled
}

// createSandbox handles POST /api/sandboxes and returns the sandbox plus a
// "create" job that runs the VM in the background.
func (h *handler) createSandbox(w http.ResponseWriter, r *http.Request) {
	var body createSandboxRequest
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	// The context window is resolved dynamically: an explicit manual value
	// from the request wins, else the model server's published window is
	// detected, else defaultContextSize. The old hardcoded 124000 is gone —
	// it silently capped every OpenCode sandbox regardless of the model.
	model := orDefault(body.Model, "code")
	cfg := h.srv.cfg
	if cfg == nil {
		cfg = h.deps.Cfg
	}
	contextSize := resolveContextSize(r.Context(), cfg, model, body.Context)
	settings := sandbox.Settings{
		Agent:       orDefault(body.Agent, "opencode"),
		Model:       model,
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
	folderCreated := false
	if _, err := os.Lstat(folder); os.IsNotExist(err) {
		folderCreated = true
	}
	if err := os.MkdirAll(folder, 0700); err != nil {
		_ = h.svc.reg.Remove(sb.ID) // rollback (TRIVIAL-1)
		writeErr(w, http.StatusInternalServerError, "folder_error", err)
		return
	}
	// The agent listener is bound BEFORE the boot job is queued: a box whose
	// agent port cannot be bound must not boot at all, and a job that could
	// not be queued must not leave a bound listener with no registry record.
	// Both failure paths run undoCreate, so the registry never keeps an orphan.
	proxyBound := false
	if h.svc.agentProxies != nil {
		if err := h.svc.agentProxies.Add(sb); err != nil {
			h.svc.undoCreate(sb, folder, folderCreated, false)
			writeErr(w, http.StatusInternalServerError, "agent_proxy_error", err)
			return
		}
		proxyBound = true
	}
	j := queueJob(w, h.svc.jobs, "create", sb.ID, func(j *jobs.Job) error {
		j.Log("Creating sandbox " + sb.Name)
		return h.svc.runJob(sb, j, false)
	})
	if j == nil {
		// The job could not be queued (the global rebuild job holds the
		// control plane, or the store refused): nothing this request created
		// may survive — not the listener, not the record, not the folder.
		h.svc.undoCreate(sb, folder, folderCreated, proxyBound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb, "job": j.Snapshot()})
}

// undoCreate rolls back a create that failed after the registry record was
// written: the registry entry goes first (a half-created sandbox is worse than
// none), then the listener if this request bound one, then the folder — and
// only the folder THIS request created, and only while it is empty (os.Remove
// refuses a non-empty directory, so a folder that already existed or gained
// content is never destroyed).
func (s *sandboxService) undoCreate(sb *sandbox.Sandbox, folder string, folderCreated, proxyBound bool) {
	_ = s.reg.Remove(sb.ID)
	if proxyBound && s.agentProxies != nil {
		s.agentProxies.Remove(sb.ID)
	}
	if folderCreated {
		_ = os.Remove(folder)
	}
}

// releaseAgentProxy drops one sandbox's agent listener. Nil manager = no-op.
func (s *sandboxService) releaseAgentProxy(id string) {
	if s.agentProxies != nil {
		s.agentProxies.Remove(id)
	}
}

// rebuildAgentProxy swaps one sandbox's agent listener so it serves the
// sandbox's CURRENT settings. The listener's agent is captured at bind time
// (agentproxy.Manager.Add), and Add is idempotent per ID+port, so a real
// agent switch needs a full rebuild: the old listener is released first
// (Remove also frees the port for the rebind), then the updated record is
// bound. An Add failure is returned to the caller — the stale listener stays
// released, so no wrong-agent handler keeps serving (fail closed); the next
// daemon-start Sync rebinds. Nil manager = tolerated no-op, like every other
// seam call.
func (s *sandboxService) rebuildAgentProxy(sb *sandbox.Sandbox) error {
	if s.agentProxies == nil {
		return nil
	}
	s.agentProxies.Remove(sb.ID)
	return s.agentProxies.Add(sb)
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
	// ForwardPorts resolves the settings' declared guest ports onto the
	// slot's reserved host family, server-side: the panel displays these
	// and never re-derives the family formula itself.
	ForwardPorts []sandbox.ForwardPort `json:"forwardPorts"`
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
		ForwardPorts: sandbox.ForwardHostPorts(sb.Ports, sb.Settings.Forwards),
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
			// The sandbox is still registered, so its session-gated listener
			// stays up for the retry: a failed delete must not open the box.
			return err
		}
		// Delete is the ONLY lifecycle event that releases the listener:
		// orchestrator.Delete has unregistered the sandbox, and every other
		// teardown path (stop/reset/restart/rebuild/backup/restore) keeps the
		// gate standing on purpose.
		h.svc.releaseAgentProxy(sb.ID)
		j.AppendStep("Sandbox deleted")
		return nil
	})
	if j == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "purgeFolder": body.Purge, "job": j.Snapshot()})
}

// validAgentPassword is deliberately permissive: the operator owns the
// password policy. The only refusal the channel forces is a line break —
// every env file in the path (the host settings file, the systemd
// EnvironmentFile) is line-based, and a newline would corrupt the file
// rather than install a different secret. Everything else round-trips
// byte-for-byte: the host settings file stores an asb64: marker form and the
// guest env file is systemd-quoted (sandbox.SystemdEnvValue), so quotes,
// backslashes, spaces and UTF-8 install exactly as typed.
func validAgentPassword(s string) bool {
	return !strings.ContainsAny(s, "\n\r")
}

func (h *handler) rotatePassword(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	var body struct {
		Which    string `json:"which"`
		Password string `json:"password"`
	}
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	if body.Which != "" && body.Which != "agent" {
		WriteError(w, http.StatusBadRequest, "invalid_which", "Only the active agent password can be rotated.")
		return
	}
	if body.Password != "" && !validAgentPassword(body.Password) {
		WriteError(w, http.StatusBadRequest, "invalid_password",
			"The password cannot contain line breaks: every env file that installs it is line-based.")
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
		// An operator-chosen password rides verbatim; absent, the rotation
		// generates one. Both land in the same env field the Start* hook
		// installs, so boot and bounce never disagree about the secret.
		secret := body.Password
		if secret == "" {
			secret = h.svc.randomSecret()
		}
		if sb.Settings.Agent == "hermes" {
			env.HermesPassword = secret
		} else {
			env.OpenCodePassword = secret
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

// sandboxNotice handles GET /api/sandboxes/{id}/notice: the FIXED part of the
// instruction file this box's agent receives — the standing notice plus the
// injected mapping section, rendered with this box's resolved forwards, LAN
// toggle and the host address the daemon sees. The operator's editable part
// is deliberately absent: the modal shows it in the textarea. The notice
// carries only the host LAN address and port mappings — no secrets.
func (h *handler) sandboxNotice(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	notice := guest.RenderNotice(guest.NoticeContext{
		Forwards: sandbox.ForwardHostPorts(sb.Ports, sb.Settings.Forwards),
		LAN:      sb.Settings.ForwardsLAN,
		LANIP:    h.svc.lanIP(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"notice": notice})
}

type patchSettingsRequest struct {
	Agent        *string                   `json:"agent"`
	Model        *string                   `json:"model"`
	Context      *int                      `json:"context"`
	Memory       *string                   `json:"memory"`
	NetworkMode  *string                   `json:"networkMode"`
	Domains      *[]string                 `json:"domains"`
	Forwards     *[]int                    `json:"forwards"`
	ForwardsLAN  *bool                     `json:"forwardsLAN"`
	Instructions *string                   `json:"instructions"`
	WorkdirRO    *bool                     `json:"workdirRO"`
	Addons       *map[string]sandbox.Addon `json:"addons"`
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
	agentChanged := false
	settings := sb.Settings
	if body.Agent != nil {
		settings.Agent = *body.Agent
		bounce = true
		// The agent listener captures the agent AT BIND TIME, so only a REAL
		// switch (a value that differs from the stored agent) rebuilds the
		// listener through the create/delete seam; re-saving the same agent
		// never churns it.
		agentChanged = *body.Agent != sb.Settings.Agent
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
	if body.Forwards != nil {
		// The netdev forward table is frozen at boot, so a CHANGED list
		// rides the bounce ladder; an unchanged save never restarts a live
		// box (the web-row precedent).
		if !slices.Equal(settings.Forwards, *body.Forwards) {
			bounce = true
		}
		settings.Forwards = *body.Forwards
	}
	if body.ForwardsLAN != nil {
		// The LAN toggle changes the netdev bind address, which is frozen
		// at boot: a flipped toggle rides the same changed-only ladder as
		// the list itself.
		if settings.ForwardsLAN != *body.ForwardsLAN {
			bounce = true
		}
		settings.ForwardsLAN = *body.ForwardsLAN
	}
	if body.Instructions != nil {
		// The instruction file installs at agent start, so a CHANGED text
		// rides the same changed-only ladder; an unchanged save never
		// restarts a live box. The setting stores the operator's editable
		// part verbatim: the fixed part (and the injected mapping) renders
		// server-side at boot, so there is nothing to keep in sync.
		if settings.Instructions != *body.Instructions {
			bounce = true
		}
		settings.Instructions = *body.Instructions
	}
	if body.Addons != nil {
		// The docker row deliberately never bounces: add-on selection
		// only takes effect at the next boot (the sync step inside Run).
		// The web row is the exception (2026-12-02 amendment): it is a
		// per-sandbox safety kill-switch, and the bounce ladder below
		// restarts a live instance whenever the row's Enabled bit
		// changes (webRowChanged) — web is {enabled} only, so the toggle
		// is the whole row. Off-means-off is complete: the per-slot
		// webpipe listener, the 8444 guestfwd and the guest web artifacts
		// all ride the restart, so a bounced-off box cannot browse and a
		// bounced-on box has the pipe wired now.
		settings.Addons = *body.Addons
	}
	if settings.Model == "" {
		settings.Model = "code"
	}
	if code, message := validateSettings(settings); code != "" {
		WriteError(w, http.StatusBadRequest, code, message)
		return
	}
	if code, message := validateForwards(settings.Forwards, sb.Ports); code != "" {
		WriteError(w, http.StatusBadRequest, code, message)
		return
	}
	if code, message := validateInstructions(settings.Instructions); code != "" {
		WriteError(w, http.StatusBadRequest, code, message)
		return
	}
	// The one row-level bounce trigger, checked against the STORED
	// settings (sb.Settings is still the old value here): the web add-on
	// row's Enabled bit flipped (webRowChanged — the kill-switch bounce).
	// There is no merge left to grow the whitelist (no provider hosts),
	// so a whitelist edit reaches the live proxy only through its own
	// bounce above. No trigger fires means the write stays bounce-free.
	if webRowChanged(sb.Settings.Addons, settings.Addons) {
		bounce = true
	}
	if !bounce || !h.svc.instanceRunning(h.svc.paths(sb).Dir) {
		// No restart, so no job lock to serialize against.
		sb.Settings = settings
		if err := h.svc.reg.Update(sb); err != nil {
			writeErr(w, http.StatusInternalServerError, "registry_error", err)
			return
		}
		if agentChanged {
			// Rebuild the listener so it serves the new agent. A bind
			// failure is an honest 500 (consistent with create): the stale
			// listener is already released — no wrong-agent handler keeps
			// serving — and the next daemon-start Sync rebinds.
			if err := h.svc.rebuildAgentProxy(sb); err != nil {
				writeErr(w, http.StatusInternalServerError, "agent_proxy_error", err)
				return
			}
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
		if agentChanged {
			// Rebuild inside the job: serialized with the bounce and after
			// the new settings are persisted, so the new listener serves the
			// new agent. A failed Add fails the job honestly — the stale
			// listener stays released and the VM is not bounced.
			if err := h.svc.rebuildAgentProxy(sb); err != nil {
				return err
			}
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
