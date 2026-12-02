package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
)

// TestWebProvidersCatalog pins the MVP catalog after the controller ruling
// on the Task-1 keyless probes (2026-12-02): Tavily first, then Firecrawl —
// the two rows that passed both legs on standard hosts, with the exact
// user-visible blurbs from the plan. Exa is out (api.exa.ai answers 402
// behind an x402 paywall; the keyless MCP host it answers on may not be
// what the agents dial natively, and a wrong-host whitelist fails
// silently) — a MAY-DEFER re-add gated on e2e observing actually-dialed
// hosts. The panel must treat this list as the only source of hosts.
func TestWebProvidersCatalog(t *testing.T) {
	got := webProviders()
	want := []WebProvider{
		{ID: "tavily", Label: "Tavily", Blurb: "Free, no account. Searches the web and reads pages through Tavily. Recommended.", Domains: []string{"api.tavily.com"}},
		{ID: "firecrawl", Label: "Firecrawl", Blurb: "Free, no account. Searches and reads via Firecrawl — an alternative if Tavily is busy.", Domains: []string{"api.firecrawl.dev"}},
	}
	if len(got) != len(want) {
		t.Fatalf("webProviders() = %+v, want exactly the two verified providers", got)
	}
	for i, w := range want {
		row := got[i]
		if row.ID != w.ID {
			t.Errorf("providers[%d].id = %q, want %s (Tavily leads as the anchor)", i, row.ID, w.ID)
		}
		if row.Label != w.Label || row.Blurb != w.Blurb {
			t.Errorf("%s label/blurb = %q / %q, want %q / %q", w.ID, row.Label, row.Blurb, w.Label, w.Blurb)
		}
		if !slices.Contains(row.Domains, w.Domains[0]) || len(row.Domains) != 1 {
			t.Errorf("%s domains = %v, want exactly %v", w.ID, row.Domains, w.Domains)
		}
	}
	if row, ok := webProviderByID("exa"); ok {
		t.Errorf("webProviderByID(exa) = %+v, want false: Exa is out of the MVP catalog per the ruling", row)
	}
}

func TestWebProviderByID(t *testing.T) {
	if row, ok := webProviderByID("tavily"); !ok || row.ID != "tavily" {
		t.Errorf("webProviderByID(tavily) = %+v, %v, want the tavily row", row, ok)
	}
	for _, row := range webProviders() {
		if _, ok := webProviderByID(row.ID); !ok {
			t.Errorf("webProviderByID(%q) = false, want true for every catalog id", row.ID)
		}
	}
	for _, id := range []string{"bogus", "", "Tavily", "parallel", "exa"} {
		if row, ok := webProviderByID(id); ok {
			t.Errorf("webProviderByID(%q) = %+v, want false", id, row)
		}
	}
}

// TestServerWebProvidersRoute pins GET /api/server/web-providers: the JSON
// shape is {"providers":[...]} and providers[0] is Tavily — the panel reads
// ids, blurbs and whitelist domains only from here.
func TestServerWebProvidersRoute(t *testing.T) {
	h := NewHandler(Deps{
		Cfg:      &config.ServerConfig{},
		StateDir: t.TempDir(),
		Jobs:     jobs.NewManager(),
	})
	rec := serverRequest(t, h, http.MethodGet, "/api/server/web-providers", nil)
	responseCode(t, rec, http.StatusOK)
	var got struct {
		Providers []WebProvider `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Providers) < 1 {
		t.Fatalf("providers = %v, want at least one row: %s", got.Providers, rec.Body)
	}
	if got.Providers[0].ID != "tavily" || !slices.Contains(got.Providers[0].Domains, "api.tavily.com") {
		t.Errorf("providers[0] = %+v, want Tavily with api.tavily.com", got.Providers[0])
	}
	if !strings.Contains(got.Providers[0].Blurb, "Recommended") {
		t.Errorf("providers[0].blurb = %q, want the Recommended line", got.Providers[0].Blurb)
	}
}
