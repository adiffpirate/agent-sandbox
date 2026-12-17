package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
)

const (
	passphraseIterations = 200000
	passphraseSaltBytes  = 16
	passphraseHashBytes  = 32

	// SessionCookieName is the exported contract name of the household
	// session cookie. Keep in lockstep with cookieName and the browser and
	// agentproxy helper assumptions: a drift here silently changes which
	// cookie every consumer reads.
	SessionCookieName = "as_session"

	cookieName       = SessionCookieName
	csrfHeader       = "X-Requested-With"
	csrfValue        = "fetch"
	sessionTokenSize = 32
	sessionTTL       = 30 * 24 * time.Hour

	loginLimit  = 5
	loginWindow = time.Minute
)

// cfgMu serializes every live read and write of the shared
// *config.ServerConfig made from request goroutines inside this package:
// the first-run gate's PassHash read (Auth.firstRun), the state DTO's
// PassHash/PanelPort read, VerifyPassphrase's hash read, the model probe's
// host/port/key read, the golden-build struct copy, SetPassphrase's
// mutation+Save, and saveModel's read-modify-write+Save. It is a LEAF lock:
// never held while acquiring another mutex, never across network or exec
// calls (cfg.Save marshals to local disk and is fine inside). Expensive
// work — the KDF, the hash comparison, model probes — runs on snapshots
// copied under the lock, never on the live struct. Lock order anywhere it
// nests is passphraseMu (bootstrap flow) -> cfgMu, never the reverse.
var cfgMu sync.Mutex

// livePassHash copies PassHash under cfgMu; the caller then compares or
// splits the private copy, so a concurrent SetPassphrase cannot tear the
// string header mid-use. cfg must not be nil.
func livePassHash(cfg *config.ServerConfig) string {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	return cfg.PassHash
}

// pbkdf2 implements PBKDF2-HMAC-SHA256 (RFC 2898). It is deliberately local:
// the control plane has no third-party dependencies.
func pbkdf2(password, salt []byte, iterations, keyLen int) []byte {
	const hLen = sha256.Size
	blocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, blocks*hLen)
	for block := 1; block <= blocks; block++ {
		mac := hmac.New(sha256.New, password)
		_, _ = mac.Write(salt)
		var counter [4]byte
		binary.BigEndian.PutUint32(counter[:], uint32(block))
		_, _ = mac.Write(counter[:])
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iterations; i++ {
			mac = hmac.New(sha256.New, password)
			_, _ = mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// SetPassphrase derives and stores a fresh salted hash in config.json. The
// format is tagged so a future KDF can coexist with existing hashes:
//
//	pbkdf2$200000$<base64 salt>$<base64 32-byte hash>
func SetPassphrase(cfg *config.ServerConfig, stateDir, plaintext string) error {
	if cfg == nil {
		return errors.New("nil server config")
	}
	if plaintext == "" {
		return errors.New("passphrase must not be empty")
	}
	salt := make([]byte, passphraseSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("generate salt: %w", err)
	}
	// The KDF runs outside cfgMu (it is the slow part); only the
	// mutation+Save commit under it, with rollback on save failure.
	hash := pbkdf2([]byte(plaintext), salt, passphraseIterations, passphraseHashBytes)
	cfgMu.Lock()
	previous := cfg.PassHash
	cfg.PassHash = fmt.Sprintf("pbkdf2$%d$%s$%s", passphraseIterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash))
	err := cfg.Save(filepath.Join(stateDir, "config.json"))
	if err != nil {
		cfg.PassHash = previous
	}
	cfgMu.Unlock()
	if err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	return nil
}

// VerifyPassphrase checks a plaintext against the stored hash. Unknown tags
// simply fail to verify, leaving room for future KDF formats.
func VerifyPassphrase(cfg *config.ServerConfig, plaintext string) bool {
	if cfg == nil {
		return false
	}
	hash := livePassHash(cfg)
	if hash == "" {
		return false
	}
	parts := strings.Split(hash, "$")
	if len(parts) < 2 {
		return false
	}
	switch parts[0] {
	case "pbkdf2":
		if len(parts) != 4 {
			return false
		}
		iterations, err := strconv.Atoi(parts[1])
		if err != nil || iterations < 1 {
			return false
		}
		salt, err := base64.RawStdEncoding.DecodeString(parts[2])
		if err != nil || len(salt) == 0 {
			return false
		}
		want, err := base64.RawStdEncoding.DecodeString(parts[3])
		if err != nil || len(want) == 0 {
			return false
		}
		got := pbkdf2([]byte(plaintext), salt, iterations, len(want))
		return subtle.ConstantTimeCompare(got, want) == 1
	default:
		return false
	}
}

type sessionRecord struct {
	Expires time.Time `json:"expires"`
}

type sessionsFile struct {
	Sessions map[string]sessionRecord `json:"sessions"`
}

// Sessions is the on-disk store of browser sessions. It is safe for
// concurrent use, and expires tokens after 30 days of inactivity.
type Sessions struct {
	mu     sync.Mutex
	path   string
	tokens map[string]time.Time
	now    func() time.Time

	limiter loginLimiter
}

// NewSessions loads sessions.json (if present) and drops expired tokens.
func NewSessions(stateDir string) *Sessions {
	s := &Sessions{
		path:   filepath.Join(stateDir, "sessions.json"),
		tokens: make(map[string]time.Time),
		now:    time.Now,
	}
	s.load()
	return s
}

func (s *Sessions) load() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var stored sessionsFile
	if err := json.Unmarshal(data, &stored); err != nil {
		return
	}
	now := s.now()
	for token, record := range stored.Sessions {
		if record.Expires.After(now) {
			s.tokens[token] = record.Expires
		}
	}
	if len(s.tokens) != len(stored.Sessions) {
		_ = s.saveLocked()
	}
}

