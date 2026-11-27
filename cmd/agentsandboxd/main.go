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
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/api"
	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// allowAll is the permissive authentication placeholder for this task; Task 5
// replaces it with the real session middleware.
type allowAll struct{}

func (allowAll) Wrap(next http.Handler) http.Handler { return next }

func defaultStateDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".local", "share", "agent-sandbox")
	}
	return filepath.Join(home, ".local", "share", "agent-sandbox")
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "agentsandboxd:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] != "serve" {
		return errors.New("usage: agentsandboxd serve [--state DIR] [--panel-port N]")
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

	srv := &http.Server{
		Addr:              fmt.Sprintf("0.0.0.0:%d", cfg.PanelPort),
		Handler:           api.NewHandler(api.Deps{Cfg: cfg, Reg: reg, StateDir: *stateDir, Auth: allowAll{}}),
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
