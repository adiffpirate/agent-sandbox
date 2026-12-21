// Command agentsandboxd serves the appliance control plane over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/agentproxy"
	"github.com/adiffpirate/agent-sandbox/internal/api"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/monitor"
	"github.com/adiffpirate/agent-sandbox/internal/orchestrator"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
	"github.com/adiffpirate/agent-sandbox/internal/webui"
)

// version is the single ldflag seam for release builds:
// -ldflags "-X main.version=vX.Y.Z" (wired by the release pipeline, Plan C
// Task 9). main() copies it into internal/api for diagnostics on every
// start; nothing stamps internal/api.Version itself (see api/version.go).
var version = "dev"

// monitorInterval is the resource-sampler cadence as a duration string.
// Production uses the 10s default; the browser acceptance harness links a
// longer interval so seeded monitoring history stays the latest sample while
// the panel's own poll is still exercised.
var monitorInterval = "10s"

// newRootHandler assembles the panel wiring: the authenticated API keeps the
// "/api/" subtree (its own middleware wraps auth around the API mux), and
// everything else falls through to the embedded web panel. Go's ServeMux
// matches the most specific pattern, so registering the API at "/api/" and
// the panel at "/" keeps /api/... authenticated no matter the registration
// order, and the panel can never answer an /api/ request.
func newRootHandler(deps api.Deps) http.Handler {
	root := http.NewServeMux()
	root.Handle("/api/", api.NewHandler(deps))
	webui.Mount(root)
	return root
}

func defaultStateDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".local", "share", "agent-sandbox")
	}
	return filepath.Join(home, ".local", "share", "agent-sandbox")
}

// daemonLogf is the daemon's stderr logger: every line goes out with the
// "agentsandboxd:" prefix. Nothing it carries is a secret — the manager's own
// lines name ports, sandbox IDs and agents, never credentials or tokens.
func daemonLogf() func(string) {
	return func(s string) { fmt.Fprintln(os.Stderr, "agentsandboxd:", s) }
}

// retireLegacyAgentFrontends is the startup retirement seam (task 1.9): a
// daemon restart — including the self-update's unit restart — must retire any
// legacy haproxy that still publishes the raw agent frontend BEFORE the proxy
// manager syncs and the panel serves. Tests substitute it to pin the ordering
// without a legacy process; production is the orchestrator's real migration.
var retireLegacyAgentFrontends = orchestrator.RetireLegacyAgentFrontends

// startAgentProxies builds the daemon's agent-proxy manager over the loaded
// state and reconciles it with the registry before the panel is served: every
// registered sandbox gets its session-gated listener on its AgentWeb port.
// Sync is fail-soft per sandbox — a port that cannot be bound is logged and
// reported, while the rest still bind and the daemon keeps serving; startup
// never aborts on a bind failure. The returned manager is never nil and must
// be closed by the caller (see shutdownDaemon).
func startAgentProxies(stateDir string, cfg *config.ServerConfig, sessions *api.Sessions, reg *sandbox.Registry, logf func(string)) *agentproxy.Manager {
	proxies := agentproxy.NewManager(agentproxy.Config{
		StateDir:   stateDir,
		PanelPort:  cfg.PanelPort,
		CookieName: api.SessionCookieName,
		Sessions:   sessions,
		Logf:       logf,
	})
	registered := reg.List()
	if errs := proxies.Sync(registered); len(errs) > 0 {
		// The manager already logged each bind error; this is the one honest
		// summary line so an operator sees the count without reading stderr.
		logf(fmt.Sprintf("agent proxy: %d of %d sandbox listener(s) failed to bind", len(errs), len(registered)))
	}
	return proxies
}

// newPanelServer builds the panel's HTTP server with the production timeout
// contract: a capped header read bounds the Slowloris window on a listener
// that parses request headers before auth, and NO WriteTimeout — the panel
// streams SSE job events and serves long-running job polls, which a write
// deadline would cut off mid-stream.
func newPanelServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
}

// shutdownDaemon is the daemon's graceful shutdown: the agent proxies close
// FIRST, then the panel drains. Manager.Close cancels each listener's request
// context before its bounded ~2s wait, so an open SSE agent stream unblocks
// promptly instead of riding the panel's full budget; the panel then finishes
// its own in-flight requests.
func shutdownDaemon(srv *http.Server, proxies *agentproxy.Manager, timeout time.Duration) error {
	proxies.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return srv.Shutdown(ctx)
}

