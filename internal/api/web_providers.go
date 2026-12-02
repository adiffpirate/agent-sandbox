package api

import (
	"net/http"
	"sort"
	"strings"
)

// WebProvider is one keyless web browse backend. The catalog row is the
// single source of truth: the panel renders label and blurb, and the
// settings routes whitelist exactly Domains — the JS never hardcodes any
// id, label or host.
type WebProvider struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Blurb   string   `json:"blurb"`
	Domains []string `json:"domains"`
}

// webProviders returns the catalog in display order, Tavily first. The MVP
// ships the two rows verified keyless end-to-end — search leg and page-read
// leg — from the dev host on 2026-12-02 (probe log in the plan workspace's
// task-1 report): tavily answers /search and /extract on api.tavily.com with
// the X-Tavily-Access-Mode: keyless header; firecrawl answers /v1/search and
// /v1/scrape on api.firecrawl.dev with no auth at all. Exa is dropped by the
// controller ruling: api.exa.ai answers 402 behind an x402 paywall, and the
// keyless equivalents found on mcp.exa.ai (JSON-RPC/SSE) may not be what the
// agents dial natively — a whitelist entry for the wrong host fails the
// provider silently. A re-add is MAY-DEFER, gated on e2e observing the
// actually-dialed hosts.
func webProviders() []WebProvider {
	return []WebProvider{
		{ID: "tavily", Label: "Tavily", Blurb: "Free, no account. Searches the web and reads pages through Tavily. Recommended.", Domains: []string{"api.tavily.com"}},
		{ID: "firecrawl", Label: "Firecrawl", Blurb: "Free, no account. Searches and reads via Firecrawl — an alternative if Tavily is busy.", Domains: []string{"api.firecrawl.dev"}},
	}
}

// webProviderByID looks a catalog row up by its exact id; the lookup is
// case-sensitive on purpose, so "Tavily" is as bogus as "bogus".
func webProviderByID(id string) (WebProvider, bool) {
	for _, row := range webProviders() {
		if row.ID == id {
			return row, true
		}
	}
	return WebProvider{}, false
}

// quoteList renders names as a deterministic quoted "a", "b" and "c" run
// for the validation messages.
func quoteList(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = `"` + name + `"`
	}
	switch len(quoted) {
	case 0:
		return ""
	case 1:
		return quoted[0]
	default:
		return strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
	}
}

// webProviderNames quotes the catalog ids for a validation message, in
// display order.
func webProviderNames() string {
	var ids []string
	for _, row := range webProviders() {
		ids = append(ids, row.ID)
	}
	return quoteList(ids)
}

// webProvidersRoute handles GET /api/server/web-providers: {"providers":[...]}
// with Tavily first. Static and read-only, so there is nothing to gate.
func (h *handler) webProvidersRoute(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"providers": webProviders()})
}

// addOnNames quotes the known add-on names for a validation message,
// sorted so the offered list is deterministic like validateAddons' walk.
func addOnNames() string {
	names := make([]string, 0, len(knownAddons))
	for name := range knownAddons {
		names = append(names, name)
	}
	sort.Strings(names)
	return quoteList(names)
}
