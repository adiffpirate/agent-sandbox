// Package api serves the appliance's HTTP control plane.
package api

import (
	"encoding/json"
	"net/http"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Middleware wraps routes with cross-cutting behavior. NewAuth supplies the
// session/CSRF implementation in auth.go.
type Middleware interface {
	Wrap(next http.Handler) http.Handler
}

// Deps are the shared dependencies handed to every API route.
type Deps struct {
	Cfg      *config.ServerConfig
	Reg      *sandbox.Registry
	StateDir string
	Auth     Middleware
	Sessions *Sessions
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
}

// routeBuilder turns the shared dependencies into the handler for one route.
// Later tasks add their routes to the table below.
type routeBuilder func(*handler) http.HandlerFunc

var routes = map[string]routeBuilder{
	"GET /api/state":      func(h *handler) http.HandlerFunc { return h.state },
	"GET /api/health":     func(h *handler) http.HandlerFunc { return h.health },
	"POST /api/session":   func(h *handler) http.HandlerFunc { return h.login },
	"DELETE /api/session": func(h *handler) http.HandlerFunc { return h.logout },
}

// NewHandler builds the API router. A nil Auth is treated as a no-op so the
// router can be used in tests before authentication is wired in.
func NewHandler(deps Deps) http.Handler {
	h := &handler{deps: deps}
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
