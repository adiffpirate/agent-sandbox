// Package agentproxy fronts each sandbox's agent UI with the household
// session gate, the CSRF chokepoint, and the reverse proxy that injects the
// per-sandbox agent credentials. Everything it serves is fail-closed: a
// request that cannot be proven session-backed and same-origin never dials
// the upstream agent, and an invalid HandlerConfig yields a handler that
// refuses everything with 503 instead of half-gating traffic.
package agentproxy

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SessionStore is implemented by *api.Sessions (no import cycle: agentproxy
// never imports api). Check is read-only; Valid may slide/save.
type SessionStore interface {
	Check(token string) bool
	Valid(token string) bool
}

// Credentials is the resolved per-sandbox agent credential. Agent is
// "opencode" or "hermes"; the matching password is non-empty.
type Credentials struct {
	Agent            string
	OpenCodePassword string
	HermesPassword   string
}

// Known agent identities. The handler refuses to serve anything else; the
// comparison is case-sensitive on purpose — "OpenCode" is a typo, not an
// alias, and a typo must fail closed rather than guess.
const (
	agentOpenCode = "opencode"
	agentHermes   = "hermes"
)

// HandlerConfig is the per-listener handler contract; tests build handlers
// directly with httptest upstreams and fake stores.
type HandlerConfig struct {
	SandboxID   string
	Agent       string // "opencode" | "hermes"
	PublicPort  int    // sb.Ports.AgentWeb (Host validation + own origin)
	UpstreamURL string // production: http://127.0.0.1:<AgentVM>
	PanelPort   int
	CookieName  string
	Sessions    SessionStore
	Credentials func() (Credentials, error) // read-only env cache lookup
	Logf        func(string)
	// Test seams only; production leaves zero values:
	Transport    http.RoundTripper // nil => tuned http.Transport
	LoginBaseURL string            // default UpstreamURL
	Now          func() time.Time
}

// NewHandler builds the fail-closed gate for one sandbox listener. An
// invalid HandlerConfig (nil Sessions, empty cookie name, bad port, unknown
// agent, invalid upstream) never produces a half-gating handler: it returns
// a closed handler that answers 503 to every request without ever dialing
// upstream or touching the session store. Manager.Add refuses to create
// such a listener at all; this is the second, independent lock.
func NewHandler(cfg HandlerConfig) http.Handler {
	if err := validateHandlerConfig(cfg); err != nil {
		if cfg.Logf != nil {
			cfg.Logf(fmt.Sprintf("agentproxy: sandbox %s disabled, refusing all requests: %v", cfg.SandboxID, err))
		}
		return closedHandler{cfg: cfg}
	}
	upstream, err := url.Parse(cfg.UpstreamURL)
	if err != nil {
		// validateHandlerConfig already parsed the URL; treat this as
		// unreachable and fail closed rather than serve a broken handler.
		if cfg.Logf != nil {
			cfg.Logf(fmt.Sprintf("agentproxy: sandbox %s disabled: upstream URL rejected", cfg.SandboxID))
		}
		return closedHandler{cfg: cfg}
	}

	h := &handler{cfg: cfg, upstream: upstream}
	if cfg.Agent == agentHermes {
		h.jar = newHermesJar(cfg)
	}
	h.proxy = &httputil.ReverseProxy{
		// Fixed upstream: the request can never choose where we dial. The
		// inbound path/query are preserved byte-for-byte and Host stays the
		// agent origin the browser used (§1.5 step 7).
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = upstream.Scheme
			pr.Out.URL.Host = upstream.Host
			pr.Out.Host = pr.In.Host
			// Preserve the inbound query byte-for-byte. ReverseProxy runs
			// cleanQueryParams on the outbound query before Rewrite, and
			// under this module's Go version that re-encodes (or drops) any
			// query with a % escape, a semicolon, or an odd shape — the
			// agent UI's asset/API parameter strings must survive untouched.
			// Copying the inbound RawQuery back is the documented mechanism.
			// This is safe here because the upstream is the fixed loopback
			// sandbox (never request-steered) and the client is already
			// session- and CSRF-gated, so there is no proxy/upstream query
			// interpretation mismatch to smuggle through.
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			sanitizeOutboundRequest(pr.Out, h)
		},
		// FlushInterval -1 flushes every chunk for SSE and streamed agent
		// responses. Go also auto-flushes text/event-stream and unknown-length
		// responses, so the streaming tests pin the observable behavior, not
		// this knob alone (spike homebase-opencode.md §6 caveat 2).
		FlushInterval: -1,
		ModifyResponse: func(res *http.Response) error {
			return h.modifyUpstreamResponse(res)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			h.handleProxyError(w, r, err)
		},
	}
	if cfg.Transport != nil {
		h.proxy.Transport = cfg.Transport
	} else {
		h.proxy.Transport = newTunedTransport()
	}
	return h
}

