package webpipe

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const extractDoc = `<html><head><title>Page Title</title>` +
	`<script>var secretKey = 1;</script><style>body{color:red}</style></head>` +
	`<body><nav><a>menu-item</a></nav><main><p>Hello   world</p>` +
	`<p>Second&#39;s line</p></main><footer>footer-text</footer></body></html>`

// TestExtractFallsBackWithoutReader pins the never-fail rule: with the reader
// sidecar down (closed port, or unconfigured), extraction degrades to the Go
// stripHTML fallback — script/style/nav/footer gone, entities decoded,
// whitespace collapsed, title kept — and the request logs the degradation
// instead of erroring.
func TestExtractFallsBackWithoutReader(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	logs := &logBox{}
	p := New(Config{ReaderURL: deadURL, Logf: logs.add})

	title, text := p.extractText([]byte(extractDoc))
	if title != "Page Title" {
		t.Errorf("title = %q, want \"Page Title\"", title)
	}
	for _, want := range []string{"Hello world", "Second's line", "Page Title"} {
		if !strings.Contains(text, want) {
			t.Errorf("fallback text %q missing %q", text, want)
		}
	}
	for _, banned := range []string{"secretKey", "color:red", "menu-item", "footer-text", "  "} {
		if strings.Contains(text, banned) {
			t.Errorf("fallback text %q still contains %q", text, banned)
		}
	}
	if !strings.Contains(logs.joined(), "extract: reader unavailable, using fallback") {
		t.Errorf("fallback was not logged: %s", logs.joined())
	}

	// Unconfigured reader: same fallback, no crash.
	p2 := New(Config{})
	t2, x2 := p2.extractText([]byte(extractDoc))
	if t2 != "Page Title" || !strings.Contains(x2, "Hello world") {
		t.Errorf("fallback without ReaderURL = (%q, %q)", t2, x2)
	}

	// stripHTML directly: entity decoding and block dropping are pinned.
	st, sx := stripHTML([]byte(`<title>A &amp; B</title><p>x &lt; y &nbsp;z &quot;q&quot;</p><!--gone--><div>tail</div>`))
	if st != "A & B" {
		t.Errorf("stripHTML title = %q, want \"A & B\"", st)
	}
	if strings.Contains(sx, "gone") || !strings.Contains(sx, "x < y") || !strings.Contains(sx, "z \"q\"") || !strings.Contains(sx, "tail") {
		t.Errorf("stripHTML text = %q", sx)
	}
}

// TestExtractUsesReaderService pins the primary leg: POST to <ReaderURL>/,
// response body is the text, title still taken from the page, no fallback
// log.
func TestExtractUsesReaderService(t *testing.T) {
	reader, hits := fakeReader(t, "reader-extracted\nsecond line")
	p := New(Config{ReaderURL: reader.URL})

	title, text := p.extractText([]byte(extractDoc))
	if title != "Page Title" || !strings.HasPrefix(text, "reader-extracted") {
		t.Fatalf("reader extraction = (%q, %q)", title, text)
	}
	if hits.Load() == 0 {
		t.Fatal("the reader leg was never called")
	}
}
