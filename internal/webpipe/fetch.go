package webpipe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// maxBody caps the page bytes we accept from any leg (5 MB, spec §5);
// legTimeout bounds one leg, requestCap the whole tor→direct→wayback walk.
const (
	maxBody    = 5 << 20
	legTimeout = 20 * time.Second
	requestCap = 60 * time.Second
	searchCap  = 20 * time.Second
	readerCap  = 10 * time.Second
)

// The pinned browser identity every fetch leg presents (pinned by
// TestFetchLegsSendBrowserIdentity). Real sites wall identity-less clients
// — Wikimedia answers 403 to Go's default UA — and a stable consumer UA is
// honest for this appliance while not fingerprinting the household.
const (
	fetchUserAgent  = "Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0"
	fetchAccept     = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	fetchAcceptLang = "en-US,en;q=0.5"
)

// fetchResult is the success payload of /fetch: url/text/via always,
// title only when known, stale only when the wayback leg answered.
type fetchResult struct {
	URL   string `json:"url"`
	Text  string `json:"text"`
	Via   string `json:"via"`
	Title string `json:"title,omitempty"`
	Stale bool   `json:"stale,omitempty"`
}

// errRedirectRefused and privateRefusedError carry the two pinned wire
// sentences (CheckRedirect and guardDialContext produce them; handleFetch
// writes err.Error() verbatim). net/http wraps transport faults in
// *net.OpError/*url.Error, so the ladder unwraps to these before answering.
var errRedirectRefused = errors.New("redirect refused: off-list target host")

// privateRefusedError is the guard's pinned refusal sentence,
// "refused private address <host>"; it Unwraps to errPrivateTarget so
// errors.Is(err, errPrivateTarget) sees it through transport wrapping.
type privateRefusedError struct{ host string }

func (e *privateRefusedError) Error() string { return "refused private address " + e.host }
func (e *privateRefusedError) Unwrap() error { return errPrivateTarget }

var errPrivateTarget = errors.New("refused") // sentinel

// fetch walks the §5 ladder: tor (when configured) → direct (SSRF-guarded) →
// Wayback CDX. Retry rules are pinned by the brief: tor→direct on transport
// error, 403/429, or empty extraction; direct→wayback on transport error or
// any status >= 400. A guard refusal or an off-list redirect aborts the
// whole fetch — web.archive.org is a transport, never an authorization, and
// handing an internal hostname to it would leak it.
//
// A tor-leg status other than 403/429 (e.g. 404) is terminal for the ladder
// per the brief's retry rule; only those two statuses and transport faults
// fall through to direct.
func (p *Pipe) fetch(ctx context.Context, rawURL string) (*fetchResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("fetch failed: %v", err)
	}
	onion := strings.HasSuffix(strings.ToLower(u.Hostname()), ".onion")

	if p.tor != nil {
		res, retryable, terr := p.torLeg(ctx, rawURL)
		if res != nil {
			return res, nil
		}
		if !retryable {
			return nil, terr
		}
		if onion {
			// .onion is reachable through the tor leg only; nowhere else.
			return nil, fmt.Errorf("fetch failed: .onion target unreachable without the tor leg: %v", terr)
		}
	}

	if onion {
		// admit() refuses .onion without a tor leg, so this is unreachable.
		return nil, fmt.Errorf("fetch failed: .onion targets need the tor leg")
	}

	res, retryable, derr := p.directLeg(ctx, rawURL)
	if res != nil {
		return res, nil
	}
	if !retryable {
		return nil, derr // guard refusal / redirect refusal: no fallback
	}
	p.logf("fetch: direct leg failed (%v), trying wayback", derr)
	return p.waybackLeg(ctx, rawURL)
}

