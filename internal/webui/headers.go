package webui

import "net/http"

// withSecurityHeaders wraps the static panel handler so EVERY response —
// shell HTML, CSS/JS assets, fonts, the shell-fallback deep link, and the
// 404/405 error paths alike — carries the §1.7 panel framing policy. The
// wrapper runs before the inner handler writes anything, so error responses
// (http.Error's 404/405, ServeContent's 304) get the headers too.
//
// Why the panel is framed-proof while the agent proxy is not:
//
//   - The Homebase panel must NEVER be framed. Clickjacking an embedded
//     panel could drive the operator's household session (sign-in, sandbox
//     creation, password views) from an attacker page, and nothing
//     legitimate frames Homebase — so the policy is exact:
//     frame-ancestors 'none' plus the legacy X-Frame-Options: DENY.
//   - The agent proxy is the opposite case: the framed agent UI is
//     same-host first-party content, and internal/agentproxy/response.go
//     replaces whatever the upstream agent sends with exactly
//     "frame-ancestors <panelOrigin>" — only Homebase may frame the agent,
//     an unrelated origin (even a sibling sandbox port) cannot.
//
// nosniff stops MIME sniffing on the embedded assets; same-origin Referrer
// keeps panel URLs out of any cross-origin request. The panel still loads
// zero third-party assets at runtime (air-gap rule); these headers are the
// framing half of the same contract.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
