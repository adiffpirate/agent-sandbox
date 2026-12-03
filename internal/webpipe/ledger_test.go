package webpipe

import (
	"testing"
	"time"
)

func key(t *testing.T, raw string) string {
	t.Helper()
	k, ok := normalize(raw)
	if !ok {
		t.Fatalf("normalize(%q) rejected a valid http url", raw)
	}
	return k
}

// TestLedgerNormalizeMatch pins the ledger key semantics: scheme-insensitive
// host+path+query with the host lowercased, trailing dots and default ports
// stripped, and fragments dropped.
func TestLedgerNormalizeMatch(t *testing.T) {
	equal := []struct{ a, b string }{
		{"http://example.com/a?b=1#frag", "https://example.com/a?b=1"},                       // scheme-insensitive, fragment dropped
		{"http://example.com:80/x", "http://example.com/x"},                                  // default http port
		{"https://example.com:443/x", "http://example.com/x"},                                // default https port
		{"http://Example.COM./x", "http://example.com/x"},                                    // host case + trailing dot
		{"http://example.com", "http://example.com/"},                                        // empty path == /
		{"https://api.example.com/search?q=a%20b", "https://API.example.com/search?q=a%20b"}, // escaped query preserved
		{"http://example.com/A", "http://example.com/A#top"},                                 // path case kept, fragment dropped
	}
	for _, tc := range equal {
		if key(t, tc.a) != key(t, tc.b) {
			t.Errorf("normalize(%q) != normalize(%q)", tc.a, tc.b)
		}
	}
	differ := []struct{ a, b string }{
		{"http://example.com:8080/x", "http://example.com/x"}, // non-default port kept
		{"http://example.com/x?a=1", "http://example.com/x?a=2"},
		{"http://example.com/x", "http://other.com/x"},
		{"http://example.com/x", "http://example.com/y"},
		{"http://example.com/A", "http://example.com/a"},
	}
	for _, tc := range differ {
		if key(t, tc.a) == key(t, tc.b) {
			t.Errorf("normalize(%q) == normalize(%q), want different keys", tc.a, tc.b)
		}
	}
	for _, bad := range []string{"ftp://example.com/x", "mailto:someone@example.com", "//example.com/x", "/just/a/path", "https://"} {
		if _, ok := normalize(bad); ok {
			t.Errorf("normalize(%q) accepted a non-http(s)/hostless url", bad)
		}
	}
}

// TestLedgerTTLCap pins the ledger's TTL-1h/cap-512 LRU behaviour with an
// injected clock: Has refreshes recency but NOT the TTL, Add refreshes both,
// and eviction drops the least recently used entry.
func TestLedgerTTLCap(t *testing.T) {
	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	current := base
	l := newLedger(time.Hour, 3, func() time.Time { return current })

	l.Add([]string{"http://a.test/1", "http://b.test/2", "http://c.test/3"})
	l.Add([]string{"ftp://skip.test/1", "garbage"}) // non-http entries are skipped, never crash

	// Has refreshes recency only.
	current = base.Add(59 * time.Minute)
	if !l.Has(key(t, "http://a.test/1")) {
		t.Fatal("a.test/1 missing at 59 minutes")
	}
	// Capacity eviction takes the least recently used: b (a was just looked up).
	l.Add([]string{"http://d.test/4"})
	if l.Has(key(t, "http://b.test/2")) {
		t.Fatal("b.test/2 survived the cap-3 eviction")
	}
	for _, u := range []string{"http://a.test/1", "http://c.test/3", "http://d.test/4"} {
		if !l.Has(key(t, u)) {
			t.Fatalf("%s missing after eviction", u)
		}
	}

	// TTL is measured from the last Add no matter how often Has looked it up.
	current = base.Add(time.Hour + time.Minute)
	if l.Has(key(t, "http://a.test/1")) {
		t.Fatal("a.test/1 outlived its 1h TTL despite lookups")
	}

	// Re-Add refreshes the TTL.
	current = base
	l.Add([]string{"http://e.test/5"})
	current = base.Add(59 * time.Minute)
	l.Add([]string{"http://e.test/5"})
	current = base.Add(time.Hour + 2*time.Minute)
	if !l.Has(key(t, "http://e.test/5")) {
		t.Fatal("e.test/5 did not get a fresh TTL from its second Add")
	}

	if l.Has("not-a-registered-key") {
		t.Fatal("Has accepted a key that was never added")
	}
}