// torLeg is leg 1: the socks5h proxy (stdlib-native, spec S0-proven) with
// remote DNS — the exit dialer never learns our LAN, so the direct-leg
// guard does not apply here, and this is the only leg allowed to see .onion.
func (p *Pipe) torLeg(ctx context.Context, rawURL string) (res *fetchResult, retryable bool, err error) {
	body, status, terr := p.doLeg(ctx, p.tor, rawURL)
	if terr != nil {
		if errors.Is(terr, errRedirectRefused) {
			return nil, false, errRedirectRefused
		}
		p.logf("fetch: tor leg failed (%v), falling through to direct", terr)
		return nil, true, fmt.Errorf("fetch failed: tor leg: %v", terr)
	}
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		p.logf("fetch: tor leg blocked with %d, falling through to direct", status)
		return nil, true, fmt.Errorf("fetch failed: tor leg responded %d", status)
	}
	if status >= 400 {
		return nil, false, fmt.Errorf("fetch failed: HTTP %d", status)
	}
	title, text := p.extractText(body)
	if text == "" {
		p.logf("fetch: tor leg extracted no text, falling through to direct")
		return nil, true, fmt.Errorf("fetch failed: tor leg returned no text")
	}
	return &fetchResult{URL: rawURL, Text: text, Via: "tor", Title: title}, false, nil
}

// directLeg is leg 2: our own egress, resolve-then-dial guarded. Any status
// >= 400 is retryable (wayback next); a guard or redirect refusal is final.
func (p *Pipe) directLeg(ctx context.Context, rawURL string) (res *fetchResult, retryable bool, err error) {
	body, status, derr := p.doLeg(ctx, p.direct, rawURL)
	if derr != nil {
		if errors.Is(derr, errRedirectRefused) {
			return nil, false, errRedirectRefused // pinned sentence, un-wrapped
		}
		var pr *privateRefusedError
		if errors.As(derr, &pr) {
			return nil, false, pr // guard refusal: no wayback fallback (no leak)
		}
		return nil, true, fmt.Errorf("fetch failed: %v", derr)
	}
	if status >= 400 {
		return nil, true, fmt.Errorf("fetch failed: HTTP %d", status)
	}
	title, text := p.extractText(body)
	return &fetchResult{URL: rawURL, Text: text, Via: "direct", Title: title}, false, nil
}

// waybackLeg is leg 3: the CDX API for the exact admitted URL, newest
// snapshot (limit=-1), fetched at /web/<ts>id_/<url> ("id_" = the raw
// original page, no archive chrome). The result is labeled stale:true —
// archive.org is a transport, never an authorization, so only the already
// admitted URL is ever looked up.
func (p *Pipe) waybackLeg(ctx context.Context, rawURL string) (*fetchResult, error) {
	cdx := p.waybackBase + "/cdx/search/cdx?url=" + url.QueryEscape(rawURL) + "&output=json&limit=-1"
	body, status, err := p.doLeg(ctx, p.direct, cdx)
	if err != nil {
		return nil, fmt.Errorf("fetch failed: wayback lookup: %v", err)
	}
	if status >= 400 {
		return nil, fmt.Errorf("fetch failed: wayback lookup HTTP %d", status)
	}
	var rows [][]string
	if err := json.Unmarshal(body, &rows); err != nil {
		p.logf("fetch: wayback cdx unparseable: %s", truncateForLog(body, 200))
		return nil, errors.New("fetch failed: wayback lookup unparseable")
	}
	if len(rows) < 2 {
		return nil, fmt.Errorf("fetch failed: web.archive.org has no snapshot of that URL")
	}
	idx := 1
	for i, name := range rows[0] {
		if name == "timestamp" {
			idx = i
			break
		}
	}
	last := rows[len(rows)-1]
	if idx >= len(last) || last[idx] == "" {
		return nil, errors.New("fetch failed: wayback snapshot row has no timestamp")
	}
	snapshot := fmt.Sprintf("%s/web/%sid_/%s", p.waybackBase, last[idx], rawURL)
	body, status, err = p.doLeg(ctx, p.direct, snapshot)
	if err != nil {
		return nil, fmt.Errorf("fetch failed: wayback snapshot: %v", err)
	}
	if status >= 400 {
		return nil, fmt.Errorf("fetch failed: wayback snapshot HTTP %d", status)
	}
	title, text := p.extractText(body)
	return &fetchResult{URL: rawURL, Text: text, Via: "wayback", Title: title, Stale: true}, nil
}

