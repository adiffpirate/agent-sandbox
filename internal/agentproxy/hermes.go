// The Hermes server-side session jar (§1.6): the proxy owns the Hermes
// login so neither the password nor the session cookie ever reaches the
// browser. The framed UI is logged in from the first request (lazy — the
// listener exists while the sandbox is stopped), its CSRF token rides
// inside the HTML shell the proxy passes through byte-for-byte, and the
// jar's cookie pair is injected on every upstream request after the
// browser's own Cookie header is stripped.
//
// The observed pinned-tag reality (spike homebase-hermes.md §3–§5) drives
// the shapes here: login is POST /api/auth/login with a password-only JSON
// body and returns 200 {"ok": true} + exactly one hermes_session cookie
// (the auth-disabled branch returns 200 with NO cookie and must fail the
// jar's validation); the CSRF token is delivered inside the HTML shell,
// NOT by /api/auth/status; expired sessions surface as 401 on /api/* or a
// 302 to the login form on page GETs; a 403 is a CSRF mismatch, not
// staleness; and the real logout endpoint answers 200 + cookie clears,
// which the handler neutralizes with a local 204 instead of letting the
// upstream kill the session the household sign-in governs.
package agentproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// hermesLoginPath is the exact login endpoint (§3.1).
	hermesLoginPath = "/api/auth/login"
	// hermesLogoutPath is the exact logout endpoint (§3.3). The handler
	// intercepts it locally instead of letting the upstream kill the
	// session; the path/method match is exact on purpose.
	hermesLogoutPath = "/api/auth/logout"
	// hermesLoginTimeout caps the whole login exchange (dial + response).
	hermesLoginTimeout = 10 * time.Second
	// hermesLoginCooldown is the negative cache after a failed login. It
	// keeps the proxy far away from Hermes' 5-failed-attempts/60s rate
	// limiter (§3.1): one attempt per sandbox per cooldown window, then a
	// later request may retry.
	hermesLoginCooldown = 2 * time.Second
	// hermesLoginBodyCap bounds how much of the login response is parsed.
	hermesLoginBodyCap = 1 << 12
)

// errHermesLogin is the single structural login-failure class. The jar
// never surfaces response bodies, headers, or the password: callers log a
// fixed message naming the sandbox ID and method only.
var errHermesLogin = errors.New("agentproxy: hermes session login failed")

// ModifyResponse sentinels for the Hermes stale-session machinery. A stale
// session (upstream 401 on /api/* or a redirect to the login page) is never
// forwarded to the iframe — it would show a login form the user cannot
// complete (§5/§6). Safe methods buy exactly one re-login + retry; unsafe
// methods get a local retryable 503 (the body is never replayed); a second
// auth failure fails closed with the generic 502.
var (
	errHermesStaleSafe   = errors.New("agentproxy: hermes session stale on safe method; re-login and retry once")
	errHermesStaleUnsafe = errors.New("agentproxy: hermes session stale on unsafe method; answer retryable 503")
	errHermesStaleFinal  = errors.New("agentproxy: hermes session still stale after re-login")
)

// hermesCookiePair is one Name=Value pair exactly as the login response set
// it. The jar stores these pairs and nothing else — hermes_profile is never
// set at login and is neither captured nor injected (§3.3).
type hermesCookiePair struct{ name, value string }

// hermesJar holds the proxy-owned Hermes session for one sandbox. All state
// is mutex-protected; a login attempt is a single flight that concurrent
// callers coalesce onto (20 concurrent first requests produce exactly one
// login), with a short negative cooldown after a failure.
type hermesJar struct {
	loginURL *url.URL // POST target; nil => login disabled, every request 502s
	client   *http.Client
	now      func() time.Time

	mu         sync.Mutex
	cookies    []hermesCookiePair // exactly the login response's pairs
	cookiePW   string             // the password these cookies were obtained with
	failUntil  time.Time          // negative-cooldown end; zero = none
	inFlight   bool               // a login attempt is running
	flightDone chan struct{}      // waiters block on this
}

