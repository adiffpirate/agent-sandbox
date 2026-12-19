package airgap

import "testing"

// The airgap package is the browser suite's exact-origin request policy
// (AGENTS.md core principles 2/3): the panel's own origin, plus — only when
// a scenario explicitly opts in — the sandbox agent's exact origin. These
// tests run with no browser env gate and no chromedp: `go test ./airgap`.

// TestParseAccepts pins the strict origin grammar: explicit scheme://host:port
// origins with a valid port; the agent origin is optional and must sit on the
// panel's hostname (case-insensitive). Stored origins are canonical
// (lowercase scheme/host, numeric port) so they stay readable in error text.
func TestParseAccepts(t *testing.T) {
	tests := []struct {
		name      string
		panel     string
		agent     string
		wantPanel string
		wantAgent string
	}{
		{"plain loopback panel", "http://127.0.0.1:7678", "", "http://127.0.0.1:7678", ""},
		{"scheme and host lowercased", "HTTP://LOCALHOST:7678", "", "http://localhost:7678", ""},
		{"panel plus agent", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:7678", "http://127.0.0.1:9090"},
		{"agent hostname case-insensitive vs panel", "http://LocalHost:7678", "http://LOCALHOST:9090", "http://localhost:7678", "http://localhost:9090"},
		{"ipv6 bracketed pair", "http://[::1]:7678", "http://[::1]:9090", "http://[::1]:7678", "http://[::1]:9090"},
		{"leading-zero port canonicalized", "http://127.0.0.1:07678", "", "http://127.0.0.1:7678", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.panel, tt.agent)
			if err != nil {
				t.Fatalf("Parse(%q, %q) failed: %v", tt.panel, tt.agent, err)
			}
			if got.PanelOrigin != tt.wantPanel {
				t.Errorf("PanelOrigin = %q, want %q", got.PanelOrigin, tt.wantPanel)
			}
			if got.AgentOrigin != tt.wantAgent {
				t.Errorf("AgentOrigin = %q, want %q", got.AgentOrigin, tt.wantAgent)
			}
		})
	}
}

// TestParseRejects pins fail-closed validation: a malformed or overly broad
// origin (wrong scheme, missing/invalid port, empty host, userinfo, any
// path/query/fragment, agent on another hostname) must error — and the
// returned Policy must be the zero value, which allows nothing. A
// proxy/test misconfiguration can never widen the rule.
func TestParseRejects(t *testing.T) {
	tests := []struct {
		name  string
		panel string
		agent string
	}{
		{"empty panel origin", "", ""},
		{"https panel", "https://127.0.0.1:7678", ""},
		{"ws panel", "ws://127.0.0.1:7678", ""},
		{"ftp panel", "ftp://127.0.0.1:7678", ""},
		{"scheme-relative panel", "//127.0.0.1:7678", ""},
		{"opaque panel", "http:7678", ""},
		{"missing port", "http://127.0.0.1", ""},
		{"empty port", "http://127.0.0.1:", ""},
		{"zero port", "http://127.0.0.1:0", ""},
		{"port out of range", "http://127.0.0.1:99999", ""},
		{"non-numeric port", "http://127.0.0.1:abc", ""},
		{"empty host", "http://:7678", ""},
		{"userinfo", "http://user@127.0.0.1:7678", ""},
		{"userinfo trick host", "http://127.0.0.1:7678@evil.test", ""},
		{"path in origin", "http://127.0.0.1:7678/api", ""},
		{"trailing slash in origin", "http://127.0.0.1:7678/", ""},
		{"query in origin", "http://127.0.0.1:7678?x=1", ""},
		{"fragment in origin", "http://127.0.0.1:7678#f", ""},
		{"malformed escape", "http://%zz:7678", ""},
		{"agent on different hostname", "http://127.0.0.1:7678", "http://evil.test:9090"},
		{"agent https", "http://127.0.0.1:7678", "https://127.0.0.1:9090"},
		{"agent ws", "http://127.0.0.1:7678", "ws://127.0.0.1:9090"},
		{"agent missing port", "http://127.0.0.1:7678", "http://127.0.0.1"},
		{"agent zero port", "http://127.0.0.1:7678", "http://127.0.0.1:0"},
		{"agent non-numeric port", "http://127.0.0.1:7678", "http://127.0.0.1:abc"},
		{"agent port out of range", "http://127.0.0.1:7678", "http://127.0.0.1:99999"},
		{"agent userinfo", "http://127.0.0.1:7678", "http://user@127.0.0.1:9090"},
		{"agent path", "http://127.0.0.1:7678", "http://127.0.0.1:9090/x"},
		{"agent empty host", "http://127.0.0.1:7678", "http://:9090"},
		{"agent unbracketed ipv6", "http://[::1]:7678", "http://::1:9090"},
		{"agent malformed", "http://127.0.0.1:7678", "http://%zz:9090"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.panel, tt.agent)
			if err == nil {
				t.Fatalf("Parse(%q, %q) = %+v, want error", tt.panel, tt.agent, got)
			}
			if got != (Policy{}) {
				t.Errorf("Parse returned non-zero Policy {%q, %q} alongside error %v — must fail closed",
					got.PanelOrigin, got.AgentOrigin, err)
			}
		})
	}
}