// doLeg runs one GET with the body cap applied (a page over 5 MB is
// truncated, not failed: extraction just works with the first 5 MB).
func (p *Pipe) doLeg(ctx context.Context, client *http.Client, rawURL string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", fetchUserAgent)
	req.Header.Set("Accept", fetchAccept)
	req.Header.Set("Accept-Language", fetchAcceptLang)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if rerr != nil {
		return nil, 0, rerr
	}
	if len(data) > maxBody {
		p.logf("fetch: body capped at %d bytes: %s", int(maxBody), rawURL)
		data = data[:maxBody]
	}
	return data, resp.StatusCode, nil
}

// checkRedirect pins the redirect rule for every leg: at most 3 redirects
// and only to the SAME normalized host (host+port identity, so a scheme
// upgrade that keeps :80/:443 defaults rides). A cross-host 3xx is refused
// with the pinned sentence and its target is never dialed.
func (p *Pipe) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 3 {
		p.logf("fetch: redirect chain too long, refusing %s", req.URL.String())
		return errRedirectRefused
	}
	if canonicalHost(req.URL) != canonicalHost(via[0].URL) {
		p.logf("fetch: redirect refused off-list: %s -> %s", via[0].URL.Redacted(), req.URL.Redacted())
		return errRedirectRefused
	}
	return nil
}

// cgnatNet mirrors hostproxy.py's CGNAT_NET: python's is_private stopped
// covering 100.64.0.0/10 on recent Pythons, so the range needs its own line
// (the pinned edges 100.64.0.1 and 100.100.100.100 land inside,
// 100.128.0.0 outside).
var cgnatNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// refusedPrefixes are the extra blocks addrAllowedIP never dials, listed
// explicitly because Go's IsPrivate/IsLoopback/... helpers miss them: the
// TEST-NETs 192.0.2.0/24, 198.51.100.0/24 and 203.0.113.0/24 and the
// benchmarking range 198.18.0.0/15 (all refused by python's is_reserved),
// the IPv6 documentation block 2001:db8::/32, and 6to4 2002::/16 — a
// 2002: address embeds its IPv4 in its low 32 bits (2002:c0a8:0101:: is
// 192.168.1.1), so on a 6to4-enabled host it is a LAN pivot. A bad CIDR
// below is a programming error: the whole list is truth-tabled by
// TestGuardMatrix.
var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// addrAllowedIP is the pipe's Go guard for the direct leg (its python twin,
// hostproxy.py's addr_allowed in internal/net, is pinned separately by
// internal/net's TestAddrAllowedMatrix). It refuses: every private,
// loopback, link-local, multicast or unspecified address Go's helpers cover;
// CGNAT 100.64.0.0/10; the v4 classes python's is_reserved covers but Go's
// helpers do not (0.0.0.0/8 "this network", 240.0.0.0/4 incl. the
// 255.255.255.255 broadcast); and the explicit refusedPrefixes (TEST-NETs,
// benchmarking 198.18.0.0/15, 2001:db8::/32, 6to4 2002::/16). The truth
// table is TestGuardMatrix.
func addrAllowedIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if cgnatNet.Contains(v4) {
			return false
		}
		if v4[0] == 0 || v4[0] >= 240 { // "this network" + python's is_reserved class
			return false
		}
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap() // v4-in-v6 answers must hit the v4 prefixes too
	for _, p := range refusedPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// guardDialContext is the direct leg's resolve-then-dial guard, mirroring
// hostproxy.py's allowed_targets: resolve ONCE via the injected lookup,
// refuse the whole name when every answer fails addrAllowedIP ("refused
// private address <host>", the pinned sentence), and dial only the verified
// IPs — the dial never re-resolves the name, closing the DNS-rebinding
// window the whitelist would otherwise reopen.
func (p *Pipe) guardDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	addrs, err := p.lookupIP(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve %s: %w", host, err)
	}
	var allowed []string
	for _, ia := range addrs {
		if addrAllowedIP(ia.IP) {
			allowed = append(allowed, net.JoinHostPort(ia.IP.String(), port))
		}
	}
	if len(allowed) == 0 {
		return nil, &privateRefusedError{host: host}
	}
	var lastErr error
	for _, target := range allowed {
		conn, derr := p.dialIP(ctx, network, target)
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, fmt.Errorf("dial %s: %w", host, lastErr)
}

// truncateForLog keeps upstream error bodies in the log at n chars or less.
func truncateForLog(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		s = s[:n]
	}
	return s
}
