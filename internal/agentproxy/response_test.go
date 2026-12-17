package agentproxy

// Response-sanitizer tests (Task 1.5): the CSP directive parser and the
// sanitizeUpstreamResponse header surgery, pinned directly plus one
// end-to-end IPv6 pass. The integration-level header matrix lives in
// proxy_test.go (TestHeadersResponseSanitization).

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// TestHeadersCSPDirectiveParsing pins the small CSP parser directly (the
// brief requires a tested parser, not a regex over the whole header). The
// frame-ancestors directive is matched by its first whitespace-delimited
// token, case-insensitively; every other directive survives byte-for-byte.
//
// Task 1.5: the parser is QUOTE-AWARE. A ';' inside a quoted source is part
// of the directive value, not a separator, and a backslash inside quotes
// escapes the next character. The old strings.Split(";") parser chopped
// such directives in half: a quoted frame-ancestors value left a dangling
// tail, and a quoted fragment of an unrelated directive that merely looked
// like "frame-ancestors ..." was deleted — silently corrupting an upstream
// policy the sha256-pinned UI depends on.
func TestHeadersCSPDirectiveParsing(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"whitespace_only", "   ", ""},
		{"only_frame_ancestors", "frame-ancestors 'self'", ""},
		{"only_frame_ancestors_padded", "  frame-ancestors   'none'  ", ""},
		{"ancestors_first", "frame-ancestors 'none'; default-src 'self'", " default-src 'self'"},
		{"ancestors_last", "default-src 'self'; frame-ancestors 'none'", "default-src 'self'"},
		{"ancestors_middle", "default-src 'self'; frame-ancestors 'self' https://evil; script-src 'x'", "default-src 'self'; script-src 'x'"},
		{"case_insensitive", "default-src 'self'; FRAME-ANCESTORS 'none'; Script-Src 'y'", "default-src 'self'; Script-Src 'y'"},
		{"mixed_case", "default-src 'self'; Frame-Ancestors 'none'", "default-src 'self'"},
		{"prefix_lookalikes_kept", "frame-src 'self'; x-frame-options 'DENY'; framed-ancestors-x 'y'", "frame-src 'self'; x-frame-options 'DENY'; framed-ancestors-x 'y'"},
		{"value_mentions_frame_ancestors", "require-trusted-types-for 'frame-ancestors'; default-src 'self'", "require-trusted-types-for 'frame-ancestors'; default-src 'self'"},
		{"no_space_separator", "default-src 'self';frame-ancestors 'none'", "default-src 'self'"},
		{"tab_separator", "default-src 'self';\tframe-ancestors 'none'", "default-src 'self'"},
		{"trailing_semicolon", "default-src 'self';", "default-src 'self'"},
		{"double_semicolon", "a;;b", "a;b"},
		{"all_dropped", "frame-ancestors 'none'; frame-ancestors 'self'", ""},
		{"unrelated_untouched", "default-src 'self'; script-src 'self' 'sha256-abc='", "default-src 'self'; script-src 'self' 'sha256-abc='"},
		{"frame_ancestors_no_value", "default-src 'self'; frame-ancestors", "default-src 'self'"},

		// Task 1.5 table: quoted sources, escapes, and lookalike names.
		{"semicolon_in_quoted_frame_ancestors", `frame-ancestors "a;b"; default-src 'self'`, " default-src 'self'"},
		{"semicolon_in_quoted_script_src", `script-src 'a;b'; frame-ancestors 'none'`, `script-src 'a;b'`},
		{"quoted_fragment_looking_like_directive", `img-src 'self;frame-ancestors evil.com'; default-src 'self'`, `img-src 'self;frame-ancestors evil.com'; default-src 'self'`},
		{"escaped_semicolon_stays_inside_quotes", `img-src 'self\;frame-ancestors evil'; default-src 'self'`, `img-src 'self\;frame-ancestors evil'; default-src 'self'`},
		{"escaped_quote_hides_semicolon", `img-src 'a\'b;frame-ancestors evil'; default-src 'self'`, `img-src 'a\'b;frame-ancestors evil'; default-src 'self'`},
		{"double_quoted_sources_preserved", `style-src 'single' "double"; frame-ancestors 'none'`, `style-src 'single' "double"`},
		{"frame_ancestors_empty_source_list", "default-src 'self'; frame-ancestors ;", "default-src 'self'"},
		{"frame_ancestors_bare_semicolon", "frame-ancestors;", ""},
		{"frame_ancestors_lookalike_name_kept", "frame-ancestors-evil 'self'; default-src 'x'", "frame-ancestors-evil 'self'; default-src 'x'"},
		{"frame_ancestors_lookalike_uppercase_kept", "FRAME-ANCESTORS-EVIL 'self'; default-src 'x'", "FRAME-ANCESTORS-EVIL 'self'; default-src 'x'"},
		// An unclosed quote makes the whole policy invalid to every browser;
		// dropping it is the fail-closed reading (the appended panel policy
		// still frames correctly).
		{"unclosed_quote_makes_directive_invalid", `frame-ancestors "unclosed; default-src 'x'`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripFrameAncestors(tc.in); got != tc.want {
				t.Errorf("stripFrameAncestors(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestHeadersSanitizeResponseUnit pins sanitizeUpstreamResponse directly with
// a hand-built response, so the header surgery is covered precisely (and the
// nil-header defensive branch cannot panic).
func TestHeadersSanitizeResponseUnit(t *testing.T) {
	t.Run("nil_header_is_defensive", func(t *testing.T) {
		sanitizeUpstreamResponse(&http.Response{}, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
	})

	t.Run("full_surgery", func(t *testing.T) {
		res := &http.Response{
			Header: http.Header{
				"X-Frame-Options":                     {"DENY", "SAMEORIGIN"},
				"Content-Security-Policy":             {"default-src 'self'; frame-ancestors 'none'", "frame-ancestors 'self'"},
				"Content-Security-Policy-Report-Only": {"default-src 'none'; frame-ancestors 'none'"},
				"Set-Cookie":                          {"a=1", "b=2"},
				"X-Content-Type-Options":              {"sniff"},
				"Referrer-Policy":                     {"unsafe-url"},
				"Location":                            {"http://127.0.0.1:9999/x?y=1#f"},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		h := res.Header

		if v := h.Values("X-Frame-Options"); len(v) != 0 {
			t.Errorf("X-Frame-Options = %q, want deleted", v)
		}
		wantCSP := []string{
			"default-src 'self'",
			"frame-ancestors http://panel.test:19091",
		}
		if got := h.Values("Content-Security-Policy"); !slices.Equal(got, wantCSP) {
			t.Errorf("Content-Security-Policy = %q, want %q", got, wantCSP)
		}
		// No upstream frame-ancestors survives: only the appended panel
		// policy may carry the directive.
		for _, v := range h.Values("Content-Security-Policy")[:len(h.Values("Content-Security-Policy"))-1] {
			if strings.Contains(strings.ToLower(v), "frame-ancestors") {
				t.Errorf("upstream frame-ancestors survived in kept policy: %q", v)
			}
		}
		if got := h.Get("Content-Security-Policy-Report-Only"); got != "default-src 'none'; frame-ancestors 'none'" {
			t.Errorf("Report-Only altered: %q", got)
		}
		if v := h.Values("Set-Cookie"); len(v) != 0 {
			t.Errorf("Set-Cookie = %q, want deleted", v)
		}
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := h.Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("Referrer-Policy = %q, want same-origin", got)
		}
		if got := h.Get("Location"); got != "http://agent.test:19090/x?y=1#f" {
			t.Errorf("Location = %q, want the agent-origin rewrite", got)
		}
	})

	t.Run("single_header_preserved_and_appended", func(t *testing.T) {
		// One upstream policy: every directive except frame-ancestors is
		// preserved byte-for-byte (the sha256 pin included), and the panel
		// policy is a SEPARATE added header (spike 0.1 §9 caveat 1: Header.Add,
		// never Header.Set).
		res := &http.Response{
			Header: http.Header{
				"Content-Security-Policy": {"default-src 'self'; script-src 'self' 'sha256-abc='; frame-ancestors 'self'"},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		want := []string{
			"default-src 'self'; script-src 'self' 'sha256-abc='",
			"frame-ancestors http://panel.test:19091",
		}
		if got := res.Header.Values("Content-Security-Policy"); !slices.Equal(got, want) {
			t.Errorf("Content-Security-Policy = %q, want %q", got, want)
		}
	})

	t.Run("multiple_headers_quote_aware", func(t *testing.T) {
		// Multiple policies: the one whose only directive is frame-ancestors
		// is dropped; a policy with a quoted ';' source survives intact; the
		// panel policy is appended last.
		res := &http.Response{
			Header: http.Header{
				"Content-Security-Policy": {
					`img-src 'self;frame-ancestors evil.com'; default-src 'self'`,
					"frame-ancestors 'none'",
					`script-src 'self' 'sha256-abc='`,
				},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		want := []string{
			`img-src 'self;frame-ancestors evil.com'; default-src 'self'`,
			`script-src 'self' 'sha256-abc='`,
			"frame-ancestors http://panel.test:19091",
		}
		if got := res.Header.Values("Content-Security-Policy"); !slices.Equal(got, want) {
			t.Errorf("Content-Security-Policy = %q, want %q", got, want)
		}
	})

	t.Run("ipv6_panel_origin_is_bracketed", func(t *testing.T) {
		res := &http.Response{
			Header: http.Header{
				"Content-Security-Policy": {"default-src 'self'; frame-ancestors 'self'", "frame-ancestors 'none'"},
			},
		}
		sanitizeUpstreamResponse(res, "http://[::1]:19091", "127.0.0.1:9999", "[::1]:19090")
		want := []string{
			"default-src 'self'",
			"frame-ancestors http://[::1]:19091",
		}
		if got := res.Header.Values("Content-Security-Policy"); !slices.Equal(got, want) {
			t.Errorf("Content-Security-Policy = %q, want %q", got, want)
		}
	})

	t.Run("allow_from_xfo_removed", func(t *testing.T) {
		// ALLOW-FROM is the legacy directive an attacker would set to allow
		// framing; every X-Frame-Options value goes regardless of content.
		res := &http.Response{
			Header: http.Header{
				"X-Frame-Options": {"ALLOW-FROM http://evil.example", "allow-from: http://x", "DENY"},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		if v := res.Header.Values("X-Frame-Options"); len(v) != 0 {
			t.Errorf("X-Frame-Options (incl. ALLOW-FROM) = %q, want all deleted", v)
		}
	})

	t.Run("report_only_untouched_even_with_frame_ancestors", func(t *testing.T) {
		res := &http.Response{
			Header: http.Header{
				"Content-Security-Policy":             {"frame-ancestors 'none'"},
				"Content-Security-Policy-Report-Only": {"frame-ancestors 'none'; report-uri https://reports.example"},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		if got := res.Header.Get("Content-Security-Policy-Report-Only"); got != "frame-ancestors 'none'; report-uri https://reports.example" {
			t.Errorf("Report-Only altered: %q", got)
		}
		want := []string{"frame-ancestors http://panel.test:19091"}
		if got := res.Header.Values("Content-Security-Policy"); !slices.Equal(got, want) {
			t.Errorf("Content-Security-Policy = %q, want %q", got, want)
		}
	})

	t.Run("foreign_and_relative_locations_untouched", func(t *testing.T) {
		res := &http.Response{
			Header: http.Header{
				"Location": {"http://external.example:9/x"},
			},
		}
		sanitizeUpstreamResponse(res, "http://panel.test:19091", "127.0.0.1:9999", "agent.test:19090")
		if got := res.Header.Get("Location"); got != "http://external.example:9/x" {
			t.Errorf("foreign Location = %q, want untouched", got)
		}
	})
}

// TestHeadersIPv6PanelOrigin pins the bracketed IPv6 panel origin end to end:
// a request to http://[::1]:<PublicPort>/ must receive exactly
// "frame-ancestors http://[::1]:<PanelPort>" — net.JoinHostPort does the
// bracketing, and the CSP value must stay one unambiguous source.
func TestHeadersIPv6PanelOrigin(t *testing.T) {
	up := newRecordingUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Content-Security-Policy", "default-src 'self'; frame-ancestors 'self' https://evil.example")
		_, _ = io.WriteString(w, "body")
	})
	h := NewHandler(gateCfg(up.url(), newFakeSessionStore(gateValidTok)))
	rec := gateServe(h, gateRequest(http.MethodGet, "/", "[::1]:19090", gateCookieHeader(gateValidTok)))
	gateWantStatus(t, rec, http.StatusOK, "ipv6 agent host")
	want := []string{
		"default-src 'self'",
		"frame-ancestors http://[::1]:19091",
	}
	if got := rec.Header().Values("Content-Security-Policy"); !slices.Equal(got, want) {
		t.Errorf("Content-Security-Policy = %q, want %q", got, want)
	}
}
