// Package airgap is the browser suite's pure request-policy matcher. It has
// no chromedp/TestMain dependency so `go test ./airgap` runs without
// ASB_BROWSER_E2E=1.
//
// This package is the ONE intentional exact-origin exception to the
// panel-only air-gap rule (AGENTS.md core principles 2/3): the browser suite
// normally fails a scenario on any http(s) request that does not hit the
// panel's own origin, and the only relaxation this package can express is a
// second EXACT origin — the sandbox agent's — for the window an assistant
// route is active. Matching is exact-origin-pair only: scheme, hostname
// (case-insensitive), and explicit port. Never a suffix, prefix, wildcard,
// or host list; never DNS resolution (net.JoinHostPort is pure string
// formatting). Everything fails closed: Parse returns a zero Policy on any
// error (which allows nothing), and Allows returns false for anything it
// cannot canonically match — so a misconfigured origin can only ever narrow
// the rule, never widen it.
package airgap

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Policy is an exact-origin allow list. Parse always sets PanelOrigin;
// AgentOrigin stays empty for the strict panel-only default and is only
// non-empty when a scenario explicitly opts in (the browser helpers'
// setAgentOrigin, cleared on leaving the assistant route).
type Policy struct {
	PanelOrigin string
	AgentOrigin string // empty = panel-only (strict default)
}

// Parse validates explicit origins and returns the canonical Policy. Both
// origins must be scheme://host:port only — no userinfo, no path, no query,
// no fragment, no opaque form — with the http scheme (input case is
// normalized), a non-empty host, and an explicit port in 1..65535.
// AgentOrigin may be empty (panel-only); when set it must pass the same
// validation and its hostname must equal the panel's hostname
// (case-insensitive, so bracketed IPv6 and case variants line up).
// On any error the returned Policy is the zero value, which allows nothing.
func Parse(panelOrigin, agentOrigin string) (Policy, error) {
	panelHost, panelPort, err := parseOrigin(panelOrigin)
	if err != nil {
		return Policy{}, fmt.Errorf("panel origin %q: %w", panelOrigin, err)
	}
	p := Policy{PanelOrigin: "http://" + net.JoinHostPort(panelHost, panelPort)}
	if agentOrigin == "" {
		return p, nil
	}
	agentHost, agentPort, err := parseOrigin(agentOrigin)
	if err != nil {
		return Policy{}, fmt.Errorf("agent origin %q: %w", agentOrigin, err)
	}
	if !strings.EqualFold(agentHost, panelHost) {
		return Policy{}, fmt.Errorf("agent origin %q: hostname %q must equal panel hostname %q",
			agentOrigin, agentHost, panelHost)
	}
	p.AgentOrigin = "http://" + net.JoinHostPort(agentHost, agentPort)
	return p, nil
}

// Allows reports whether rawURL is within the exact allowed origin(s). It
// compares scheme (http only), hostname (case-insensitive), and the explicit
// port canonically; any path, query, or fragment on an allowed origin is
// fine (a fragment never leaves the client). Everything else is disallowed:
// other schemes (including scheme-relative and data:/blob:/about: forms),
// userinfo, missing or out-of-range ports, trick or trailing-dot hosts, and
// malformed URLs. A zero Policy allows nothing.
func (p Policy) Allows(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	// url.Parse lowercases the scheme; EqualFold keeps that assumption
	// local and explicit. Scheme-relative, data:, blob:, about:, ws: and
	// friends all fail here.
	if !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	if u.User != nil {
		return false // userinfo is not part of an origin and can trick hosts
	}
	if u.Opaque != "" {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false // e.g. scheme://:port parses with an empty hostname
	}
	port, err := canonicalPort(u)
	if err != nil {
		return false
	}
	origin := "http://" + net.JoinHostPort(strings.ToLower(host), port)
	return origin == p.PanelOrigin || (p.AgentOrigin != "" && origin == p.AgentOrigin)
}

// parseOrigin validates one origin string and returns its canonical host
// (lowercased; IPv6 stays unbracketed, JoinHostPort re-adds brackets) and
// canonical numeric port.
func parseOrigin(raw string) (host, port string, err error) {
	if raw == "" {
		return "", "", fmt.Errorf("must not be empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", err
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return "", "", fmt.Errorf("scheme must be http, got %q", u.Scheme)
	}
	if u.User != nil {
		return "", "", fmt.Errorf("userinfo is not allowed in an origin")
	}
	if u.Opaque != "" {
		return "", "", fmt.Errorf("opaque form is not allowed in an origin")
	}
	host = u.Hostname()
	if host == "" {
		return "", "", fmt.Errorf("host must not be empty")
	}
	port, err = canonicalPort(u)
	if err != nil {
		return "", "", err
	}
	// Strict origins: scheme://host:port only. A trailing slash, query, or
	// fragment turns the origin into a URL; reject rather than guess.
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", "", fmt.Errorf("origins must be scheme://host:port only (no path, query, or fragment)")
	}
	return strings.ToLower(host), port, nil
}

// canonicalPort returns the URL's explicit port as a canonical number
// string, rejecting empty, non-numeric, and out-of-range (1..65535) ports.
// url.Parse accepts ports above 65535 and leading-zero forms like "07678",
// so the range check and numeric canonicalization live here.
func canonicalPort(u *url.URL) (string, error) {
	port := u.Port()
	if port == "" {
		return "", fmt.Errorf("an explicit port is required")
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return "", fmt.Errorf("invalid port %q", port)
	}
	if n < 1 || n > 65535 {
		return "", fmt.Errorf("port %d out of range 1..65535", n)
	}
	return strconv.Itoa(n), nil
}