// newTunedTransport is the §1.5 step 7 transport: a fixed direct dial to the
// loopback sandbox, never steered by the environment, with compression off so
// no layer between upstream and browser can mutate bytes (the CSP sha256 pin
// and the byte-for-byte body rule depend on it). Agent turns can take long,
// so there is deliberately no ResponseHeaderTimeout; the dial itself is capped
// at 2s so a stopped sandbox fails fast into the generic 502.
func newTunedTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           agentDialer().DialContext,
		DisableCompression:    true,
		ResponseHeaderTimeout: 0,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   32,
	}
}

// agentDialer is split out so tests can pin the dial timeout: 2s to connect
// to the loopback sandbox, or the request fails fast into the generic 502.
func agentDialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   2 * time.Second,
		KeepAlive: 30 * time.Second,
	}
}

type handler struct {
	cfg      HandlerConfig
	upstream *url.URL
	proxy    *httputil.ReverseProxy
	jar      *hermesJar // hermes only: the proxy-owned session (§1.6); nil for opencode
}

// hermesCookieKey carries the jar's Cookie header value — resolved
// atomically with the pre-dial ensureSession — to sanitizeOutboundRequest.
// hermesRetryKey caps the stale-session retry at one, mirroring
// credentialRetryKey.
type hermesCookieKey struct{}
type hermesRetryKey struct{}