func main() {
	// Single version seam: stamp only main.version at build time, and
	// propagate it to internal/api here so EVERY subcommand path (serve,
	// diagnostics, update check) sees the same stamp. Never ldflag
	// internal/api.Version directly — this assignment would overwrite it.
	api.Version = version
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "agentsandboxd:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	usage := "usage: agentsandboxd serve [--state DIR] [--panel-port N]   or: agentsandboxd --version"
	if len(args) == 0 {
		return errors.New(usage)
	}
	// --version prints the ldflag build stamp and exits 0. main() has
	// already propagated that stamp to internal/api; install.sh and the
	// release tooling rely on this output.
	if args[0] == "--version" || args[0] == "-version" || args[0] == "version" {
		fmt.Println(version)
		return nil
	}
	if args[0] != "serve" {
		return errors.New(usage)
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	stateDir := fs.String("state", defaultStateDir(), "state directory")
	// Zero means "use the port from config.json"; it is the flag default.
	panelPort := fs.Int("panel-port", 0, "panel listen port (default: config panel_port)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}

	cfg, err := config.Load(filepath.Join(*stateDir, "config.json"))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if *panelPort != 0 {
		cfg.PanelPort = *panelPort
	}
	if cfg.PanelPort < 1 || cfg.PanelPort > 65535 {
		return fmt.Errorf("invalid panel port %d", cfg.PanelPort)
	}

	reg, err := sandbox.Open(*stateDir)
	if err != nil {
		return fmt.Errorf("open registry: %w", err)
	}
	defer reg.Close()

	sessions := api.NewSessions(*stateDir)
	// The agent listeners are owned by this process and outlive the VMs: they
	// are synced with the registry here (before the panel is served) and
	// closed on shutdown. Stop/reset/restart, the golden rebuild and the
	// backup/restore temporary boots never touch them — only the delete job
	// releases one.
	logf := daemonLogf()
	// The resource-history sampler starts before serving and compacts/flushes
	// on shutdown. Its sandbox list is read live from the registry each tick.
	interval := monitor.SampleInterval
	if d, err := time.ParseDuration(monitorInterval); err == nil && d > 0 {
		interval = d
	}
	mon := monitor.New(monitor.Config{
		StateDir:      *stateDir,
		RetentionDays: cfg.MonitoringRetentionDays,
		Interval:      interval,
		Logf:          logf,
		Sandboxes: func() []monitor.SandboxInfo {
			sandboxes := reg.List()
			out := make([]monitor.SandboxInfo, 0, len(sandboxes))
			for _, sb := range sandboxes {
				p := sandbox.PathsFor(*stateDir, sb.ID)
				out = append(out, monitor.SandboxInfo{
					ID:           sb.ID,
					Folder:       sb.Folder,
					SessionImage: p.SessionImage,
					QEMUPID:      p.QEMUPID,
				})
			}
			return out
		},
	})
	mon.Start()
	defer mon.Stop()
	// Fail-closed startup order (task 1.9): retire any legacy haproxy that
	// still publishes the raw agent frontend BEFORE the proxies sync and the
	// panel serves. Any retirement error exits nonzero here — never call Sync
	// and never serve with a possible raw legacy bypass alive.
	if _, errs := retireLegacyAgentFrontends(reg, *stateDir, cfg, logf); len(errs) > 0 {
		ids := make([]string, 0, len(errs))
		for id := range errs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			logf("CRITICAL: legacy haproxy agent frontend retirement failed for sandbox " + id + ": " + errs[id].Error())
		}
		return fmt.Errorf("retire legacy agent frontends: %d sandbox(es) failed (%s); refusing to serve", len(errs), strings.Join(ids, ", "))
	}
	proxies := startAgentProxies(*stateDir, cfg, sessions, reg, logf)
	defer proxies.Close()
	// The ONE host-global web container manager (ruling R8): built here from
	// the server config ports plus the daemon state dir, threaded into every
	// boot through Deps — it is never re-constructed per sandbox.
	web := webservices.New(*stateDir, webservices.Ports{
		Searxng: cfg.SearxngPort,
		Tor:     cfg.TorSocksPort,
		Reader:  cfg.ReaderPort,
	})
	// A daemon restart (including the self-update's unit restart) must not
	// orphan the pipes of running boxes: the web pipe is the ONE per-slot
	// listener that lives inside this process, while qemu, virtiofsd, haproxy
	// and the host proxy are separate processes and survive. Re-arm before
	// serving; RearmWebPipes is fail-soft per box.
	if n := orchestrator.RearmWebPipes(reg, *stateDir, web.Ports(), logf); n > 0 {
		fmt.Fprintf(os.Stderr, "agentsandboxd: re-armed %d web pipe(s) for running sandboxes\n", n)
	}
	srv := newPanelServer(fmt.Sprintf("0.0.0.0:%d", cfg.PanelPort), newRootHandler(api.Deps{
		Cfg:          cfg,
		Reg:          reg,
		StateDir:     *stateDir,
		Sessions:     sessions,
		Auth:         api.NewAuth(sessions, cfg),
		Jobs:         jobs.NewManager(),
		Web:          web,
		AgentProxies: proxies,
		Monitor:      mon,
	}))
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case s := <-sig:
		fmt.Fprintln(os.Stderr, "agentsandboxd: shutting down on", s)
	}

	if err := shutdownDaemon(srv, proxies, 10*time.Second); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