// TestAllows is the matching matrix: exact scheme, hostname (case-
// insensitive), and explicit port; any path/query/fragment on an allowed
// origin is fine. Everything else — sibling sandbox ports, trick hosts,
// userinfo, other schemes, malformed URLs — is disallowed.
func TestAllows(t *testing.T) {
	tests := []struct {
		name  string
		panel string
		agent string
		url   string
		want  bool
	}{
		// Panel-only (the strict default): the exact panel origin with any
		// path/query/fragment; nothing else.
		{"panel root slash", "http://127.0.0.1:7678", "", "http://127.0.0.1:7678/", true},
		{"panel no trailing slash", "http://127.0.0.1:7678", "", "http://127.0.0.1:7678", true},
		{"panel path and query", "http://127.0.0.1:7678", "", "http://127.0.0.1:7678/api/state?x=1", true},
		{"panel fragment", "http://127.0.0.1:7678", "", "http://127.0.0.1:7678/#frag", true},
		{"panel uppercase scheme", "http://127.0.0.1:7678", "", "HTTP://127.0.0.1:7678/x", true},
		{"panel leading-zero port is the same port", "http://127.0.0.1:7678", "", "http://127.0.0.1:07678/", true},
		{"https rejected", "http://127.0.0.1:7678", "", "https://127.0.0.1:7678/", false},
		{"ws rejected", "http://127.0.0.1:7678", "", "ws://127.0.0.1:7678/", false},
		{"ftp rejected", "http://127.0.0.1:7678", "", "ftp://127.0.0.1:7678/", false},
		{"wrong port rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1:7679/", false},
		{"agent-shaped origin rejected when panel-only", "http://127.0.0.1:7678", "", "http://127.0.0.1:9090/", false},
		{"sibling slot AgentWeb port rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1:9100/", false},
		{"AgentVM port rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1:19090/", false},
		{"missing port rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1/api/state", false},
		{"zero port rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1:0/", false},
		{"out-of-range port rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1:99999/", false},
		{"external host rejected", "http://127.0.0.1:7678", "", "http://evil.test:7678/", false},
		{"external host without port rejected", "http://127.0.0.1:7678", "", "http://example.test/", false},
		{"suffix trick host rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1.evil.test:7678/", false},
		{"prefix trick host rejected", "http://127.0.0.1:7678", "", "http://evil-127.0.0.1:7678/", false},
		{"trailing-dot host rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1.:7678/", false},
		{"userinfo rejected", "http://127.0.0.1:7678", "", "http://user@127.0.0.1:7678/", false},
		{"userinfo trick rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1:7678@evil.test/", false},
		{"scheme-relative rejected", "http://127.0.0.1:7678", "", "//127.0.0.1:7678/", false},
		{"data rejected", "http://127.0.0.1:7678", "", "data:text/plain,hi", false},
		{"blob rejected", "http://127.0.0.1:7678", "", "blob:http://127.0.0.1:7678/abc", false},
		{"about rejected", "http://127.0.0.1:7678", "", "about:blank", false},
		{"chrome rejected", "http://127.0.0.1:7678", "", "chrome://newtab/", false},
		{"javascript rejected", "http://127.0.0.1:7678", "", "javascript:alert(1)", false},
		{"malformed escape rejected", "http://127.0.0.1:7678", "", "http://%zz:7678/", false},
		{"malformed port rejected", "http://127.0.0.1:7678", "", "http://127.0.0.1:7678.evil.test/", false},
		{"schemeless rejected", "http://127.0.0.1:7678", "", "not a url", false},
		{"empty rejected", "http://127.0.0.1:7678", "", "", false},
		{"unbracketed ipv6 rejected", "http://127.0.0.1:7678", "", "http://::1:7678/", false},

		// Hostname comparison is case-insensitive; the host literal itself
		// must still match exactly (no DNS, no aliases).
		{"uppercase host allowed", "http://LocalHost:7678", "", "HTTP://LOCALHOST:7678/x", true},
		{"mixed-case host allowed", "http://localhost:7678", "", "http://LocalHost:7678/", true},
		{"different host literal rejected", "http://localhost:7678", "", "http://127.0.0.1:7678/", false},

		// With the agent origin set: both exact origins with any path;
		// sibling sandbox ports and everything else still rejected.
		{"agent root", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:9090/", true},
		{"agent no trailing slash", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:9090", true},
		{"agent path and query", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:9090/api/state?x=1", true},
		{"agent fragment", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:9090/#f", true},
		{"panel still allowed with agent set", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:7678/api/state?x=1", true},
		{"agent plus ten (sibling slot) rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:9100/", false},
		{"another slot's range rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:9160/", false},
		{"AgentVM range rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:19090/", false},
		{"agent https rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "https://127.0.0.1:9090/", false},
		{"agent external host rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://evil.test:9090/", false},
		{"agent hostname alias rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://localhost:9090/", false},
		{"agent suffix trick rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1.evil.test:9090/", false},
		{"agent userinfo rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://user@127.0.0.1:9090/", false},
		{"agent missing port rejected", "http://127.0.0.1:7678", "http://127.0.0.1:9090", "http://127.0.0.1:9090.evil.test/", false},

		// IPv6: bracketed origins work on exact ports only.
		{"ipv6 panel", "http://[::1]:7678", "", "http://[::1]:7678/", true},
		{"ipv6 panel path", "http://[::1]:7678", "", "http://[::1]:7678/x?y=1#z", true},
		{"ipv6 agent", "http://[::1]:7678", "http://[::1]:9090", "http://[::1]:9090/", true},
		{"ipv6 wrong port rejected", "http://[::1]:7678", "http://[::1]:9090", "http://[::1]:7679/", false},
		{"ipv6 agent wrong port rejected", "http://[::1]:7678", "http://[::1]:9090", "http://[::1]:9091/", false},
		{"ipv4 is not ipv6", "http://[::1]:7678", "", "http://127.0.0.1:7678/", false},
		{"unbracketed ipv6 rejected", "http://[::1]:7678", "", "http://::1:7678/", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := Parse(tt.panel, tt.agent)
			if err != nil {
				t.Fatalf("Parse(%q, %q) failed: %v", tt.panel, tt.agent, err)
			}
			if got := p.Allows(tt.url); got != tt.want {
				t.Errorf("Allows(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

// TestAllowsZeroPolicy pins the fail-closed default: a zero Policy (no
// origins at all) allows nothing, so an uninitialized policy can never
// leak the air-gap open.
func TestAllowsZeroPolicy(t *testing.T) {
	var p Policy
	for _, u := range []string{
		"http://127.0.0.1:7678/",
		"http://127.0.0.1:9090/",
		"http://localhost:7678/",
		"http://evil.test/",
		"https://127.0.0.1:7678/",
		"",
	} {
		if p.Allows(u) {
			t.Errorf("zero Policy allows %q — must allow nothing", u)
		}
	}
}

// TestAllowsNeverPanics: malformed input must yield false, never a panic
// (the listener calls this per request from a chromedp goroutine).
func TestAllowsNeverPanics(t *testing.T) {
	p, err := Parse("http://127.0.0.1:7678", "http://127.0.0.1:9090")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	for _, s := range []string{
		"", " ", ":", "http://", "https://", "///", "////", "%", "%zz",
		"http://%zz", "http://[", "http://]", "http://[]", "http://[::1",
		"::1", "http://host:port", "http://host:0x50", "\x00", "http://\x00:7678/",
		"data:", "blob:", "about:", "ws://x", "javascript:alert(1)",
		"http://127.0.0.1:7678.evil.test/", "http://::1:7678/",
	} {
		if p.Allows(s) {
			t.Errorf("Allows(%q) = true, want false", s)
		}
	}
}