// ServeHTTP is the single fail-closed pipeline of plan §1.5. The order is
// security-significant and pinned by handler_test.go: host validation, then
// the direct-bookmark redirect, then the session gate, then the CSRF gate,
// and only then the upstream dial. Every rejection branch returns before
// ReverseProxy.ServeHTTP runs.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 1. Host validation: a valid host:port whose port equals PublicPort.
	//    Anything else is 400 plain text with no upstream contact (§1.5).
	hostname, ok := validPublicHost(r.Host, h.cfg.PublicPort)
	if !ok {
		writePlainError(w, http.StatusBadRequest, "Bad host.")
		return
	}
	agentOrigin := "http://" + r.Host
	panelOrigin := "http://" + net.JoinHostPort(hostname, strconv.Itoa(h.cfg.PanelPort))

	// This is not an open forward proxy: absolute-form request targets are
	// refused before anything else happens to them (§1.5 step 5).
	if r.URL.IsAbs() {
		writePlainError(w, http.StatusBadRequest, "Bad request target.")
		return
	}

	// 2. Direct-bookmark redirect: an address-bar/bookmark navigation
	//    (GET document with Sec-Fetch-Site: none) lands back inside Homebase
	//    instead of on a raw agent port. This happens before the session
	//    check: without a session it lands on the panel sign-in.
	if r.Method == http.MethodGet &&
		r.Header.Get("Sec-Fetch-Dest") == "document" &&
		r.Header.Get("Sec-Fetch-Site") == "none" {
		w.Header().Set("Location", panelOrigin+"/#/s/"+url.PathEscape(h.cfg.SandboxID)+"/assistant")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusFound)
		return
	}

	// 3. Session gate: the household cookie or nothing. Valid slides expiry
	//    only for qualifying top-level document loads; every other request
	//    gets the read-only Check (§1.3). No query params, headers, or
	//    ambient IP are ever trusted.
	token := ""
	if ck, err := r.Cookie(h.cfg.CookieName); err == nil {
		token = ck.Value
	}
	if token == "" {
		writeErrorPage(w, h.cfg, http.StatusUnauthorized, sessionEndedPage(panelOrigin, h.cfg.SandboxID))
		return
	}
	verified := false
	if isDocumentLoad(r) {
		verified = h.cfg.Sessions.Valid(token)
	} else {
		verified = h.cfg.Sessions.Check(token)
	}
	if !verified {
		writeErrorPage(w, h.cfg, http.StatusUnauthorized, sessionEndedPage(panelOrigin, h.cfg.SandboxID))
		return
	}

	// 4. CSRF gate. Unsafe methods and WebSocket upgrades must carry a
	//    same-origin proof; everything else (GET/HEAD/OPTIONS) needed only
	//    the session. Rejections happen before the dial.
	if isUnsafeMethod(r.Method) {
		if !sameOriginProof(r, agentOrigin) {
			writeErrorPage(w, h.cfg, http.StatusForbidden, blockedPage())
			return
		}
	} else if isWebSocketUpgrade(r) {
		if !sameOriginProof(r, agentOrigin) {
			writeErrorPage(w, h.cfg, http.StatusForbidden, blockedPage())
			return
		}
	}

	// Hermes logout neutralization (§1.6): the real upstream answers
	// POST /api/auth/logout with 200 + cookie clears and kills the session
	// server-side. The proxy answers 204 locally, keeps the jar, and never
	// dials: the household sign-in governs sign-out. The session and CSRF
	// gates above have already run, so this is reachable only by an
	// authenticated, same-origin-proven client. The 204 is a purely local
	// answer, so it does not depend on the sandbox credentials either.
	if h.cfg.Agent == agentHermes && r.Method == http.MethodPost && r.URL.Path == hermesLogoutPath {
		h.logf("agentproxy: sandbox %s: POST %s answered locally; proxy session preserved", h.cfg.SandboxID, hermesLogoutPath)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// 6. Credential availability (§1.5 step 6): the OpenCode flow injects
	//    Basic auth from the per-sandbox credential cache; the Hermes flow
	//    resolves the proxy-owned session jar (§1.6) before any dial. An
	//    unknown agent or empty password fails closed with a generic 502
	//    before the dial — for hermes the login dial included — with no
	//    secret in the message or log.
	switch h.cfg.Agent {
	case agentOpenCode:
		if creds, err := h.loadCredentials(); !h.credentialsValid(creds, err) {
			h.logf("agentproxy: sandbox %s: %s refused, credentials unavailable", h.cfg.SandboxID, r.Method)
			writeErrorPage(w, h.cfg, http.StatusBadGateway, upstreamGonePage(panelOrigin, h.cfg.SandboxID))
			return
		}
	case agentHermes:
		creds, err := h.loadCredentials()
		if !h.credentialsValid(creds, err) {
			h.logf("agentproxy: sandbox %s: %s refused, credentials unavailable", h.cfg.SandboxID, r.Method)
			writeErrorPage(w, h.cfg, http.StatusBadGateway, upstreamGonePage(panelOrigin, h.cfg.SandboxID))
			return
		}
		// Lazy server-side session (§1.6): resolve the jar's cookies
		// BEFORE any dial — the login dial included — so an empty
		// password, a dead upstream, or a negative-cooldown window all
		// fail closed with the generic 502. Concurrent first requests
		// coalesce into exactly one login. The resolved header rides on
		// the request context so sanitizeOutboundRequest injects exactly
		// the pairs this gate validated, atomically.
		header, err := h.jar.ensureSession(creds.HermesPassword)
		if err != nil {
			h.logf("agentproxy: sandbox %s: %s hermes session unavailable", h.cfg.SandboxID, r.Method)
			writeErrorPage(w, h.cfg, http.StatusBadGateway, upstreamGonePage(panelOrigin, h.cfg.SandboxID))
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), hermesCookieKey{}, header))
	}

	// 7-8. The request passed every gate: hand it to the fixed upstream.
	h.proxy.ServeHTTP(w, r)
}

