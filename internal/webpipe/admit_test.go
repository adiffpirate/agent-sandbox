package webpipe

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	asbnet "github.com/adiffpirate/agent-sandbox/internal/net"
)

// pythonIsAllowed evaluates hostproxy's embedded is_allowed (the very script
// the guest whitelist proxy runs) against a temp whitelist — the reuse-test
// that pins hostListed to the partner-facing proxy matcher (hostproxy.go
// L51-62, load_whitelist semantics included).
func pythonIsAllowed(t *testing.T, whitelist []string, host string) bool {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "host_proxy.py"), []byte(asbnet.HostProxyScript), 0o644); err != nil {
		t.Fatal(err)
	}
	wl := filepath.Join(dir, "whitelist.txt")
	if err := os.WriteFile(wl, []byte(strings.Join(whitelist, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := fmt.Sprintf(
		"import sys; sys.argv = ['host_proxy.py', '0', %s]; "+
			"sys.path.insert(0, %s); import host_proxy; print(host_proxy.is_allowed(%s))",
		strconv.Quote(wl), strconv.Quote(dir), strconv.Quote(host))
	out, err := exec.Command("python3", "-c", code).CombinedOutput()
	if err != nil {
		t.Fatalf("python3 host_proxy.is_allowed(%q): %v\n%s", host, err, out)
	}
	switch strings.TrimSpace(string(out)) {
	case "True":
		return true
	case "False":
		return false
	default:
		t.Fatalf("python is_allowed(%q) = %q", host, out)
	}
	return false
}

// TestHostListedMatchesProxyScript walks the SAME suffix matrix the python
// matcher produces: entry example.com admits api.example.com and the bare
// host, but the look-alikes notexample.com / apixexample.com /
// example.com.attacker.test must stay out, and entries ride case +
// trailing-dot normalization.
func TestHostListedMatchesProxyScript(t *testing.T) {
	domains := []string{"Example.COM", "api.example.com", "bbc.co.uk."}
	cases := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"EXAMPLE.COM", true},
		{"example.com.", true},
		{"api.example.com", true},
		{"deep.sub.example.com", true},
		{"x.y.example.com", true},
		{"bbc.co.uk", true},
		{"news.bbc.co.uk", true},
		{"notexample.com", false},
		{"apixexample.com", false},
		{"sub.notexample.com", false},
		{"example.com.attacker.test", false},
		{"example.co", false},
		{"com", false},
		{"", false},
	}
	for _, tc := range cases {
		t.Run(tc.host, func(t *testing.T) {
			if got := hostListed(tc.host, domains); got != tc.want {
				t.Errorf("hostListed(%q) = %v, want %v", tc.host, got, tc.want)
			}
			if got := pythonIsAllowed(t, domains, tc.host); got != tc.want {
				t.Errorf("python is_allowed(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

// TestAdmitMatrixModes pins §6 admission per network mode BEFORE any
// transport: model-only gates on the ledger, sites gates on the ledger OR the
// whitelist matcher (the web add-on's promise — any URL this pipe's own
// searches returned — must hold in every mode, whitelist or not), all admits,
// and scheme + .onion rules apply everywhere.
func TestAdmitMatrixModes(t *testing.T) {
	const sentence = "fetch refused: that URL was not returned by a recent search on this sandbox. Search first with the web tool (a site: query works), then read one of the URLs it returns."

	logs := &logBox{}
	modelOnly := New(Config{Mode: "model-only", Logf: logs.add})
	modelOnly.ledger.Add([]string{"https://example.com/page?x=1#frag"})

	sites := New(Config{Mode: "sites", Domains: []string{"example.com", "api.example.com"}, Logf: logs.add})
	// A sites box whose whitelist does NOT contain the searched host: the
	// ledger alone must admit it (the add-on promise), and the refusal for
	// anything off-ledger AND off-whitelist must be the single taught-flow
	// sentence, not a whitelist plea that invites domain hoarding.
	sitesLedger := New(Config{Mode: "sites", Logf: logs.add})
	sitesLedger.ledger.Add([]string{"https://searched.test/page"})

	all := New(Config{Mode: "all", Logf: logs.add})
	allTor := New(Config{Mode: "all", TorProxyURL: "socks5h://127.0.0.1:9050", Logf: logs.add})

	cases := []struct {
		name      string
		p         *Pipe
		url       string
		wantAllow bool
		wantMsg   string // exact refusal body when denied
	}{
		{"model-only ledger hit", modelOnly, "https://example.com/page?x=1", true, ""},
		{"model-only scheme-insensitive hit", modelOnly, "http://example.com/page?x=1", true, ""},
		{"model-only ledger miss", modelOnly, "https://example.com/other", false, sentence},
		{"model-only query differs", modelOnly, "https://example.com/page?x=2", false, sentence},
		{"sites exact host", sites, "https://example.com/anything", true, ""},
		{"sites suffix child", sites, "https://deep.sub.example.com/x", true, ""},
		{"sites entry listed bare", sites, "https://api.example.com/x", true, ""},
		{"sites case + trailing dot", sites, "https://EXAMPLE.COM./x", true, ""},
		{"sites port rides host rule", sites, "http://api.example.com:8080/x", true, ""},
		{"sites near-miss notexample", sites, "https://notexample.com/x", false, ""},
		{"sites near-miss apix", sites, "https://apixexample.com/x", false, ""},
		{"sites prefix attack", sites, "https://example.com.attacker.test/x", false, ""},
		{"sites ledger hit off-whitelist", sitesLedger, "https://searched.test/page", true, ""},
		{"sites ledger hit scheme-insensitive", sitesLedger, "http://searched.test/page", true, ""},
		{"sites off-ledger off-whitelist", sitesLedger, "https://never.test/x", false, sentence},
		{"sites ledger miss query differs", sitesLedger, "https://searched.test/other", false, sentence},
		{"all admits anything", all, "https://anywhere.test/whatever", true, ""},
		{"scheme rejected in model-only", modelOnly, "ftp://example.com/page", false, "only http and https URLs can be read"},
		{"scheme rejected in all-mode", all, "javascript:alert(1)", false, "only http and https URLs can be read"},
		{"hostless rejected", all, "https://", false, "only http and https URLs can be read"},
		{".onion without tor leg", all, "http://tor-site.onion/page", false, ".onion needs the tor leg"},
		{".onion with live tor", allTor, "http://tor-site.onion/page", true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.p.admit(tc.url)
			if v.allow != tc.wantAllow {
				t.Fatalf("admit(%s) allow = %v, want %v (msg %q)", tc.url, v.allow, tc.wantAllow, v.msg)
			}
			if !tc.wantAllow {
				if tc.wantMsg != "" && v.msg != tc.wantMsg {
					t.Errorf("refusal for %s = %q, want %q", tc.url, v.msg, tc.wantMsg)
				}
				if v.msg == "" {
					t.Errorf("refusal for %s carries no message", tc.url)
				}
			}
		})
	}

	if !strings.Contains(logs.joined(), "all-mode box") {
		t.Errorf("all-mode admission was not logged with \"all-mode box\": %s", logs.joined())
	}
}
