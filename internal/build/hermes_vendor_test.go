package build

// Pins for Task 2.1: the Hermes web assets vendored into the golden image.
//
// The manifest pin below is the authoritative table from spike 0.2 (see
// .superpowers/spikes/homebase-hermes.md sections 2.1/2.2): seven CDN URLs
// from the pinned hermes-webui index.html plus the light Prism theme that
// boot.js swaps in at runtime. A guessed hash or a typo must fail here.
//
// The script-execution tests run the rendered Python script with
// ASB_VENDOR_ASSETS_DIR pointed at small deterministic dummy fixtures, so no
// test ever touches the network. python3 is skipped only when unavailable
// (the unit gate has it).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// SHA-256 of the pinned-tag fixture files (hermes-webui v0.52.735, fetched
// 2026-12-17; matches spike 0.2 /tmp/opencode/spike02/src).
const (
	hermesFixtureIndexSHA256 = "b69e9ddb972150145f8a227de5a1ec003a9b41ebed49252c7853424318f353a0"
	hermesFixtureBootSHA256  = "1340d7a24f2fac544c3749e090b4aff658d102fd9ae784a9cf007cdf85d84edd"
)

var hermesHex64RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// externalAssetRE mirrors the script's post-rewrite guard: external <script
// src> / <link href> references with double-quoted, single-quoted, or
// UNQUOTED attribute values, http/https/protocol-relative included
// (case-insensitive; <a href> anchors are not asset tags and never match).
var externalAssetRE = regexp.MustCompile(`(?i)<(?:script|link)\b[^>]*?\b(?:src|href)\s*=\s*["']?(?:https?:)?//`)

func hermesVendorFixtureDir() string {
	return filepath.Join("..", "..", "tests", "fixtures", "hermes-vendor")
}

func readFixtureAsset(t *testing.T, local string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(hermesVendorFixtureDir(), local))
	if err != nil {
		t.Fatalf("read vendor fixture asset %s: %v", local, err)
	}
	return data
}