// newHermesJar builds the jar for one hermes handler. The login target
// defaults to the validated UpstreamURL; LoginBaseURL is a test seam that
// moves ONLY the login dial. A rejected LoginBaseURL disables the jar
// (every hermes request then fails closed with 502 and no dial) rather
// than guessing at a replacement — validateHandlerConfig itself is
// deliberately untouched: LoginBaseURL is a test seam production leaves
// empty, and the invalid-config 503 behavior is unchanged.
func newHermesJar(cfg HandlerConfig) *hermesJar {
	j := &hermesJar{
		client: &http.Client{
			Timeout: hermesLoginTimeout,
			Transport: &http.Transport{
				Proxy:                 nil,
				DialContext:           agentDialer().DialContext,
				DisableCompression:    true,
				ResponseHeaderTimeout: 0,
				IdleConnTimeout:       90 * time.Second,
				MaxIdleConnsPerHost:   4,
			},
			// The login exchange is never steered by a redirect: a 3xx
			// from the login endpoint is a failure, not a follow-me.
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: cfg.Now,
	}
	if j.now == nil {
		j.now = time.Now
	}
	base := cfg.UpstreamURL
	if cfg.LoginBaseURL != "" {
		if err := validateUpstreamURL(cfg.LoginBaseURL); err != nil {
			if cfg.Logf != nil {
				cfg.Logf(fmt.Sprintf("agentproxy: sandbox %s hermes login endpoint rejected; session login disabled", cfg.SandboxID))
			}
			return j
		}
		base = cfg.LoginBaseURL
	}
	u, err := url.Parse(base)
	if err != nil {
		// Unreachable: UpstreamURL passed validateHandlerConfig. Fail
		// closed rather than serve a handler with a broken jar.
		if cfg.Logf != nil {
			cfg.Logf(fmt.Sprintf("agentproxy: sandbox %s hermes login endpoint rejected; session login disabled", cfg.SandboxID))
		}
		return j
	}
	u.Path = hermesLoginPath
	j.loginURL = u
	return j
}

// ensureSession resolves the proxy-owned session for password pw and
// returns the exact Cookie header value to inject. Concurrent callers
// coalesce: the first claims the single login attempt and the others wait
// for its result, so a burst of first requests produces exactly one login.
// A failed login arms the negative cooldown; after it expires a later call
// may retry. When the credential revision changes (pw differs from the
// password the current cookies were obtained with), the jar logs in with
// the new password and the old pairs are never handed out again.
func (j *hermesJar) ensureSession(pw string) (string, error) {
	for {
		j.mu.Lock()
		if len(j.cookies) != 0 && j.cookiePW == pw {
			header := j.cookieHeaderLocked()
			j.mu.Unlock()
			return header, nil
		}
		if j.inFlight {
			done := j.flightDone
			j.mu.Unlock()
			<-done
			// The flight settled; re-evaluate: the cookies may now be
			// fresh, the cooldown may apply, or a revision change may
			// deserve a new attempt.
			continue
		}
		if !j.failUntil.IsZero() && j.now().Before(j.failUntil) {
			j.mu.Unlock()
			return "", errHermesLogin
		}
		// Claim the single flight. Any old cookies stay until the attempt
		// settles: they belong to another password revision and
		// cookieHeaderLocked will not hand them out for pw.
		j.inFlight = true
		j.flightDone = make(chan struct{})
		j.mu.Unlock()

		cookies, err := j.doLogin(pw)

		j.mu.Lock()
		j.inFlight = false
		if err == nil {
			j.cookies = cookies
			j.cookiePW = pw
			j.failUntil = time.Time{}
		} else {
			j.failUntil = j.now().Add(hermesLoginCooldown)
		}
		close(j.flightDone)
		j.mu.Unlock()
		if err != nil {
			return "", err
		}
		// Success: the loop re-checks. A concurrent invalidation or
		// revision change may have moved on; otherwise the cookies match
		// pw now and the next pass returns them.
	}
}

// invalidateIfUsed drops the session only when the jar still holds the very
// pairs that just came back stale. A concurrent re-login that already
// replaced them is fresher and must survive — which is what keeps 20
// concurrent stale GETs from stampeding logins.
func (j *hermesJar) invalidateIfUsed(header string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.cookies) == 0 || j.cookieHeaderLocked() != header {
		return
	}
	j.cookies = nil
	j.cookiePW = ""
}

// cookieHeaderLocked joins the stored pairs into one Cookie header value,
// in login order. Callers hold mu.
func (j *hermesJar) cookieHeaderLocked() string {
	var b strings.Builder
	for i, c := range j.cookies {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(c.name)
		b.WriteString("=")
		b.WriteString(c.value)
	}
	return b.String()
}

// doLogin performs the one login POST: JSON body, Content-Type, short
// timeout, no redirects, no environment proxy (§1.6). It requires HTTP 200,
// JSON ok:true, and at least one cookie — the auth-disabled branch returns
// 200 with NO cookie and must fail (§3.1). It never logs or returns
// response bodies, headers, or the password; the dial error string can
// carry the address, so only the fixed error class crosses the boundary.
func (j *hermesJar) doLogin(pw string) ([]hermesCookiePair, error) {
	if j.loginURL == nil {
		return nil, errHermesLogin
	}
	payload, err := json.Marshal(struct {
		Password string `json:"password"`
	}{Password: pw})
	if err != nil {
		return nil, errHermesLogin
	}
	req, err := http.NewRequest(http.MethodPost, j.loginURL.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, errHermesLogin
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := j.client.Do(req)
	if err != nil {
		return nil, errHermesLogin
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, hermesLoginBodyCap))
	if resp.StatusCode != http.StatusOK {
		return nil, errHermesLogin
	}
	var out struct {
		Ok bool `json:"ok"`
	}
	if json.Unmarshal(body, &out) != nil || !out.Ok {
		return nil, errHermesLogin
	}
	setCookies := resp.Cookies()
	if len(setCookies) == 0 {
		return nil, errHermesLogin
	}
	pairs := make([]hermesCookiePair, 0, len(setCookies))
	for _, c := range setCookies {
		pairs = append(pairs, hermesCookiePair{name: c.Name, value: c.Value})
	}
	return pairs, nil
}

// hermesIsStaleResponse decides whether an upstream response means the
// jar's session is dead (§1.6, spike §5 matrix): a 401 on /api/* or any
// redirect whose target is the login form — page GETs bounce to the
// relative "login?next=..." or to "/login?...". A 403 is a CSRF mismatch,
// NOT staleness: it passes through and must never trigger a re-login or a
// retry.
func hermesIsStaleResponse(status int, location string) bool {
	// The /api/* shape: an expired/invalid session is a 401 JSON (§5).
	if status == http.StatusUnauthorized {
		return true
	}
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return false
	}
	if location == "" {
		return false
	}
	u, err := url.Parse(location)
	if err != nil || u.Path == "" {
		return false
	}
	path := u.Path
	if path == "/login" || strings.HasPrefix(path, "/login/") {
		return true
	}
	// Relative bounces (observed: "login?next=/"): the login form is the
	// last path segment. Treating any /login-shaped redirect as stale errs
	// toward re-logging in, which is harmless, instead of toward
	// forwarding a login page the user cannot complete.
	segs := strings.Split(strings.Trim(path, "/"), "/")
	return segs[len(segs)-1] == "login"
}