// errCredentialRetry and errCredentialFinal are ModifyResponse sentinels
// routed to ErrorHandler: an upstream auth challenge is never forwarded, it
// either buys one credential-reload retry (safe methods only) or fails
// closed with the generic 502. errNoResponseRequest covers the impossible
// case of a response with no request reference — also fail-closed 502.
var (
	errCredentialRetry = errors.New("agentproxy: upstream auth challenge; retry once with reloaded credentials")
	errCredentialFinal = errors.New("agentproxy: upstream auth challenge")
	errNoResponseReq   = errors.New("agentproxy: upstream response without a request reference")
)

// credentialRetryKey marks an outbound request that has already consumed its
// single credential-reload retry (§1.6), so a second challenge fails closed
// instead of looping.
type credentialRetryKey struct{}

// sanitizeOutboundRequest strips the request headers a browser must not be
// able to smuggle to the agent and injects the OpenCode credential
// (§1.5 steps 5-6). It runs inside Rewrite, so it applies to every dispatch
// — including a retry after a credential reload.
func sanitizeOutboundRequest(out *http.Request, h *handler) {
	// X-Forwarded-*: the constraint is absolute — no forwarding claim of any
	// kind may reach the agent. A stale client or a compromised same-origin
	// script (e.g. the agent UI itself) could otherwise influence the
	// agent's scheme/port inference and redirect construction via
	// X-Forwarded-Port/-By/-Ssl/... ReverseProxy's Rewrite flow removes only
	// X-Forwarded-For/-Host/-Proto, so sweep the whole canonical prefix here.
	// Header keys are canonicalized by textproto, so a prefix check on the map
	// keys is exact; deleting during range is safe per the Go spec.
	for name := range out.Header {
		if strings.HasPrefix(name, "X-Forwarded-") {
			delete(out.Header, name)
		}
	}
	// Authorization/Cookie: the browser's own credentials are irrelevant to
	// the agent, and the household session cookie must never leak into the
	// sandbox. Proxy-Authorization is hop-by-hop (ReverseProxy already drops
	// it) and Forwarded is the RFC 7239 sibling of the X-Forwarded family;
	// both are stripped explicitly so this handler's contract does not depend
	// on standard-library details.
	for _, name := range []string{
		"Authorization",
		"Proxy-Authorization",
		"Cookie",
		"Forwarded",
	} {
		out.Header.Del(name)
	}
	if h.cfg.Agent == agentHermes {
		// The jar's exact cookie pairs (§1.6), resolved atomically with
		// the pre-dial ensureSession and carried on the request context.
		// The browser's own Cookie header was stripped above and must
		// never ride along. A missing value means no session was
		// resolved: inject nothing and let the stale-session machinery in
		// modifyHermesResponse fail closed.
		if header, _ := out.Context().Value(hermesCookieKey{}).(string); header != "" {
			out.Header.Set("Cookie", header)
		}
		return
	}
	creds, err := h.loadCredentials()
	if !h.credentialsValid(creds, err) {
		// The pre-dial gate already answers this shape with a 502; never
		// half-inject if the cache turns bad between the two calls.
		return
	}
	// Exactly Basic base64("opencode:"+password), recomputed per request so
	// a password rotation takes effect on the next dial (§1.6). base64 makes
	// header injection impossible even for hostile password characters.
	out.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(agentOpenCode+":"+creds.OpenCodePassword)))
}

// modifyUpstreamResponse is the ModifyResponse hook: it routes upstream auth
// challenges to the retry/502 machinery and applies the response sanitizer
// to everything else. Returning an error makes ReverseProxy close the
// response body and call ErrorHandler before anything reaches the client.
func (h *handler) modifyUpstreamResponse(res *http.Response) error {
	if res.Request == nil {
		// Without the outbound request there is no agent host and no panel
		// origin to frame against: fail closed rather than emit a
		// half-sanitized response.
		return errNoResponseReq
	}
	if h.cfg.Agent == agentHermes {
		// The Hermes stale-session semantics (§1.6) are separate from the
		// OpenCode 401/403 credential-retry lumping below: a Hermes 403 is
		// a CSRF mismatch that passes through, and staleness means
		// 401/302-to-login only.
		return h.modifyHermesResponse(res)
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		// §1.6: an upstream 401/403 challenge (with its WWW-Authenticate)
		// never reaches the iframe — it would show a credential wall the
		// user cannot complete. Safe methods get exactly one credential
		// reload + retry; unsafe methods are never replayed, and a second
		// challenge fails closed.
		if isSafeMethod(res.Request.Method) &&
			res.Request.Context().Value(credentialRetryKey{}) == nil {
			return errCredentialRetry
		}
		return errCredentialFinal
	}
	sanitizeUpstreamResponse(res,
		panelOriginOf(res.Request.Host, h.cfg.PanelPort),
		h.upstream.Host,
		res.Request.Host)
	return nil
}

