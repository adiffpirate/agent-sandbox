package webpipe

import (
	"net/url"
	"strings"
)

// offLedgerRefusal is the §6 partner-directive refusal, worded for the
// single-tool era: it is the wire body a model-only box gets for any URL its
// searches never returned, and the agents surface it to the model unchanged.
// It names the one web tool and its flow (search first, then read what the
// search returned) so the refusal doubles as the instruction manual.
const offLedgerRefusal = "fetch refused: that URL was not returned by a recent search on this " +
	"sandbox. Search first with the web tool (a site: query works), then read one of the URLs it returns."

const schemeRefusal = "only http and https URLs can be read"
const onionRefusal = ".onion needs the tor leg"

// hostListed replicates hostproxy.py's is_allowed + load_whitelist
// (internal/net/hostproxy.go L39-62) exactly: entries and host are lowercased
// and stripped of ALL trailing dots, blank and '#' entries are skipped, then
// it is an exact-set match followed by a '.'-label suffix walk. The walk
// joins whole labels, so entry "example.com" admits "api.example.com" but
// "api.example.com" does NOT admit "example.com", and look-alikes
// ("notexample.com", "apixexample.com") stay out. TestHostListedMatchesProxyScript
// pins this against the embedded python itself.
func hostListed(host string, domains []string) bool {
	h := strings.ToLower(host)
	h = strings.TrimRight(h, ".")
	if h == "" {
		return false
	}
	set := make(map[string]bool, len(domains))
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(d))
		d = strings.TrimRight(d, ".")
		if d == "" || strings.HasPrefix(d, "#") {
			continue
		}
		set[d] = true
	}
	if set[h] {
		return true
	}
	parts := strings.Split(h, ".")
	for i := 1; i < len(parts); i++ {
		if set[strings.Join(parts[i:], ".")] {
			return true
		}
	}
	return false
}

// verdict is the admission answer: allow plus the refusal body, and the
// ledger key / canonical host for logging and transport.
type verdict struct {
	allow bool
	msg   string
	key   string
	host  string
}

// admit implements spec §6 BEFORE any transport (tor/direct/wayback) is
// chosen — TestFetchOffListRefusedNoEgress pins that nothing dials when this
// refuses:
//   - model-only (the default): only URLs this pipe's own recent searches
//     returned (the search-ledger; the whitelist stays meaningful);
//   - sites: the ledger OR the same matcher the guest whitelist proxy uses
//     (hostListed) — the add-on's search-then-read promise holds in every
//     mode, so a searched URL never needs whitelisting;
//   - all: admitted (the box already has unrestricted egress; the pipe adds
//     privacy, not a gate) — but the fetch layer still SSRF-guards the direct
//     leg for these boxes.
//
// Scheme is http/https everywhere, and .onion targets are only meaningful
// while a tor leg is configured (they ride tor's remote DNS; the direct leg
// must never see them).
func (p *Pipe) admit(rawURL string) verdict {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return verdict{msg: schemeRefusal}
	}
	host := canonicalHost(u)
	if host == "" {
		return verdict{msg: schemeRefusal}
	}
	key := host + u.RequestURI()

	if strings.HasSuffix(strings.ToLower(u.Hostname()), ".onion") && p.tor == nil {
		return verdict{msg: onionRefusal}
	}

	switch p.cfg.Mode {
	case "all":
		p.logf("admit: all-mode box: %s", rawURL)
		return verdict{allow: true, key: key, host: host}
	case "sites":
		// The web add-on's promise holds in every mode: a URL this pipe's
		// own searches returned is readable (ledger, TTL-bound) even when the
		// operator's whitelist does not list it — searching must never require
		// whitelisting the whole web. The whitelist stays a second, search-free
		// channel. The refusal for anything off-ledger AND off-whitelist is the
		// single taught-flow sentence, not a whitelist plea that invites
		// domain hoarding.
		if p.ledger.Has(key) || hostListed(u.Hostname(), p.cfg.Domains) {
			return verdict{allow: true, key: key, host: host}
		}
		return verdict{msg: offLedgerRefusal}
	default: // model-only
		if !p.ledger.Has(key) {
			return verdict{msg: offLedgerRefusal}
		}
		return verdict{allow: true, key: key, host: host}
	}
}
