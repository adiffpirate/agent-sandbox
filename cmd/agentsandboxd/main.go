// Command agentsandboxd serves the appliance control plane over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/api"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/webui"
)

// version is the single ldflag seam for release builds:
// -ldflags "-X main.version=vX.Y.Z" (wired by the release pipeline, Plan C
// Task 9). main() copies it into internal/api for diagnostics on every
// start; nothing stamps internal/api.Version itself (see api/version.go).
var version = "dev"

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
	if err := checkWebPipePorts(cfg); err != nil {
		return err
	}

	reg, err := sandbox.Open(*stateDir)
	if err != nil {
		return fmt.Errorf("open registry: %w", err)
	}
	defer reg.Close()

	sessions := api.NewSessions(*stateDir)
	srv := &http.Server{
		Addr: fmt.Sprintf("0.0.0.0:%d", cfg.PanelPort),
		Handler: newRootHandler(api.Deps{
			Cfg:      cfg,
			Reg:      reg,
			StateDir: *stateDir,
			Sessions: sessions,
			Auth:     api.NewAuth(sessions, cfg),
			Jobs:     jobs.NewManager(),
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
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

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

// portInUse mirrors internal/net's probe (it is package-private there): a
// successful TCP connect to loopback means somebody already owns the port.
func portInUse(port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 150*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// checkWebPipePorts refuses boot when a web pipe port is already owned,
// before the panel (and later the containers) start: the pipe publishes
// SearXNG, the Tor SOCKS proxy, and the reader on these host-global
// 127.0.0.1 ports, and a clash surfaces as the same "Port %d already in
// use" family internal/net reports for haproxy and the registry.
func checkWebPipePorts(cfg *config.ServerConfig) error {
	for _, port := range []int{cfg.SearxngPort, cfg.TorSocksPort, cfg.ReaderPort} {
		if portInUse(port) {
			return fmt.Errorf("ERROR: Port %d already in use (the web pipe publishes it)", port)
		}
	}
	return nil
}