// modifyHermesResponse is the §1.6 Hermes branch. Stale-session triggers
// are an upstream 401 on /api/* or a redirect to the login form (both
// observed shapes, spike §5) — never forwarded to the iframe, which would
// show a login page the user cannot complete. Safe methods get exactly one
// re-login + retry; unsafe methods get a local retryable 503 (the body is
// never replayed); a second auth failure fails closed. Everything else —
// including a 403 CSRF mismatch — passes through sanitized.
func (h *handler) modifyHermesResponse(res *http.Response) error {
	if hermesIsStaleResponse(res.StatusCode, res.Header.Get("Location")) {
		// The pairs that just came back stale must never be sent again —
		// but only if the jar still holds them: a concurrent re-login
		// that already replaced them is fresher and must survive.
		h.jar.invalidateIfUsed(res.Request.Header.Get("Cookie"))
		if isSafeMethod(res.Request.Method) {
			if res.Request.Context().Value(hermesRetryKey{}) == nil {
				return errHermesStaleSafe
			}
			return errHermesStaleFinal
		}
		return errHermesStaleUnsafe
	}
	sanitizeUpstreamResponse(res,
		panelOriginOf(res.Request.Host, h.cfg.PanelPort),
		h.upstream.Host,
		res.Request.Host)
	return nil
}

// handleProxyError is the ReverseProxy ErrorHandler. It answers transport
// failures and terminal auth challenges with the generic 502, and performs
// the single credential-reload retry for safe methods. The dial error string
// can carry the upstream address, so logs get the error class only — never
// headers, cookies, passwords, bodies, or the upstream URL (§1.5 step 7).
func (h *handler) handleProxyError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errCredentialRetry) {
		h.retryWithReloadedCredentials(w, r)
		return
	}
	if h.cfg.Agent == agentHermes {
		switch {
		case errors.Is(err, errHermesStaleSafe):
			h.retryHermesSession(w, r)
			return
		case errors.Is(err, errHermesStaleUnsafe):
			h.answerHermesStaleUnsafe(w, r)
			return
		case errors.Is(err, errHermesStaleFinal):
			h.logf("agentproxy: sandbox %s: %s hermes session still stale after re-login", h.cfg.SandboxID, r.Method)
			h.writeUpstreamGone(w, r)
			return
		}
	}
	h.logf("agentproxy: sandbox %s: %s upstream error (%T)", h.cfg.SandboxID, r.Method, err)
	h.writeUpstreamGone(w, r)
}

// retryHermesSession answers a stale Hermes session on a safe method: the
// jar was invalidated in modifyHermesResponse, a fresh login is obtained
// now, and the request is re-dispatched exactly once with the new session.
// The retry marker in the context caps the loop; a second stale answer
// fails closed with the generic 502. r is the outbound request; safe
// methods carry no body, so nothing is replayed.
func (h *handler) retryHermesSession(w http.ResponseWriter, r *http.Request) {
	creds, err := h.loadCredentials()
	if !h.credentialsValid(creds, err) {
		h.logf("agentproxy: sandbox %s: %s credentials unavailable on hermes retry", h.cfg.SandboxID, r.Method)
		h.writeUpstreamGone(w, r)
		return
	}
	header, err := h.jar.ensureSession(creds.HermesPassword)
	if err != nil {
		h.logf("agentproxy: sandbox %s: %s hermes re-login failed", h.cfg.SandboxID, r.Method)
		h.writeUpstreamGone(w, r)
		return
	}
	h.logf("agentproxy: sandbox %s: %s hermes session stale, retrying once with a fresh login", h.cfg.SandboxID, r.Method)
	ctx := context.WithValue(r.Context(), hermesRetryKey{}, true)
	retried := r.Clone(context.WithValue(ctx, hermesCookieKey{}, header))
	h.proxy.ServeHTTP(w, retried)
}