func (s *Sessions) saveLocked() error {
	stored := sessionsFile{Sessions: make(map[string]sessionRecord, len(s.tokens))}
	for token, expires := range s.tokens {
		stored.Sessions[token] = sessionRecord{Expires: expires}
	}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return fsutil.WriteFileAtomic(s.path, data, 0600)
}

func (s *Sessions) pruneLocked(now time.Time) {
	for token, expires := range s.tokens {
		if !now.Before(expires) {
			delete(s.tokens, token)
		}
	}
}

// Issue creates a new 256-bit session token and persists it.
func (s *Sessions) Issue() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw := make([]byte, sessionTokenSize)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	s.pruneLocked(now)
	s.tokens[token] = now.Add(sessionTTL)
	if err := s.saveLocked(); err != nil {
		delete(s.tokens, token)
		return "", fmt.Errorf("save sessions: %w", err)
	}
	return token, nil
}

// Valid reports whether token is live and slides its expiry forward by 30 days.
func (s *Sessions) Valid(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	supplied := []byte(token)
	matched := ""
	var expired []string
	for stored, expires := range s.tokens {
		if !now.Before(expires) {
			expired = append(expired, stored)
			continue
		}
		if subtle.ConstantTimeCompare([]byte(stored), supplied) == 1 {
			matched = stored
		}
	}
	for _, stored := range expired {
		delete(s.tokens, stored)
	}
	if len(expired) > 0 {
		_ = s.saveLocked()
	}
	if matched == "" {
		return false
	}
	s.tokens[matched] = now.Add(sessionTTL)
	_ = s.saveLocked()
	return true
}

// Check reports whether token matches a live, unexpired session. Unlike
// Valid it is strictly read-only: it never slides an expiry, never prunes
// expired tokens, and never writes sessions.json, so callers that validate
// on every request (the agent proxy gate) cannot trigger a disk-write storm.
// The comparison is constant time over every stored token: entries are all
// examined, never short-circuited on the first match. A nil store answers
// false. Expired tokens are treated as invalid but left on disk until a
// mutating call prunes them.
func (s *Sessions) Check(token string) bool {
	if s == nil || token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	supplied := []byte(token)
	matched := false
	for stored, expires := range s.tokens {
		if !now.Before(expires) {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(stored), supplied) == 1 {
			matched = true
		}
	}
	return matched
}

// Revoke removes a token, e.g. on sign-out.
func (s *Sessions) Revoke(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tokens[token]; !ok {
		return nil
	}
	delete(s.tokens, token)
	if err := s.saveLocked(); err != nil {
		return fmt.Errorf("save sessions: %w", err)
	}
	return nil
}

// RevokeAllExcept drops every stored token except keep (an empty keep drops
// them all) and reports how many were removed. A passphrase change uses it so
// the browser that made the change stays signed in while every other one has
// to present the new passphrase: session tokens are random and are not keyed
// on the passphrase, so without this a stolen session would outlive the very
// change made to lock its owner out. A nil store answers 0, nil.
func (s *Sessions) RevokeAllExcept(keep string) (int, error) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now())
	revoked := 0
	for token := range s.tokens {
		if token == keep {
			continue
		}
		delete(s.tokens, token)
		revoked++
	}
	if revoked == 0 {
		return 0, nil
	}
	if err := s.saveLocked(); err != nil {
		return revoked, fmt.Errorf("save sessions: %w", err)
	}
	return revoked, nil
}

// Count reports the number of live sessions. It returns only a number: tokens
// never leave the store, and expired ones are pruned on the way.
func (s *Sessions) Count() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now())
	return len(s.tokens)
}

// loginLimiter tracks sign-in attempts per address in a one-minute window.
// Attempts are reserved before verification and cleared on success, so the
// cap applies to failures without a check-then-act race. It receives the
// current time so callers can inject a clock; time.Now is never read here.
type loginLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
}

func (l *loginLimiter) recent(ip string, now time.Time) []time.Time {
	if l.attempts == nil {
		l.attempts = make(map[string][]time.Time)
	}
	current := l.attempts[ip]
	kept := current[:0]
	for _, at := range current {
		if now.Sub(at) < loginWindow {
			kept = append(kept, at)
		}
	}
	l.attempts[ip] = kept
	return kept
}

