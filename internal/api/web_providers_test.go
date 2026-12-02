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

// TestWebProvidersCatalog pins the catalog shipped after the Task-1 keyless
// probes (2026-12-02): every row passed both the search leg and the
// page-read leg from the dev host. Tavily leads; the blurbs are the exact
// user-visible copy from the plan. Exa's row carries mcp.exa.ai, not the
// planned api.exa.ai, because api.exa.ai answers 402 (x402 paywall) while
// the MCP host answers both legs keyless — domains are pinned per probe
// evidence, and the panel must treat this list as the only source of hosts.
func TestWebProvidersCatalog(t *testing.T) {
	got := webProviders()
	if len(got) < 1 {
		t.Fatalf("webProviders() returned %d entries, want at least 1", len(got))
	}
	if got[0].ID != "tavily" {
		t.Errorf("providers[0].id = %q, want tavily (the anchor provider ships first)", got[0].ID)
	}
	if !slices.Contains(got[0].Domains, "api.tavily.com") {
		t.Errorf("tavily domains = %v, want them to contain api.tavily.com", got[0].Domains)
	}
	for _, row := range got {
		if row.ID == "" || row.Label == "" || row.Blurb == "" || len(row.Domains) == 0 {
			t.Errorf("catalog row %+v has an empty field", row)
		}
	}
	want := []struct {
		id, label, blurb string
		domains          []string
	}{
		{"tavily", "Tavily", "Free, no account. Searches the web and reads pages through Tavily. Recommended.", []string{"api.tavily.com"}},
		{"firecrawl", "Firecrawl", "Free, no account. Searches and reads via Firecrawl — an alternative if Tavily is busy.", []string{"api.firecrawl.dev"}},
		{"exa", "Exa", "Free, no account. Searches and reads via Exa — finds pages by meaning, not just words.", []string{"mcp.exa.ai"}},
	}
	rows := make([]WebProvider, 0, len(want))
	for _, w := range want {
		row, ok := webProviderByID(w.id)
		if !ok {
			t.Fatalf("catalog has no %q row after the probes passed", w.id)
		}
		rows = append(rows, row)
	}
	if len(rows) != len(want) {
		t.Fatalf("catalog rows = %+v, want the three verified providers", got)
	}
	for i, w := range want {
		row := rows[i]
		if row.Label != w.label || row.Blurb != w.blurb {
			t.Errorf("%s label/blurb = %q / %q, want %q / %q", w.id, row.Label, row.Blurb, w.label, w.blurb)
		}
		if !slices.Contains(row.Domains, w.domains[0]) {
			t.Errorf("%s domains = %v, want them to contain %s", w.id, row.Domains, w.domains[0])
		}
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
	for _, id := range []string{"bogus", "", "Tavily", "parallel"} {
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