// answerHermesStaleUnsafe answers a stale Hermes session on an unsafe
// method: the request body is never replayed. The jar was invalidated in
// modifyHermesResponse; a fresh login is attempted synchronously so the
// client's next retry can succeed, and the answer is a local retryable 503
// with a small plain message — the upstream 401/302 never reaches the
// iframe.
func (h *handler) answerHermesStaleUnsafe(w http.ResponseWriter, r *http.Request) {
	if creds, err := h.loadCredentials(); h.credentialsValid(creds, err) {
		// Best effort: a failed re-login keeps the negative cooldown armed
		// and the 503 stays retryable.
		_, _ = h.jar.ensureSession(creds.HermesPassword)
	}
	h.logf("agentproxy: sandbox %s: %s hermes session stale on unsafe method; answering retryable 503", h.cfg.SandboxID, r.Method)
	writePlainError(w, http.StatusServiceUnavailable, "Retry")
}

// retryWithReloadedCredentials reloads the credential cache once and
// re-dispatches the outbound request a single time. r is the outbound
// request ReverseProxy built; nothing has been written to the client yet
// (ModifyResponse runs before the first byte), so re-dispatching through the
// same proxy is safe. The retry marker in the context caps the loop at one.
func (h *handler) retryWithReloadedCredentials(w http.ResponseWriter, r *http.Request) {
	creds, err := h.loadCredentials()
	if !h.credentialsValid(creds, err) {
		h.logf("agentproxy: sandbox %s: %s credentials unavailable on auth retry", h.cfg.SandboxID, r.Method)
		h.writeUpstreamGone(w, r)
		return
	}
	h.logf("agentproxy: sandbox %s: %s upstream auth challenge, retrying once with reloaded credentials", h.cfg.SandboxID, r.Method)
	retried := r.Clone(context.WithValue(r.Context(), credentialRetryKey{}, true))
	h.proxy.ServeHTTP(w, retried)
}

// writeUpstreamGone answers the generic 502 for a request that already
// passed every gate. r is the outbound request, whose Host is the agent
// origin; the panel link is built from that validated Host.
func (h *handler) writeUpstreamGone(w http.ResponseWriter, r *http.Request) {
	writeErrorPage(w, h.cfg, http.StatusBadGateway,
		upstreamGonePage(panelOriginOf(r.Host, h.cfg.PanelPort), h.cfg.SandboxID))
}

// loadCredentials reads the credential cache, tolerating a nil function so
// the fail-closed path never panics.
func (h *handler) loadCredentials() (Credentials, error) {
	if h.cfg.Credentials == nil {
		return Credentials{}, errors.New("agentproxy: no credentials function")
	}
	return h.cfg.Credentials()
}

// credentialsValid validates resolved credentials for the handler's agent
// (§1.5 step 6): the resolved pair must name the handler's agent with a
// non-empty password. Anything else fails closed.
func (h *handler) credentialsValid(c Credentials, err error) bool {
	if err != nil {
		return false
	}
	switch h.cfg.Agent {
	case agentOpenCode:
		return c.Agent == agentOpenCode && c.OpenCodePassword != ""
	case agentHermes:
		return c.Agent == agentHermes && c.HermesPassword != ""
	}
	return false
}

func (h *handler) logf(format string, args ...any) {
	if h.cfg.Logf != nil {
		h.cfg.Logf(fmt.Sprintf(format, args...))
	}
}

// isSafeMethod reports GET/HEAD: the only methods with no request body, and
// therefore the only ones a credential reload may retry (§1.6).
func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// closedHandler answers 503 to everything and never dials upstream or reads
// the session store. It is what NewHandler returns for an invalid config.
type closedHandler struct {
	cfg HandlerConfig
}

func (c closedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeErrorPage(w, c.cfg, http.StatusServiceUnavailable, unavailablePage())
}