// allow atomically prunes the window, checks the cap and reserves a slot for
// this attempt. It must run before the expensive passphrase verification so
// concurrent requests cannot all observe a free slot and bypass the cap.
func (l *loginLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.recent(ip, now)
	if len(recent) >= loginLimit {
		return false
	}
	l.attempts[ip] = append(recent, now)
	return true
}

func (l *loginLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, ip)
}

// Auth enforces CSRF protection and the household session cookie. The
// sign-in and health-check routes are intentionally exempt from the cookie
// check, as is the first-run bootstrap (the passphrase route always, the
// model save/test routes only while PassHash is unset); mutating requests
// are never exempt from the CSRF header check.
type Auth struct {
	sessions *Sessions
	cfg      *config.ServerConfig
}

var _ Middleware = (*Auth)(nil)

// NewAuth builds the middleware backed by sessions. The first-run passphrase
// bootstrap route is exempt from the cookie check regardless of
// configuration, and the handler itself refuses it once a passphrase exists.
// The model save/test routes join the exemption only while PassHash is
// unset, so the first-run wizard can configure a machine nobody can sign in
// to yet; the moment a passphrase exists they sit behind the ordinary cookie
// check again. CSRF protection still applies to every mutation.
func NewAuth(sessions *Sessions, cfg *config.ServerConfig) *Auth {
	return &Auth{sessions: sessions, cfg: cfg}
}

// firstRun mirrors the GET /api/state flag (state.go): no passphrase
// stored. The read goes through cfgMu (livePassHash) because the first-run
// gate is evaluated on request goroutines while a bootstrap write may be
// committing.
func (a *Auth) firstRun() bool {
	if a.cfg == nil {
		return true
	}
	return livePassHash(a.cfg) == ""
}

// Wrap implements Middleware.
func (a *Auth) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if mutating(r.Method) && r.Header.Get(csrfHeader) != csrfValue {
			WriteError(w, http.StatusForbidden, "bad_request_origin", "Missing X-Requested-With header.")
			return
		}
		// The passphrase bootstrap is exempt from the cookie check so the
		// browser can bootstrap. Once PassHash is set the handler itself
		// refuses every further call with 403 "already set", so no cookie is
		// needed to reach that answer (and no state can be mutated).
		if a != nil && r.Method == http.MethodPost &&
			r.URL.Path == "/api/server/passphrase" {
			next.ServeHTTP(w, r)
			return
		}
		// The first-run wizard saves and probes the model endpoint before
		// any passphrase exists (no cookie can be issued yet). The exemption
		// dies with firstRun: once PassHash is stored, these routes demand
		// the cookie again (This-server's "The model" card uses the
		// authenticated form). GET /api/state stays behind the cookie at
		// every stage: the wizard discovers first-run through the routes
		// themselves, never by reading server state unauthenticated.
		if a != nil && a.firstRun() && r.Method == http.MethodPost &&
			(r.URL.Path == "/api/server/model" || r.URL.Path == "/api/server/model/test") {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api/session" || r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}
		if a == nil || a.sessions == nil {
			WriteError(w, http.StatusUnauthorized, "sign_in_required", "Sign in first.")
			return
		}
		cookie, err := r.Cookie(cookieName)
		if err != nil || !a.sessions.Valid(cookie.Value) {
			WriteError(w, http.StatusUnauthorized, "sign_in_required", "Sign in first.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func mutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// hasValidSession reports whether a request carries a live session cookie,
// exactly as the middleware's check does (including the expiry slide). It
// must never run under cfgMu: Sessions keeps its own lock and writes
// sessions.json, and cfgMu is a leaf that holds no other mutex.
func (h *handler) hasValidSession(r *http.Request) bool {
	if h.deps.Sessions == nil {
		return false
	}
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	return h.deps.Sessions.Valid(cookie.Value)
}

type statusResponse struct {
	Status string `json:"status"`
}

func writeStatus(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(statusResponse{Status: "ok"})
}

func (h *handler) health(w http.ResponseWriter, _ *http.Request) {
	writeStatus(w)
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	sessions := h.deps.Sessions
	if sessions == nil || h.deps.Cfg == nil {
		WriteError(w, http.StatusInternalServerError, "server_error", "Sign-in is not configured.")
		return
	}
	now := sessions.now()
	ip := clientIP(r)
	if !sessions.limiter.allow(ip, now) {
		WriteError(w, http.StatusTooManyRequests, "rate_limited", "Too many attempts. Wait a minute.")
		return
	}
	var request struct {
		Passphrase string `json:"passphrase"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&request); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Expected a passphrase.")
		return
	}
	if !VerifyPassphrase(h.deps.Cfg, request.Passphrase) {
		WriteError(w, http.StatusUnauthorized, "invalid_passphrase", "Incorrect passphrase.")
		return
	}
	sessions.limiter.reset(ip)
	token, err := sessions.Issue()
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "server_error", "Could not create a session.")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeStatus(w)
}

func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	if h.deps.Sessions != nil {
		if cookie, err := r.Cookie(cookieName); err == nil {
			_ = h.deps.Sessions.Revoke(cookie.Value)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
	})
	writeStatus(w)
}
