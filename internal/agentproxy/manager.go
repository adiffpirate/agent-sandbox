package agentproxy

// The Manager owns the per-sandbox agent listeners: one bound TCP listener
// and one fail-closed handler per registered sandbox, fed by a read-only
// credential cache over the instance's .env file. The lifecycle is fail-soft
// in both directions: a sandbox that cannot be validated or bound never
// starts a goroutine, and removing a sandbox cancels its in-flight streams
// and waits for the Serve goroutine before returning, so the port can be
// rebound immediately.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Config is the daemon-wide manager configuration. StateDir is the appliance
// state dir (env files live at sandbox.PathsFor(StateDir, id).EnvFile).
type Config struct {
	StateDir   string
	PanelPort  int
	CookieName string
	Sessions   SessionStore
	Logf       func(string)
}

// Manager is the set of live agent listeners. It is safe for concurrent use.
type Manager struct {
	cfg Config

	mu        sync.Mutex
	listeners map[string]*listener
}

// listener is one bound sandbox agent listener.
type listener struct {
	id     string
	agent  string
	port   int
	srv    *http.Server
	cancel context.CancelFunc
	done   chan struct{} // closed when the Serve goroutine returns
}

// NewManager builds an empty manager. Validation happens per Add: an invalid
// Config or sandbox is refused with a structural error and binds nothing, so
// a bad registration can never half-start a listener.
func NewManager(cfg Config) *Manager {
	return &Manager{cfg: cfg, listeners: make(map[string]*listener)}
}