// validateHandlerConfig enforces the constructor contract. Error messages
// are structural on purpose: they are logged at construction and must never
// echo credentials, cookie values, or the upstream address.
func validateHandlerConfig(cfg HandlerConfig) error {
	if cfg.Sessions == nil {
		return errors.New("Sessions is nil")
	}
	if cfg.CookieName == "" {
		return errors.New("CookieName is empty")
	}
	if cfg.PublicPort < 1 || cfg.PublicPort > 65535 {
		return fmt.Errorf("PublicPort %d out of range 1..65535", cfg.PublicPort)
	}
	if cfg.PanelPort < 1 || cfg.PanelPort > 65535 {
		return fmt.Errorf("PanelPort %d out of range 1..65535", cfg.PanelPort)
	}
	if cfg.Agent != agentOpenCode && cfg.Agent != agentHermes {
		return errors.New("Agent must be opencode or hermes")
	}
	return validateUpstreamURL(cfg.UpstreamURL)
}

// validateUpstreamURL requires an absolute http:// loopback URL with an
// explicit port and no userinfo, path, query, or fragment: the proxy dials
// exactly what it was given and nothing a request (or a misconfigured env
// file) could steer.
func validateUpstreamURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return errors.New("UpstreamURL is not a valid URL")
	}
	if u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("UpstreamURL must be an absolute http URL with no userinfo, query, or fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return errors.New("UpstreamURL must not carry a path")
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		return errors.New("UpstreamURL must carry an explicit port")
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("UpstreamURL host must be a loopback IP address")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("UpstreamURL port out of range 1..65535")
	}
	return nil
}

// validPublicHost reports whether host is a valid host:port whose port is
// wantPort, returning the bare hostname (IPv6 literals de-bracketed). An
// empty hostname is garbage even when the port is right.
func validPublicHost(host string, wantPort int) (string, bool) {
	hostname, portStr, err := net.SplitHostPort(host)
	if err != nil {
		return "", false
	}
	if hostname == "" {
		return "", false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port != wantPort {
		return "", false
	}
	if !validHostnameChars(hostname) {
		return "", false
	}
	return hostname, true
}

// validHostnameChars rejects anything that is not a DNS name or a bare IP:
// a Host like "http://victim:19090" (which SplitHostPort would otherwise
// split into host "http://victim") never reaches origin computation.
func validHostnameChars(hostname string) bool {
	for i := 0; i < len(hostname); i++ {
		c := hostname[i]
		allowed := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' || c == ':'
		if !allowed {
			return false
		}
	}
	return len(hostname) > 0
}

// panelOriginOf rebuilds "http://<hostname>:<panelPort>" from a validated
// Host header, correctly bracketed for IPv6 literals.
func panelOriginOf(host string, panelPort int) string {
	hostname, _, err := net.SplitHostPort(host)
	if err != nil || hostname == "" {
		hostname = host
	}
	return "http://" + net.JoinHostPort(hostname, strconv.Itoa(panelPort))
}

// isDocumentLoad reports the §1.3 qualifying top-level document loads: a
// GET with Sec-Fetch-Dest: document, or (for older browsers and
// Sec-Fetch-suppressed deployments) a GET of "/" with no Sec-Fetch-Dest.
// Only these may slide expiry via Valid; everything else gets Check.
func isDocumentLoad(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	switch dest := r.Header.Get("Sec-Fetch-Dest"); dest {
	case "document":
		return true
	case "":
		return r.URL.Path == "/"
	default:
		return false
	}
}

// isUnsafeMethod is anything that is not a safe method: POST/PUT/PATCH/
// DELETE plus any custom verb (§1.5 step 4).
func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// isWebSocketUpgrade detects GET + Connection: Upgrade + Upgrade:
// websocket. Connection may be a comma list ("keep-alive, Upgrade");
// header values are compared case-insensitively.
func isWebSocketUpgrade(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, token := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
			return true
		}
	}
	return false
}

