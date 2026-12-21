// Package api serves the appliance's HTTP control plane.
package api

import (
	"encoding/json"
	"net/http"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/monitor"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// Middleware wraps routes with cross-cutting behavior. NewAuth supplies the
// session/CSRF implementation in auth.go.
type Middleware interface {
	Wrap(next http.Handler) http.Handler
}

// AgentProxyManager is the narrow slice of the daemon's agent-proxy manager
// (internal/agentproxy.Manager) the API lifecycle needs. Declaring it here —
// rather than importing internal/agentproxy — is what keeps the api package
// free of the proxy package and lets unit tests inject a fake. A nil
// AgentProxies is a tolerated no-op everywhere (the unit-test default);
// production always supplies the real manager.
type AgentProxyManager interface {
	// Sync reconciles the listener set with the registered sandbox list:
	// listeners are added for new sandboxes and removed for ones the
	// registry no longer holds. Bind failures are reported per sandbox.
	Sync([]*sandbox.Sandbox) map[string]error
	// Add binds one sandbox's session-gated agent listener.
	Add(*sandbox.Sandbox) error
	// Remove releases one sandbox's listener. Unknown IDs are a no-op.
	Remove(id string)
	// Close releases every listener.
	Close()
}

// Deps are the shared dependencies handed to every API route.
type Deps struct {
	Cfg      *config.ServerConfig
	Reg      *sandbox.Registry
	StateDir string
	Auth     Middleware
	Sessions *Sessions
	// Jobs is shared by every route so SSE clients and job creators see the
	// same store. A nil Manager gets one in NewHandler.
	Jobs *jobs.Manager
	// Web is the daemon's ONE host-global web container manager (ruling R8):
	// constructed once at daemon startup from the server config ports plus the
	// daemon state dir and threaded into every boot — never built per
	// sandbox. A nil Web means this daemon cannot run the web pipe.
	Web *webservices.Manager
	// AgentProxies owns the per-sandbox session-gated agent listeners: the
	// create route binds through it, the delete job releases it, and a real
	// agent switch in the settings PATCH rebuilds it (the listener's agent is
	// bind-time state). Nil means this daemon has no proxy; every call is
	// then a tolerated no-op.
	AgentProxies AgentProxyManager
	// Monitor is the daemon's resource-history sampler. Nil is tolerated (the
	// route serves an honest empty/unknown history; unit-test default).
	Monitor *monitor.Monitor
	// service overrides the sandbox service (tests inject hermetic seams).
	service *sandboxService
	// server overrides the server-wide service (tests inject build/diagnostic
	// seams without touching real firmware, SSH or qemu).
	server *serverService
}

// APIError is the error payload carried by every API error response.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorResponse struct {
	Error APIError `json:"error"`
}

// WriteError writes a plain-JSON error response:
// {"error":{"code":"...","message":"..."}}.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorResponse{
		Error: APIError{Code: code, Message: message},
	})
}

type handler struct {
	deps Deps
	svc  *sandboxService
	srv  *serverService
}

// routeBuilder turns the shared dependencies into the handler for one route.
// Later tasks add their routes to the table below.
type routeBuilder func(*handler) http.HandlerFunc