// Add binds one sandbox's listener on 0.0.0.0:<sb.Ports.AgentWeb>. Every
// validation (manager config, sandbox shape, ports, the constructed upstream
// URL) happens before net.Listen and before any goroutine starts, so a
// rejected sandbox binds nothing and leaks nothing. Add is idempotent for the
// same sandbox ID and port; the same ID on a different port is an error,
// never a silent double-bind. A bind error is returned to the caller — the
// sandbox creation fails closed.
func (m *Manager) Add(sb *sandbox.Sandbox) error {
	if m == nil {
		return errors.New("agentproxy: nil manager")
	}
	if err := validateManagerConfig(m.cfg); err != nil {
		return err
	}
	if err := validateManagerSandbox(sb); err != nil {
		return err
	}
	upstream := fmt.Sprintf("http://127.0.0.1:%d", sb.Ports.AgentVM)
	if err := validateListenerUpstream(upstream, sb.Ports.AgentVM); err != nil {
		return fmt.Errorf("agentproxy: sandbox %s: %w", sb.ID, err)
	}

	m.mu.Lock()
	if existing, ok := m.listeners[sb.ID]; ok {
		port := existing.port
		m.mu.Unlock()
		if port == sb.Ports.AgentWeb {
			return nil // idempotent: same sandbox, same port, already serving
		}
		return fmt.Errorf("agentproxy: sandbox %s already listens on :%d; refusing to move it to :%d",
			sb.ID, port, sb.Ports.AgentWeb)
	}
	// The mutex is held across the bind and the handler construction on
	// purpose: all of it is fast, non-blocking work that never re-enters
	// the manager, and holding it is what keeps two concurrent Adds of the
	// same ID from double-binding.
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", sb.Ports.AgentWeb))
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("agentproxy: sandbox %s: listen :%d: %w", sb.ID, sb.Ports.AgentWeb, err)
	}

	hcfg := HandlerConfig{
		SandboxID:   sb.ID,
		Agent:       sb.Settings.Agent,
		PublicPort:  sb.Ports.AgentWeb,
		UpstreamURL: upstream,
		PanelPort:   m.cfg.PanelPort,
		CookieName:  m.cfg.CookieName,
		Sessions:    m.cfg.Sessions,
		Credentials: m.credentialsFunc(sb),
		Logf:        m.cfg.Logf,
		// The test seams (Transport, LoginBaseURL, Now) stay zero: the
		// production handler is the one the lifecycle pins exercise.
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &listener{
		id:    sb.ID,
		agent: sb.Settings.Agent,
		port:  sb.Ports.AgentWeb,
		srv: &http.Server{
			Handler:     NewHandler(hcfg),
			BaseContext: func(net.Listener) context.Context { return ctx },
			// Pre-auth hygiene: this listener binds 0.0.0.0 and parses
			// request headers before the session gate, so a capped header
			// read bounds the Slowloris window (the repo-wide 10s
			// convention — daemon main, webpipe). ReadTimeout and
			// WriteTimeout deliberately stay zero: they would cut long
			// agent turns and SSE streams (§1.5's ResponseHeaderTimeout: 0
			// rationale). Pinned by TestManagerListenerHeaderTimeouts.
			ReadHeaderTimeout: 10 * time.Second,
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	m.listeners[sb.ID] = l
	m.mu.Unlock()

	go func() {
		defer close(l.done)
		if err := l.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			m.logf("agentproxy: sandbox %s: listener on :%d stopped: %v", l.id, l.port, err)
		}
	}()
	// The success line carries the port, sandbox ID, and agent only — no
	// credentials, no upstream details beyond what the ID already names.
	m.logf("agent proxy listening on :%d for sandbox %s (%s)", l.port, l.id, l.agent)
	return nil
}

// Sync reconciles the listener set with the registered sandbox list: it adds
// listeners for sandboxes not yet bound and removes listeners whose IDs are
// no longer registered. Fail-soft per sandbox — add/bind errors are logged
// and returned keyed by sandbox ID while every other sandbox still binds;
// the daemon keeps serving the panel regardless. A nil or empty list removes
// all listeners. The manager mutex is never held across Add/Remove calls
// (Remove waits for handlers and must not run under the lock).
func (m *Manager) Sync(list []*sandbox.Sandbox) map[string]error {
	errs := make(map[string]error)
	if m == nil {
		return errs
	}
	desired := make(map[string]*sandbox.Sandbox, len(list))
	for _, sb := range list {
		if sb == nil {
			continue
		}
		desired[sb.ID] = sb
	}

	// Snapshot the current IDs; the Add/Remove calls below take the mutex
	// themselves.
	m.mu.Lock()
	current := make([]string, 0, len(m.listeners))
	for id := range m.listeners {
		current = append(current, id)
	}
	m.mu.Unlock()

	for _, id := range current {
		if _, ok := desired[id]; !ok {
			m.Remove(id)
		}
	}
	for _, sb := range list {
		if sb == nil {
			continue
		}
		if err := m.Add(sb); err != nil {
			m.logf("agentproxy: %v", err)
			errs[sb.ID] = err
		}
	}
	return errs
}

// Remove gracefully closes one sandbox's listener and forgets it, so a later
// Add with the same ID can rebind. Unknown IDs are a no-op. The base context
// is cancelled first so in-flight SSE/streaming requests abort promptly,
// then Shutdown gets a bounded ~2s wait, then Close forces the remainder if
// the wait expired, and the Serve goroutine is awaited. Remove never holds
// the manager mutex while waiting, so it cannot deadlock against concurrent
// Add/Sync/Close, and it always returns.
func (m *Manager) Remove(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	l, ok := m.listeners[id]
	if ok {
		delete(m.listeners, id)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	m.closeListener(l)
}

// Close removes every listener. It is idempotent and never hangs.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	all := make([]*listener, 0, len(m.listeners))
	for _, l := range m.listeners {
		all = append(all, l)
	}
	m.listeners = make(map[string]*listener)
	m.mu.Unlock()
	for _, l := range all {
		m.closeListener(l)
	}
}

// closeListener shuts one listener down without holding the manager mutex:
// cancel the base context (every request context derives from it, so an
// in-flight stream aborts instead of holding Shutdown for the full timeout),
// Shutdown with a bounded 2s wait, Close on timeout, then wait for the Serve
// goroutine. Serve returns once the listener is closed, which both Shutdown
// and Close do, so the wait always completes.
func (m *Manager) closeListener(l *listener) {
	l.cancel()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
	err := l.srv.Shutdown(shutdownCtx)
	cancelShutdown()
	if err != nil {
		// Timed out (or the server was already gone): force-close.
		_ = l.srv.Close()
	}
	<-l.done
}

// credentialsFunc builds the read-only credential source for one sandbox:
// the handler calls it per request, and the cache stats the instance's .env
// and re-reads it through sandbox.ReadEnv whenever its mod time or size
// changed. Reads never create or modify the file; any stat/read failure is
// returned as an error, which the handler answers with a fail-closed 502 —
// a stale or missing credential is never forwarded upstream.
func (m *Manager) credentialsFunc(sb *sandbox.Sandbox) func() (Credentials, error) {
	cache := &credCache{path: sandbox.PathsFor(m.cfg.StateDir, sb.ID).EnvFile}
	agent := sb.Settings.Agent
	id := sb.ID
	return func() (Credentials, error) {
		env, err := cache.load()
		if err != nil {
			return Credentials{}, err
		}
		switch agent {
		case agentOpenCode:
			return Credentials{Agent: agentOpenCode, OpenCodePassword: env.OpenCodePassword}, nil
		case agentHermes:
			return Credentials{Agent: agentHermes, HermesPassword: env.HermesPassword}, nil
		default:
			// Unreachable: Add validated the agent before binding.
			return Credentials{}, fmt.Errorf("agentproxy: sandbox %s: unknown agent %q", id, agent)
		}
	}
}

// credCache is the read-only credential cache for one sandbox's env file.
// Both the file's mod time and its size are compared on every load: a
// password rotation rewrites the file, and a same-size rewrite inside one
// filesystem timestamp tick would otherwise slip through a mod-time-only
// check. The stat happens before the read, so a rewrite landing mid-read is
// caught by the next load instead of being cached as current.
type credCache struct {
	path string

	mu     sync.Mutex
	env    *sandbox.Env
	mod    time.Time
	size   int64
	loaded bool
}

// load returns the parsed env, re-reading the file whenever its mod time or
// size changed. Any stat or read error invalidates the cache and is returned
// — the handler fails closed with a 502 instead of forwarding a stale or
// empty credential. The file itself is only ever read, never created or
// rewritten (sandbox.ReadEnv guarantees that).
func (c *credCache) load() (*sandbox.Env, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	info, err := os.Stat(c.path)
	if err != nil {
		c.env, c.loaded = nil, false
		return nil, fmt.Errorf("agentproxy: read agent settings: %w", err)
	}
	if c.loaded && info.ModTime().Equal(c.mod) && info.Size() == c.size {
		return c.env, nil
	}
	env, err := sandbox.ReadEnv(c.path)
	if err != nil {
		c.env, c.loaded = nil, false
		return nil, fmt.Errorf("agentproxy: read agent settings: %w", err)
	}
	c.env = env
	c.mod = info.ModTime()
	c.size = info.Size()
	c.loaded = true
	return env, nil
}

// validateManagerConfig enforces the daemon-wide manager contract before
// anything binds. Errors are structural on purpose: they are logged and
// returned, and must never echo credentials or cookie values.
func validateManagerConfig(cfg Config) error {
	if cfg.Sessions == nil {
		return errors.New("agentproxy: Sessions is nil")
	}
	if cfg.CookieName == "" {
		return errors.New("agentproxy: CookieName is empty")
	}
	if cfg.PanelPort < 1 || cfg.PanelPort > 65535 {
		return fmt.Errorf("agentproxy: PanelPort %d out of range 1..65535", cfg.PanelPort)
	}
	return nil
}

// validateManagerSandbox enforces the per-sandbox contract before anything
// binds: a present, path-safe ID; a known agent; and in-range public and VM
// ports. The ID check is the path-safety lock for the instance directory the
// credential cache derives from it.
func validateManagerSandbox(sb *sandbox.Sandbox) error {
	if sb == nil {
		return errors.New("agentproxy: nil sandbox")
	}
	if !validSandboxID(sb.ID) {
		return fmt.Errorf("agentproxy: sandbox ID %q is empty or path-unsafe", sb.ID)
	}
	if sb.Settings.Agent != agentOpenCode && sb.Settings.Agent != agentHermes {
		return fmt.Errorf("agentproxy: sandbox %s: agent %q must be opencode or hermes", sb.ID, sb.Settings.Agent)
	}
	if sb.Ports.AgentWeb < 1 || sb.Ports.AgentWeb > 65535 {
		return fmt.Errorf("agentproxy: sandbox %s: AgentWeb port %d out of range 1..65535", sb.ID, sb.Ports.AgentWeb)
	}
	if sb.Ports.AgentVM < 1 || sb.Ports.AgentVM > 65535 {
		return fmt.Errorf("agentproxy: sandbox %s: AgentVM port %d out of range 1..65535", sb.ID, sb.Ports.AgentVM)
	}
	return nil
}

// validSandboxID rejects an ID that could escape the instance directory or
// collide with a path: empty, a bare dot, anything containing a path
// separator, or anything containing a ".." component. Registry IDs are
// slug-hex and never trip this; the check is the defense for whatever
// produces the list.
func validSandboxID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	if strings.ContainsAny(id, `/\`) {
		return false
	}
	if strings.Contains(id, "..") {
		return false
	}
	return true
}

// validateListenerUpstream pins the constructed upstream URL to exactly
// http://127.0.0.1:<wantPort>: a bare origin with no userinfo, path, query,
// or fragment. The manager builds the URL itself from the range-checked
// AgentVM port; this is the belt-and-braces parse check that a malformed
// value can never reach the handler.
func validateListenerUpstream(raw string, wantPort int) error {
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return errors.New("upstream URL does not parse")
	}
	if u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("upstream URL must be a bare http origin")
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil || host != "127.0.0.1" {
		return errors.New("upstream host must be exactly 127.0.0.1")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port != wantPort {
		return errors.New("upstream port does not match the sandbox AgentVM port")
	}
	return nil
}

func (m *Manager) logf(format string, args ...any) {
	if m != nil && m.cfg.Logf != nil {
		m.cfg.Logf(fmt.Sprintf(format, args...))
	}
}