// sameOriginProof is the strengthened §1.5 step 4 rule, shared by unsafe
// methods and WebSocket upgrades:
//
//   - if Sec-Fetch-Site is present it must be exactly "same-origin";
//   - Origin must be present and equal to the agent origin exactly
//     (case-insensitive scheme/host, exact port, no path) — even when
//     Sec-Fetch-Site already says same-origin, so a lying pair fails
//     closed;
//   - Origin missing is a rejection even when Sec-Fetch-Site says
//     same-origin: spike homebase-browser.md §3 proved every real mutation
//     class carries Origin, so its absence is never a browser shape
//     (§4 case 2).
//
// WebSocket upgrades never carry Sec-Fetch-* on the wire (§3 row 9), so
// the Origin requirement is what carries the gate there; a Sec-Fetch-Site
// that shows up anyway must still agree.
func sameOriginProof(r *http.Request, agentOrigin string) bool {
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	return originMatchesAgent(origin, agentOrigin)
}

// originMatchesAgent compares an Origin header against the agent origin:
// http scheme (case-insensitive), no userinfo/path/query/fragment, host
// equal case-insensitively, and an explicit port that matches exactly. An
// Origin without a port never matches.
func originMatchesAgent(origin, agentOrigin string) bool {
	o, err := url.Parse(origin)
	if err != nil || o.Scheme == "" || o.Host == "" {
		return false
	}
	if !strings.EqualFold(o.Scheme, "http") {
		return false
	}
	if o.User != nil || o.Path != "" || o.RawQuery != "" || o.Fragment != "" {
		return false
	}
	a, err := url.Parse(agentOrigin)
	if err != nil {
		return false
	}
	oHost, oPort, err := net.SplitHostPort(o.Host)
	if err != nil {
		return false
	}
	aHost, aPort, err := net.SplitHostPort(a.Host)
	if err != nil {
		return false
	}
	return strings.EqualFold(oHost, aHost) && oPort == aPort
}

const errorPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Homebase</title>
<style>
:root { color-scheme: dark; }
body { margin: 0; min-height: 100vh; display: grid; place-items: center;
       background: #101418; color: #e6e9ef;
       font-family: system-ui, -apple-system, "Segoe UI", sans-serif; }
main { max-width: 34rem; padding: 2rem; }
h1 { font-size: 1.35rem; margin: 0 0 .75rem; }
p { line-height: 1.5; margin: 0 0 1rem; color: #b8c0cc; }
a { color: #7ab8ff; }
</style>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
<p>{{.Message}}</p>
{{- if .LinkURL}}
<p><a href="{{.LinkURL}}" target="_top">{{.LinkLabel}}</a></p>
{{- end}}
</main>
</body>
</html>
`

var errorPageTemplate = template.Must(template.New("agentproxy-error").Parse(errorPageHTML))

// errorPageData is the only data that reaches the error template: static
// copy plus the panel link. Never credentials, upstream URLs, stack
// traces, or unsanitized headers (§1.6). html/template escapes every field;
// the sandbox ID is additionally url.PathEscape-d before it is built into
// a link.
type errorPageData struct {
	Title     string
	Message   string
	LinkURL   string
	LinkLabel string
}

func writeErrorPage(w http.ResponseWriter, cfg HandlerConfig, status int, data errorPageData) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := errorPageTemplate.Execute(w, data); err != nil && cfg.Logf != nil {
		cfg.Logf(fmt.Sprintf("agentproxy: sandbox %s error page render failed: %v", cfg.SandboxID, err))
	}
}

func writePlainError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg)
}

func sessionEndedPage(panelOrigin, sandboxID string) errorPageData {
	return errorPageData{
		Title:     "Session ended",
		Message:   "Your Homebase session ended. Sign in to open this assistant.",
		LinkURL:   panelOrigin + "/#/s/" + url.PathEscape(sandboxID),
		LinkLabel: "Open Homebase",
	}
}

func blockedPage() errorPageData {
	return errorPageData{
		Title:   "Blocked",
		Message: "This request was blocked for your safety.",
	}
}

func unavailablePage() errorPageData {
	return errorPageData{
		Title:   "Unavailable",
		Message: "This assistant is not available right now.",
	}
}

func upstreamGonePage(panelOrigin, sandboxID string) errorPageData {
	return errorPageData{
		Title:     "No answer",
		Message:   "The assistant did not answer. Make sure the sandbox is running, then try again.",
		LinkURL:   panelOrigin + "/#/s/" + url.PathEscape(sandboxID),
		LinkLabel: "Open Homebase",
	}
}
