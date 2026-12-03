package webpipe

import (
	"container/list"
	"net/url"
	"strings"
	"sync"
	"time"
)

// canonicalHost is the ledger/proxy host identity of a URL: host lowercased
// with trailing dots stripped, plus ":port" unless the port is a scheme
// default (:80/:443 are dropped so http and https variants of one page share
// a key). IPv6 hosts keep their brackets.
func canonicalHost(u *url.URL) string {
	h := strings.ToLower(u.Hostname())
	h = strings.TrimRight(h, ".")
	if h == "" {
		return ""
	}
	if port := u.Port(); port != "" && port != "80" && port != "443" {
		if strings.Contains(h, ":") { // bare IPv6 literal: re-bracket
			h = "[" + h + "]"
		}
		return h + ":" + port
	}
	return h
}

// normalize turns a raw URL into its ledger key: scheme-insensitive
// host+path+query with the fragment dropped (empty path reads as "/"). Only
// http/https URLs with a host have keys; anything else is rejected, which is
// also the pipe-wide scheme rule.
func normalize(rawURL string) (key string, ok bool) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	host := canonicalHost(u)
	if host == "" {
		return "", false
	}
	return host + u.RequestURI(), true
}

type ledgerEntry struct {
	key   string
	added time.Time
}

// Ledger is the per-sandbox search-results set gating /fetch on model-only
// boxes (spec §6): entries expire after ttl (measured from the LAST Add, so
// repeated searches refresh) and the set is capped at capacity entries,
// evicting the least recently used. Has refreshes recency but not the TTL —
// "recent" means recently SEARCHED, not recently asked about.
type Ledger struct {
	mu       sync.Mutex
	ttl      time.Duration
	capacity int
	now      func() time.Time
	order    *list.List // front = most recently used, back = eviction victim
	at       map[string]*list.Element
}

// newLedger takes an injectable clock so the TTL/cap behaviour can be pinned
// without sleeping.
func newLedger(ttl time.Duration, capacity int, now func() time.Time) *Ledger {
	if now == nil {
		now = time.Now
	}
	return &Ledger{ttl: ttl, capacity: capacity, now: now, order: list.New(), at: make(map[string]*list.Element)}
}

// Add records every normalizable result URL, refreshing both TTL and LRU
// recency for repeats, and evicts over-capacity entries from the back.
func (l *Ledger) Add(urls []string) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, raw := range urls {
		key, ok := normalize(raw)
		if !ok {
			continue
		}
		if e, found := l.at[key]; found {
			e.Value.(*ledgerEntry).added = now
			l.order.MoveToFront(e)
			continue
		}
		l.at[key] = l.order.PushFront(&ledgerEntry{key: key, added: now})
		for l.order.Len() > l.capacity {
			back := l.order.Back()
			l.order.Remove(back)
			delete(l.at, back.Value.(*ledgerEntry).key)
		}
	}
}

// Has reports whether the key is present and unexpired, refreshing recency
// (and lazily deleting an expired entry).
func (l *Ledger) Has(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, found := l.at[key]
	if !found {
		return false
	}
	en := e.Value.(*ledgerEntry)
	if l.now().Sub(en.added) > l.ttl {
		l.order.Remove(e)
		delete(l.at, key)
		return false
	}
	l.order.MoveToFront(e)
	return true
}