var routes = map[string]routeBuilder{
	"GET /api/state":      func(h *handler) http.HandlerFunc { return h.state },
	"GET /api/health":     func(h *handler) http.HandlerFunc { return h.health },
	"POST /api/session":   func(h *handler) http.HandlerFunc { return h.login },
	"DELETE /api/session": func(h *handler) http.HandlerFunc { return h.logout },

	"POST   /api/sandboxes":                      func(h *handler) http.HandlerFunc { return h.createSandbox },
	"GET    /api/sandboxes/{id}":                 func(h *handler) http.HandlerFunc { return h.sandboxDetail },
	"POST   /api/sandboxes/{id}/start":           func(h *handler) http.HandlerFunc { return h.startSandbox },
	"POST   /api/sandboxes/{id}/stop":            func(h *handler) http.HandlerFunc { return h.stopSandbox },
	"POST   /api/sandboxes/{id}/restart":         func(h *handler) http.HandlerFunc { return h.restartSandbox },
	"POST   /api/sandboxes/{id}/reset":           func(h *handler) http.HandlerFunc { return h.resetSandbox },
	"POST   /api/sandboxes/{id}/delete":          func(h *handler) http.HandlerFunc { return h.deleteSandbox },
	"POST   /api/sandboxes/{id}/rotate-password": func(h *handler) http.HandlerFunc { return h.rotatePassword },
	"POST   /api/server/passphrase":              func(h *handler) http.HandlerFunc { return h.setPassphrase },
	"POST   /api/server/change-passphrase":       func(h *handler) http.HandlerFunc { return h.changePassphrase },
	"GET    /api/server/model":                   func(h *handler) http.HandlerFunc { return h.getModel },
	"POST   /api/server/model":                   func(h *handler) http.HandlerFunc { return h.saveModel },
	"POST   /api/server/model/test":              func(h *handler) http.HandlerFunc { return h.testModel },
	"GET    /api/server/model/list":              func(h *handler) http.HandlerFunc { return h.listModels },
	"POST   /api/server/build":                   func(h *handler) http.HandlerFunc { return h.buildGolden },
	"POST   /api/server/update":                  func(h *handler) http.HandlerFunc { return h.updateServer },
	"GET    /api/server/diagnostics":             func(h *handler) http.HandlerFunc { return h.diagnostics },
	"GET    /api/monitor":                        func(h *handler) http.HandlerFunc { return h.monitorView },
	"GET    /api/server/monitoring":              func(h *handler) http.HandlerFunc { return h.getMonitoring },
	"POST   /api/server/monitoring":              func(h *handler) http.HandlerFunc { return h.setMonitoring },
	"GET    /api/server/web-service":             func(h *handler) http.HandlerFunc { return h.webService },
	"GET    /api/server/docker/images":           func(h *handler) http.HandlerFunc { return h.dockerImages },
	"POST   /api/server/docker/pull":             func(h *handler) http.HandlerFunc { return h.dockerPull },
	"PATCH  /api/sandboxes/{id}/settings":        func(h *handler) http.HandlerFunc { return h.patchSettings },
	"GET    /api/sandboxes/{id}/home-backups":    func(h *handler) http.HandlerFunc { return h.homeBackups },
	"POST   /api/sandboxes/{id}/restore-home":    func(h *handler) http.HandlerFunc { return h.restoreHome },
	"GET    /api/sandboxes/{id}/password":        func(h *handler) http.HandlerFunc { return h.password },
	"GET    /api/sandboxes/{id}/logs":            func(h *handler) http.HandlerFunc { return h.sandboxLogs },
	"GET    /api/sandboxes/{id}/notice":          func(h *handler) http.HandlerFunc { return h.sandboxNotice },
	"GET    /api/sandboxes/{id}/files":           func(h *handler) http.HandlerFunc { return h.listFiles },
	"GET    /api/sandboxes/{id}/files/content":   func(h *handler) http.HandlerFunc { return h.downloadFile },
	"POST   /api/sandboxes/{id}/files":           func(h *handler) http.HandlerFunc { return h.uploadFile },
	"DELETE /api/sandboxes/{id}/files":           func(h *handler) http.HandlerFunc { return h.deleteFile },
	"GET    /api/jobs/{id}":                      func(h *handler) http.HandlerFunc { return h.getJob },
	"GET    /api/jobs/{id}/events":               func(h *handler) http.HandlerFunc { return h.jobEvents },
}

// NewHandler builds the API router. A nil Auth is treated as a no-op so the
// router can be used in tests before authentication is wired in.
func NewHandler(deps Deps) http.Handler {
	h := &handler{deps: deps}
	if deps.service != nil {
		h.svc = deps.service
	} else {
		h.svc = newSandboxService(deps)
	}
	if deps.server == nil {
		deps.server = &serverService{}
	}
	deps.server.fillDefaults(deps, h.svc)
	h.srv = deps.server
	mux := http.NewServeMux()
	for pattern, build := range routes {
		mux.Handle(pattern, build(h))
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		WriteError(w, http.StatusNotFound, "not_found", "Not found")
	})
	if deps.Auth != nil {
		return deps.Auth.Wrap(mux)
	}
	return mux
}
