package webpipe

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
)

// maxText mirrors the asb-webfetch-mcp.py MAX_TEXT const (200000): the text
// the agent receives is clamped identically on both sides of the wire.
const maxText = 200000

// clampText caps the reply text at maxText runes with the helper's own
// "\n[truncated]" tail.
func clampText(s string) string {
	r := []rune(s)
	if len(r) <= maxText {
		return s
	}
	return string(r[:maxText]) + "\n[truncated]"
}

// extractText turns fetched HTML into (title, text). Primary leg: the
// egress-less trafilatura sidecar (proven contract: POST the raw body to
// <ReaderURL>/, text/plain reply; GET / is its "ok" health). Any reader
// failure degrades to the crude Go fallback — the request is never failed
// just because the reader is down.
func (p *Pipe) extractText(html []byte) (title, text string) {
	if p.cfg.ReaderURL != "" {
		req, err := http.NewRequest(http.MethodPost, p.cfg.ReaderURL+"/", bytes.NewReader(html))
		if err == nil {
			req.Header.Set("Content-Type", "text/plain; charset=utf-8")
			resp, err := p.reader.Do(req)
			if err == nil {
				defer resp.Body.Close()
				if resp.StatusCode < 400 {
					var buf bytes.Buffer
					if _, rerr := buf.ReadFrom(resp.Body); rerr == nil {
						// trafilatura replies with the text only; the title
						// is taken from the page ourselves.
						return findTitle(html), strings.TrimSpace(buf.String())
					}
				}
			}
		}
		p.logf("extract: reader unavailable, using fallback")
	}
	return stripHTML(html)
}

var (
	htmlCommentsRe = regexp.MustCompile(`(?s)<!--.*?-->`)
	// Block elements that are never the article: scripts, styles, chrome.
	// (RE2 has no backreferences, so one pair per tag.)
	scriptRe   = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>`)
	styleRe    = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>`)
	navRe      = regexp.MustCompile(`(?is)<nav\b[^>]*>.*?</nav\s*>`)
	footerRe   = regexp.MustCompile(`(?is)<footer\b[^>]*>.*?</footer\s*>`)
	titleRe    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	tagRe      = regexp.MustCompile(`(?s)<[^>]*>`)
	entitiesRe = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">",
		"&quot;", `"`, "&#39;", "'", "&apos;", "'", "&nbsp;", " ")
)

// findTitle returns the decoded <title> text of a document (empty when none).
func findTitle(html []byte) string {
	m := titleRe.FindSubmatch(html)
	if m == nil {
		return ""
	}
	return collapseText(tagRe.ReplaceAllString(string(m[1]), " "))
}

// collapseText decodes entities and collapses all whitespace runs.
func collapseText(s string) string {
	return strings.Join(strings.Fields(entitiesRe.Replace(s)), " ")
}

// stripHTML is the crude Go fallback extractor: drop script/style/nav/footer
// and comments, keep the <title> (first, mirroring the reader's
// include_title), strip every remaining tag, decode basic entities, collapse
// whitespace. Degraded but honest.
func stripHTML(html []byte) (title, text string) {
	doc := htmlCommentsRe.ReplaceAll(html, nil)
	title = findTitle(doc)
	doc = titleRe.ReplaceAll(doc, nil)
	for _, block := range []*regexp.Regexp{scriptRe, styleRe, navRe, footerRe} {
		doc = block.ReplaceAll(doc, nil)
	}
	// Any opening block left unclosed still has its contents dropped by the
	// tag strip; the fallback makes no pretence at parsing.
	text = collapseText(tagRe.ReplaceAllString(string(doc), " "))
	if title != "" {
		text = strings.TrimSpace(title + " " + text)
	}
	return title, text
}
