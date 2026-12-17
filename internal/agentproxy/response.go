// Response sanitization: the §1.5 step 8 framing and security-header rules
// applied inside ModifyResponse, before ReverseProxy copies anything to the
// browser. The rules exist because the framed agent UI must only ever be
// framed by the Homebase panel, must never plant cookies in the browser jar,
// and must never redirect the browser back to the raw sandbox port.
package agentproxy

import (
	"net/http"
	"net/url"
	"strings"
)

// sanitizeUpstreamResponse rewrites the headers of an upstream response in
// place:
//
//   - X-Frame-Options is deleted (every value): the panel policy is the CSP
//     frame-ancestors added below, and an upstream XFO would fight it.
//   - every frame-ancestors directive is stripped from every existing
//     Content-Security-Policy header; policies that become empty are dropped;
//     then exactly one "frame-ancestors <panelOrigin>" policy is ADDED. The
//     addition must use Header.Add, never Set: Set silently drops the
//     upstream's script-src/default-src policies — including the sha256 pin
//     that keeps the OpenCode UI's inline script alive (spike
//     homebase-opencode.md §9 caveat 1). Content-Security-Policy-Report-Only
//     is deliberately untouched: it is not enforcement, and rewriting it
//     could silence an upstream report pipeline.
//   - every Set-Cookie is deleted: agent cookies must never reach the
//     browser jar (the proxy owns its own credentials).
//   - X-Content-Type-Options and Referrer-Policy are set.
//   - a Location header pointing at the fixed loopback upstream is rewritten
//     to the agent origin the browser used, preserving path/query/fragment;
//     relative and foreign locations are left alone.
//
// Bodies are never touched (§1.5 step 9).
func sanitizeUpstreamResponse(res *http.Response, panelOrigin, upstreamHost, agentHost string) {
	h := res.Header
	if h == nil {
		return
	}

	h.Del("X-Frame-Options")

	kept := make([]string, 0, len(h["Content-Security-Policy"]))
	for _, policy := range h.Values("Content-Security-Policy") {
		if stripped := stripFrameAncestors(policy); stripped != "" {
			kept = append(kept, stripped)
		}
	}
	h.Del("Content-Security-Policy")
	for _, policy := range kept {
		h.Add("Content-Security-Policy", policy)
	}
	h.Add("Content-Security-Policy", "frame-ancestors "+panelOrigin)

	h.Del("Set-Cookie")

	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")

	if loc := h.Get("Location"); loc != "" {
		if rewritten := rewriteLoopbackLocation(loc, upstreamHost, agentHost); rewritten != "" {
			h.Set("Location", rewritten)
		}
	}
}

// stripFrameAncestors removes every frame-ancestors directive from one CSP
// policy string, preserving all remaining directives byte-for-byte (only the
// removed directive and its separator disappear). A policy left without any
// directive returns "", and the caller drops it. This is a deliberate small
// parser — directive names are the first whitespace-delimited token, matched
// case-insensitively — not a regex over the whole header: a regex would
// mangle directives whose values legitimately mention "frame-ancestors".
func stripFrameAncestors(policy string) string {
	parts := strings.Split(policy, ";")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if cspDirectiveName(part) == "frame-ancestors" {
			continue
		}
		if strings.TrimSpace(part) == "" {
			// Empty or whitespace-only fragments carry no directive; CSP
			// parsers ignore them, and dropping them keeps the result clean.
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, ";")
}

// cspDirectiveName returns the lower-cased first token of a CSP directive.
func cspDirectiveName(directive string) string {
	directive = strings.TrimSpace(directive)
	if i := strings.IndexAny(directive, " \t"); i >= 0 {
		directive = directive[:i]
	}
	return strings.ToLower(directive)
}

// rewriteLoopbackLocation rewrites an absolute Location header whose host is
// the fixed upstream loopback host to the agent origin the browser used,
// preserving path, query, and fragment (scheme forced to http, any userinfo
// dropped). It returns "" when the location must be left untouched: relative
// references, unparseable values, and hosts other than the upstream.
func rewriteLoopbackLocation(loc, upstreamHost, agentHost string) string {
	if agentHost == "" {
		return ""
	}
	u, err := url.Parse(loc)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return ""
	}
	if !strings.EqualFold(u.Host, upstreamHost) {
		return ""
	}
	out := *u
	out.Scheme = "http"
	out.Host = agentHost
	out.User = nil
	return out.String()
}