// TestHermesVendorManifestPinned is the exact 8-entry pin: order, URL ->
// Local -> SHA256 mapping, URL prefix, clean unique basenames, 64 lowercase
// hex digests, and no collision with the vendor paths the upstream tag
// already ships (katex/js-yaml/smd — spike 0.2 section 2.4).
func TestHermesVendorManifestPinned(t *testing.T) {
	want := []hermesAsset{
		{URL: "https://cdn.jsdelivr.net/npm/xterm@5.3.0/css/xterm.css", Local: "xterm.css", SHA256: "832f3f2c603b43ad4351ff04970150cc7a873014276db126a6065c6dd81e4872"},
		{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism-tomorrow.min.css", Local: "prism-tomorrow.min.css", SHA256: "1b15fe2971998a048aebb60f26f6eed76122071db9ef3b995abd003224f52a98"},
		{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism.min.css", Local: "prism.min.css", SHA256: "928e23e6b9fcef82c5f1d1f05b6f7fc5a6e187c60195e59fbf16fc9d071ee057"},
		{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/components/prism-core.min.js", Local: "prism-core.min.js", SHA256: "e2624d4f66cc5f171cd460896b106630f7666a1e638b42dd9ddefd0ca7758683"},
		{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/plugins/autoloader/prism-autoloader.min.js", Local: "prism-autoloader.min.js", SHA256: "0233342795c86e2079f7406bce72c481918b9ce416aedeb6b37044abae50fc8d"},
		{URL: "https://cdn.jsdelivr.net/npm/xterm@5.3.0/lib/xterm.js", Local: "xterm.js", SHA256: "f0aea0f75f48559013ae6643c2479dd737d26da42d5524e6d2b70915ae6523c7"},
		{URL: "https://cdn.jsdelivr.net/npm/xterm-addon-fit@0.8.0/lib/xterm-addon-fit.js", Local: "xterm-addon-fit.js", SHA256: "10f3194c5f17c1786fb7d5db865c1ec8539b6736a318063fd38bdaaf7c46848f"},
		{URL: "https://cdn.jsdelivr.net/npm/xterm-addon-web-links@0.9.0/lib/xterm-addon-web-links.js", Local: "xterm-addon-web-links.js", SHA256: "d67624ab0e89e1d2ee27b64cc6e9283f4ce206d7343429d87d95370b0c971824"},
	}
	if len(hermesVendorAssets) != len(want) {
		t.Fatalf("manifest has %d entries, want %d", len(hermesVendorAssets), len(want))
	}
	for i, w := range want {
		got := hermesVendorAssets[i]
		if got != w {
			t.Errorf("manifest entry %d = %+v, want %+v", i, got, w)
		}
	}
	// Structural invariants (would also hold for a reordered manifest).
	seenURL := map[string]bool{}
	seenLocal := map[string]bool{}
	upstreamVendorNames := map[string]bool{
		"smd.min.js": true, "js-yaml.min.js": true, "katex.min.css": true, "katex.min.js": true,
	}
	for _, a := range hermesVendorAssets {
		if !strings.HasPrefix(a.URL, "https://cdn.jsdelivr.net/") {
			t.Errorf("manifest URL is not a jsdelivr https URL: %q", a.URL)
		}
		if a.Local == "" || a.Local == "." || a.Local == ".." ||
			strings.ContainsAny(a.Local, `/\`) || a.Local != filepath.Base(a.Local) {
			t.Errorf("manifest Local is not a clean basename: %q", a.Local)
		}
		if !hermesHex64RE.MatchString(a.SHA256) {
			t.Errorf("manifest SHA256 is not 64 lowercase hex chars for %s: %q", a.Local, a.SHA256)
		}
		if seenURL[a.URL] {
			t.Errorf("duplicate manifest URL: %q", a.URL)
		}
		seenURL[a.URL] = true
		if seenLocal[a.Local] {
			t.Errorf("duplicate manifest Local: %q", a.Local)
		}
		seenLocal[a.Local] = true
		if upstreamVendorNames[a.Local] {
			t.Errorf("manifest Local %q collides with an upstream-vendored path (spike 0.2 section 2.4)", a.Local)
		}
	}
}

// TestHermesWebuiFixturesMatchPinnedTag proves the fixture index.html /
// boot.js are byte-identical to the spike 0.2 pinned-tag captures.
func TestHermesWebuiFixturesMatchPinnedTag(t *testing.T) {
	for name, want := range map[string]string{
		"hermes-webui-index.html": hermesFixtureIndexSHA256,
		"hermes-webui-boot.js":    hermesFixtureBootSHA256,
	} {
		sum := sha256.Sum256(readFixture(t, name))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("fixture %s sha256 = %s, want %s", name, got, want)
		}
	}
}

// TestHermesWebuiFixtureCDNReferences pins what the rewrite operates on:
// exactly the 7 manifest URLs in index.html and exactly the 2 theme URLs in
// boot.js (spike 0.2 sections 2.1/2.2). prism.min.css exists ONLY in
// boot.js — that is why the light theme is the 8th manifest entry.
func TestHermesWebuiFixtureCDNReferences(t *testing.T) {
	index := string(readFixture(t, "hermes-webui-index.html"))
	boot := string(readFixture(t, "hermes-webui-boot.js"))
	if n := strings.Count(index, "cdn.jsdelivr.net"); n != 7 {
		t.Errorf("fixture index.html has %d cdn.jsdelivr.net references, want 7", n)
	}
	if n := strings.Count(boot, "cdn.jsdelivr.net"); n != 2 {
		t.Errorf("fixture boot.js has %d cdn.jsdelivr.net references, want 2", n)
	}
	themeTomorrow := "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism-tomorrow.min.css"
	themeLight := "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism.min.css"
	if !strings.Contains(boot, themeTomorrow) || !strings.Contains(boot, themeLight) {
		t.Error("fixture boot.js is missing a Prism theme URL")
	}
	if strings.Contains(index, themeLight) {
		t.Error("fixture index.html unexpectedly contains the light theme URL")
	}
	for _, a := range hermesVendorAssets {
		inIndex := strings.Contains(index, a.URL)
		inBoot := strings.Contains(boot, a.URL)
		if !inIndex && !inBoot {
			t.Errorf("manifest URL referenced by neither fixture file: %s", a.URL)
		}
		if a.Local == "prism.min.css" && !inBoot {
			t.Error("light theme URL must be in the boot.js fixture")
		}
	}
}

// TestExternalAssetRE pins the Go mirror of the script's post-rewrite
// guard: it must catch external <script src> / <link href> references in
// EVERY quoting form (double-quoted, single-quoted, unquoted) and both URL
// forms (https and protocol-relative), case-insensitively — and must NOT
// match legitimate non-asset references: the <a href="https://github.com/...">
// help anchors the pinned fixture ships, or the root-relative
// /static/vendor/ paths the rewrite produces.
func TestExternalAssetRE(t *testing.T) {
	matches := []string{
		`<script src="https://cdn.jsdelivr.net/npm/x@1.0.0/x.js"></script>`,
		`<link id="t" rel="stylesheet" href="https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism.min.css">`,
		`<script src='https://evil.example/x.js'></script>`,
		`<script src=https://evil.example/x.js></script>`,
		`<script src=//evil.example/x.js></script>`,
		`<link href=//evil.example/x.css rel=stylesheet>`,
		`<link href="//evil.example/x.css" rel="stylesheet">`,
		`<SCRIPT SRC="HTTPS://evil.example/x.js"></SCRIPT>`,
		`<link HREF="HTTPS://evil.example/x.css">`,
		"<script\n  src\n  =\n  \"https://evil.example/x.js\">",
	}
	for _, s := range matches {
		if m := externalAssetRE.FindString(s); m == "" {
			t.Errorf("externalAssetRE missed an external asset tag: %q", s)
		}
	}
	noMatch := []string{
		`<a href="https://github.com/nesquena/hermes-webui/issues" target="_blank">issues</a>`,
		`<a href="//github.com/nesquena/hermes-webui">x</a>`,
		`<script src="/static/vendor/xterm.js"></script>`,
		`<link rel="stylesheet" href="/static/vendor/prism-tomorrow.min.css">`,
		`<script>var note = "//cdn.example.com/x";</script>`,
	}
	for _, s := range noMatch {
		if m := externalAssetRE.FindString(s); m != "" {
			t.Errorf("externalAssetRE matched a non-asset reference %q: %q", s, m)
		}
	}
	// The pinned fixture's own github help anchor must not trip the guard,
	// while every pre-rewrite CDN asset tag in it must.
	index := string(readFixture(t, "hermes-webui-index.html"))
	anchor := `<a href="https://github.com/nesquena/hermes-webui/issues"`
	at := strings.Index(index, anchor)
	if at < 0 {
		t.Fatal("pinned fixture lost its github help anchor")
	}
	if m := externalAssetRE.FindString(index[at : at+len(anchor)]); m != "" {
		t.Errorf("externalAssetRE matched the fixture's legitimate anchor: %q", m)
	}
	matched := 0
	for _, a := range hermesVendorAssets {
		for _, line := range strings.Split(index, "\n") {
			if strings.Contains(line, a.URL) && externalAssetRE.MatchString(line) {
				matched++
				break
			}
		}
	}
	if matched != 7 {
		t.Errorf("externalAssetRE matched %d of the 7 fixture CDN asset-tag lines, want 7", matched)
	}
}

// TestHermesVendorScriptRendersProductionManifest: the shipped script must
// embed every production manifest entry and a python3 shebang.
func TestHermesVendorScriptRendersProductionManifest(t *testing.T) {
	script := hermesVendorScript()
	if !strings.HasPrefix(script, "#!/usr/bin/env python3\n") {
		t.Error("rendered vendor script does not start with a python3 shebang")
	}
	for _, a := range hermesVendorAssets {
		if !strings.Contains(script, a.URL) {
			t.Errorf("script does not embed manifest URL %s", a.URL)
		}
		if !strings.Contains(script, a.Local) {
			t.Errorf("script does not embed manifest local %s", a.Local)
		}
		if !strings.Contains(script, a.SHA256) {
			t.Errorf("script does not embed manifest SHA256 for %s", a.Local)
		}
	}
}

// testVendorManifest derives the production manifest with SHA256 replaced by
// the digest of the deterministic dummy fixture bytes, so script tests never
// fetch anything.
func testVendorManifest(t *testing.T) []hermesAsset {
	t.Helper()
	out := make([]hermesAsset, len(hermesVendorAssets))
	for i, a := range hermesVendorAssets {
		sum := sha256.Sum256(readFixtureAsset(t, a.Local))
		out[i] = hermesAsset{URL: a.URL, Local: a.Local, SHA256: hex.EncodeToString(sum[:])}
	}
	return out
}

// newVendorRoot builds a temp hermes-webui root from the pinned fixtures.
func newVendorRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	staticDir := filepath.Join(root, "static")
	if err := os.MkdirAll(staticDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for fixture, dest := range map[string]string{
		"hermes-webui-index.html": filepath.Join(staticDir, "index.html"),
		"hermes-webui-boot.js":    filepath.Join(staticDir, "boot.js"),
	} {
		if err := os.WriteFile(dest, readFixture(t, fixture), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runVendorScript renders the script with the given manifest and runs it via
// python3 against root, with ASB_VENDOR_ASSETS_DIR pointing at the dummy
// fixture assets (no network). Returns combined output and the exit error.
func runVendorScript(t *testing.T, manifest []hermesAsset, root string) (string, error) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skipf("python3 unavailable, cannot run the vendor script test: %v", err)
	}
	script, err := renderHermesVendorScript(manifest)
	if err != nil {
		t.Fatalf("render vendor script: %v", err)
	}
	scriptPath := filepath.Join(t.TempDir(), "agent-sandbox-vendor-hermes.py")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	assetsDir, err := filepath.Abs(hermesVendorFixtureDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, scriptPath, "--root", root)
	cmd.Env = append(os.Environ(), "ASB_VENDOR_ASSETS_DIR="+assetsDir)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestHermesVendorScriptRewritesPinnedFixture is the acceptance run: the
// script must vendor all 8 dummy assets and rewrite index.html + boot.js
// with zero CDN references left, preserving every other byte exactly.
func TestHermesVendorScriptRewritesPinnedFixture(t *testing.T) {
	root := newVendorRoot(t)
	origIndex := string(readFixture(t, "hermes-webui-index.html"))
	origBoot := string(readFixture(t, "hermes-webui-boot.js"))

	out, err := runVendorScript(t, testVendorManifest(t), root)
	if err != nil {
		t.Fatalf("vendor script failed: %v\noutput:\n%s", err, out)
	}
	// The exact build-log contract: one trimmed line with the pinned counts
	// (8 manifest assets; 7 URL rewrites in index.html, 2 in boot.js). The
	// golden build and the operator grep the serial log for this marker.
	if want := "HERMES-VENDORED assets=8 index.html=7 boot.js=2"; strings.TrimSpace(out) != want {
		t.Errorf("success marker line = %q, want %q", strings.TrimSpace(out), want)
	}
	if strings.Contains(out, "cdn.jsdelivr.net") {
		t.Errorf("script output leaked a CDN URL:\n%s", out)
	}

	vendorDir := filepath.Join(root, "static", "vendor")
	info, err := os.Stat(vendorDir)
	if err != nil {
		t.Fatalf("vendor dir not created: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o755 {
		t.Errorf("vendor dir mode = %04o, want 0755", mode)
	}
	entries, err := os.ReadDir(vendorDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(hermesVendorAssets) {
		t.Fatalf("vendor dir has %d files, want %d", len(entries), len(hermesVendorAssets))
	}
	for _, a := range hermesVendorAssets {
		path := filepath.Join(vendorDir, a.Local)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("vendor/%s not written: %v", a.Local, err)
			continue
		}
		if want := readFixtureAsset(t, a.Local); !bytes.Equal(got, want) {
			t.Errorf("vendor/%s bytes differ from the fixture source", a.Local)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := fi.Mode().Perm(); mode != 0o644 {
			t.Errorf("vendor/%s mode = %04o, want 0644", a.Local, mode)
		}
	}

	// Expected result: the fixtures with every manifest URL replaced by its
	// root-relative vendor path — byte equality pins that all local
	// non-CDN content survived untouched.
	wantIndex, wantBoot := origIndex, origBoot
	indexURLs, bootURLs := 0, 0
	for _, a := range hermesVendorAssets {
		repl := "/static/vendor/" + a.Local
		if strings.Contains(wantIndex, a.URL) {
			wantIndex = strings.ReplaceAll(wantIndex, a.URL, repl)
			indexURLs++
		}
		if strings.Contains(wantBoot, a.URL) {
			wantBoot = strings.ReplaceAll(wantBoot, a.URL, repl)
			bootURLs++
		}
	}
	if indexURLs != 7 {
		t.Errorf("expected 7 of the manifest URLs in index.html, derived %d", indexURLs)
	}
	if bootURLs != 2 {
		t.Errorf("expected both theme URLs in boot.js, derived %d", bootURLs)
	}

	gotIndex, err := os.ReadFile(filepath.Join(root, "static", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotIndex) != wantIndex {
		t.Error("rewritten index.html differs from the expected rewrite (local content must be preserved byte-for-byte)")
	}
	gotBoot, err := os.ReadFile(filepath.Join(root, "static", "boot.js"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBoot) != wantBoot {
		t.Error("rewritten boot.js differs from the expected rewrite")
	}

	// Explicit guards (also implied by byte equality, pinned for clarity).
	for _, a := range hermesVendorAssets {
		if a.Local == "prism.min.css" {
			continue // light theme only exists in boot.js
		}
		if !strings.Contains(string(gotIndex), "/static/vendor/"+a.Local) {
			t.Errorf("rewritten index.html lacks /static/vendor/%s", a.Local)
		}
	}
	for _, local := range []string{"prism-tomorrow.min.css", "prism.min.css"} {
		if !strings.Contains(string(gotBoot), "/static/vendor/"+local) {
			t.Errorf("rewritten boot.js lacks /static/vendor/%s", local)
		}
	}
	if strings.Contains(string(gotIndex), "cdn.jsdelivr.net") || strings.Contains(string(gotBoot), "cdn.jsdelivr.net") {
		t.Error("rewritten files still reference cdn.jsdelivr.net")
	}
	if m := externalAssetRE.FindString(string(gotIndex)); m != "" {
		t.Errorf("rewritten index.html still carries an external asset tag: %s", m)
	}
	if m := externalAssetRE.FindString(string(gotBoot)); m != "" {
		t.Errorf("rewritten boot.js still carries an external asset tag: %s", m)
	}
	// The fixture's legitimate <a href="https://github.com/..."> help
	// anchors are not asset references: they must survive the rewrite
	// byte-for-byte (implied by the equality above; pinned for clarity).
	if !strings.Contains(string(gotIndex), `<a href="https://github.com/nesquena/hermes-webui/issues"`) {
		t.Error("rewritten index.html lost the fixture's github help anchor")
	}

	// Atomic replace left no temp files behind in static/.
	staticEntries, err := os.ReadDir(filepath.Join(root, "static"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range staticEntries {
		if strings.HasPrefix(e.Name(), ".agent-sandbox-tmp-") {
			t.Errorf("atomic write left temp file %s behind", e.Name())
		}
	}
}

// TestHermesVendorScriptChecksumMismatch: a wrong pin must fail the run,
// leave index.html untouched, and never write the mismatched asset.
func TestHermesVendorScriptChecksumMismatch(t *testing.T) {
	root := newVendorRoot(t)
	manifest := testVendorManifest(t)
	manifest[0].SHA256 = strings.Repeat("0", 64) // valid hex, wrong bytes
	origIndex := string(readFixture(t, "hermes-webui-index.html"))

	out, err := runVendorScript(t, manifest, root)
	if err == nil {
		t.Fatalf("expected nonzero exit on checksum mismatch, got success:\n%s", out)
	}
	if !strings.Contains(out, "SHA-256 mismatch") {
		t.Errorf("error output does not name the mismatch:\n%s", out)
	}
	got, err := os.ReadFile(filepath.Join(root, "static", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != origIndex {
		t.Error("index.html was modified despite the failed run")
	}
	if _, err := os.Stat(filepath.Join(root, "static", "vendor", manifest[0].Local)); !os.IsNotExist(err) {
		t.Error("the mismatched asset was written to the vendor dir")
	}
}

// TestHermesVendorScriptLeftoverCDNURL: an unmanifested CDN reference in
// index.html must abort the rewrite (the file is written atomically only
// after all guards pass).
func TestHermesVendorScriptLeftoverCDNURL(t *testing.T) {
	root := newVendorRoot(t)
	indexPath := filepath.Join(root, "static", "index.html")
	orig, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	patched := string(orig) + "\n<script src=\"https://cdn.jsdelivr.net/npm/evil@1.0.0/evil.js\"></script>\n"
	if err := os.WriteFile(indexPath, []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runVendorScript(t, testVendorManifest(t), root)
	if err == nil {
		t.Fatalf("expected nonzero exit on leftover CDN URL, got success:\n%s", out)
	}
	if !strings.Contains(out, "cdn.jsdelivr.net") {
		t.Errorf("error output does not name the leftover CDN:\n%s", out)
	}
	got, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != patched {
		t.Error("index.html was rewritten despite the leftover CDN URL")
	}
}

// TestHermesVendorScriptLeftoverExternalUnquotedTag: the post-rewrite guard
// must catch external asset tags with UNQUOTED attribute values too (the
// quoted-only regex let <script src=https://...> sail through the rewrite).
// The run must abort before writing anything, naming the leftover tag, and
// leave index.html untouched.
func TestHermesVendorScriptLeftoverExternalUnquotedTag(t *testing.T) {
	root := newVendorRoot(t)
	indexPath := filepath.Join(root, "static", "index.html")
	orig, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	patched := string(orig) + "\n<script src=https://evil.example/x.js></script>\n"
	if err := os.WriteFile(indexPath, []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runVendorScript(t, testVendorManifest(t), root)
	if err == nil {
		t.Fatalf("expected nonzero exit on leftover unquoted external tag, got success:\n%s", out)
	}
	if !strings.Contains(out, "external asset tag") {
		t.Errorf("error output does not name the leftover external asset tag:\n%s", out)
	}
	if !strings.Contains(out, "index.html") {
		t.Errorf("error output does not name the file carrying the leftover tag:\n%s", out)
	}
	got, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != patched {
		t.Error("index.html was rewritten despite the leftover external asset tag")
	}
}

// TestHermesVendorScriptManifestURLAbsent: if the UI no longer references a
// pinned URL (Hermes pin drift), the script must fail before rewriting.
func TestHermesVendorScriptManifestURLAbsent(t *testing.T) {
	root := newVendorRoot(t)
	indexPath := filepath.Join(root, "static", "index.html")
	orig, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	missing := "https://cdn.jsdelivr.net/npm/xterm@5.3.0/css/xterm.css"
	patched := strings.Replace(string(orig), missing, "", 1)
	if patched == string(orig) {
		t.Fatal("fixture does not contain the URL to strip")
	}
	if err := os.WriteFile(indexPath, []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runVendorScript(t, testVendorManifest(t), root)
	if err == nil {
		t.Fatalf("expected nonzero exit when a manifest URL is absent, got success:\n%s", out)
	}
	if !strings.Contains(out, missing) {
		t.Errorf("error output does not name the absent URL:\n%s", out)
	}
	got, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != patched {
		t.Error("index.html was rewritten despite the drift guard firing")
	}
}

// TestHermesVendorScriptBootThemeURLMissing: boot.js must keep BOTH Prism
// theme URLs; _setResolvedTheme reassigns the link at runtime, so a missing
// theme URL is drift that must fail the build (spike 0.2 section 2.2).
func TestHermesVendorScriptBootThemeURLMissing(t *testing.T) {
	root := newVendorRoot(t)
	bootPath := filepath.Join(root, "static", "boot.js")
	orig, err := os.ReadFile(bootPath)
	if err != nil {
		t.Fatal(err)
	}
	// Strip the dark theme URL from boot.js ONLY — it stays in index.html,
	// so the combined-coverage guard passes and the boot.js theme guard
	// must be what fires.
	themeTomorrow := "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism-tomorrow.min.css"
	patched := strings.Replace(string(orig), themeTomorrow, "", 1)
	if patched == string(orig) {
		t.Fatal("fixture boot.js does not contain the theme URL to strip")
	}
	if err := os.WriteFile(bootPath, []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runVendorScript(t, testVendorManifest(t), root)
	if err == nil {
		t.Fatalf("expected nonzero exit when boot.js misses a theme URL, got success:\n%s", out)
	}
	if !strings.Contains(out, "boot.js theme URL missing") {
		t.Errorf("error output does not name the boot.js theme drift:\n%s", out)
	}
	got, err := os.ReadFile(bootPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != patched {
		t.Error("boot.js was rewritten despite the theme guard firing")
	}
}

// TestHermesVendorScriptRejectsUnsafeManifest: the script validates its own
// manifest defensively (clean basenames, 64 lowercase hex) before touching
// any file.
func TestHermesVendorScriptRejectsUnsafeManifest(t *testing.T) {
	cases := map[string]func([]hermesAsset){
		"path traversal local": func(m []hermesAsset) { m[0].Local = "../escape.css" },
		"slash in local":       func(m []hermesAsset) { m[0].Local = "sub/xterm.css" },
		"uppercase sha256":     func(m []hermesAsset) { m[0].SHA256 = strings.ToUpper(m[0].SHA256) },
		"non-jsdelivr URL":     func(m []hermesAsset) { m[0].URL = "https://evil.example.com/xterm.css" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			root := newVendorRoot(t)
			manifest := testVendorManifest(t)
			mutate(manifest)
			out, err := runVendorScript(t, manifest, root)
			if err == nil {
				t.Fatalf("expected nonzero exit for unsafe manifest (%s), got success:\n%s", name, out)
			}
			if _, statErr := os.Stat(filepath.Join(root, "static", "vendor")); !os.IsNotExist(statErr) {
				t.Error("vendor dir was created despite manifest validation failing")
			}
		})
	}
}

// TestCloudInitShipsVendorScript: the rendered user-data must carry the
// script in write_files at the pinned path (0755), byte-identical to
// hermesVendorScript() after de-indenting the YAML block scalar.
func TestCloudInitShipsVendorScript(t *testing.T) {
	out := CloudInitUserData(fixtureCloudInitInput())
	header := "  - path: " + hermesVendorScriptPath + "\n    permissions: '0755'\n    content: |\n"
	at := strings.Index(out, header)
	if at < 0 {
		t.Fatalf("write_files does not ship the vendor script at %s with 0755", hermesVendorScriptPath)
	}
	var lines []string
	for _, line := range strings.Split(out[at+len(header):], "\n") {
		if line == "" {
			lines = append(lines, line)
			continue
		}
		if !strings.HasPrefix(line, "      ") {
			break
		}
		lines = append(lines, line[len("      "):])
	}
	got := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	want := strings.TrimRight(hermesVendorScript(), "\n")
	if got != want {
		t.Error("the write_files vendor script differs from hermesVendorScript()")
	}
	// The success marker the build log carries must survive rendering:
	// 'HERMES-VENDORED assets=N ...' is the vendor step's proof of success.
	if !strings.Contains(out, "HERMES-VENDORED assets=") {
		t.Error("rendered user-data lost the HERMES-VENDORED marker format string")
	}
}

// TestCloudInitUserDataIsYAML: the rendered user-data (with the embedded
// multi-line Python script) must stay valid YAML for cloud-init. Skipped
// when PyYAML is unavailable.
func TestCloudInitUserDataIsYAML(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skipf("python3 unavailable: %v", err)
	}
	probe := exec.Command(python, "-c", "import yaml")
	if err := probe.Run(); err != nil {
		t.Skipf("PyYAML unavailable: %v", err)
	}
	userData := CloudInitUserData(fixtureCloudInitInput())
	script := exec.Command(python, "-c", `
import sys, yaml
data = yaml.safe_load(sys.stdin.read())
files = {f["path"]: f for f in data["write_files"]}
script = files["`+hermesVendorScriptPath+`"]["content"]
assert script.startswith("#!/usr/bin/env python3"), "vendor script lost its shebang"
assert "cdn.jsdelivr.net" in script, "vendor script lost its manifest"
runcmd = data["runcmd"]
step = [entry for entry in runcmd if isinstance(entry, str) and "vendor-hermes" in entry]
assert len(step) == 1, f"vendor step appears {len(step)} times in runcmd"
print("YAML-OK")
`)
	script.Stdin = strings.NewReader(userData)
	out, err := script.CombinedOutput()
	if err != nil {
		t.Fatalf("rendered user-data is not valid YAML/cloud-init: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "YAML-OK") {
		t.Errorf("YAML validation output unexpected: %s", out)
	}
}

// TestCloudInitVendorStepOrdering: the runcmd invokes the vendor step
// exactly once, AFTER the Hermes install line and BEFORE the sentinel, and
// the sentinel remains the last runcmd entry.
func TestCloudInitVendorStepOrdering(t *testing.T) {
	out := CloudInitUserData(fixtureCloudInitInput())
	if n := strings.Count(out, hermesVendorCloudInitStep); n != 1 {
		t.Errorf("vendor step %q appears %d times, want exactly 1", hermesVendorCloudInitStep, n)
	}
	start := strings.Index(out, "runcmd:\n")
	end := strings.Index(out, "\nchpasswd:")
	if start < 0 || end < start {
		t.Fatal("runcmd block not found")
	}
	runcmd := out[start:end]
	installAt := strings.Index(runcmd, "- agent-sandbox-install-hermes.sh")
	vendorAt := strings.Index(runcmd, "- "+hermesVendorCloudInitStep)
	sentinelAt := strings.Index(runcmd, "- echo "+provisionSentinel+" > /dev/console")
	if installAt < 0 || vendorAt < 0 || sentinelAt < 0 {
		t.Fatalf("missing runcmd entries: install=%d vendor=%d sentinel=%d", installAt, vendorAt, sentinelAt)
	}
	if !(installAt < vendorAt && vendorAt < sentinelAt) {
		t.Errorf("runcmd order wrong: install=%d vendor=%d sentinel=%d (want install < vendor < sentinel)",
			installAt, vendorAt, sentinelAt)
	}
	last := ""
	for _, line := range strings.Split(runcmd, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		last = trimmed
	}
	if want := "- echo " + provisionSentinel + " > /dev/console"; last != want {
		t.Errorf("last runcmd entry = %q, want %q (sentinel must stay last)", last, want)
	}
}
