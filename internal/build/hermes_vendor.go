// Hermes web-asset vendoring for the golden image (Task 2.1, spike 0.2
// sections 2.1/2.2 in .superpowers/spikes/homebase-hermes.md; Task 2.2
// documented the build invariant here).
//
// Why vendoring exists: the appliance runs browser air-gapped and frames the
// agent UI in an iframe inside Homebase, so the Hermes UI must make zero
// off-origin requests — no CDN may load at run time. The pinned
// hermes-webui UI loads its terminal and syntax-highlighting assets from
// cdn.jsdelivr.net, so hermesVendorAssets pins the 8 CDN files (7 referenced
// by static/index.html plus the light Prism theme that static/boot.js
// re-swaps at runtime), and the Python script rendered below installs them
// under /opt/hermes-webui/static/vendor/ and rewrites both files to
// root-relative /static/vendor/<file> paths. The step runs after
// agent-sandbox-install-hermes.sh and before the image slim-down.
//
// Drift contract: the table is pinned against hermes-webui v0.52.735 (the
// fixture index.html/boot.js hashes in hermes_vendor_test.go pin the exact
// UI it was read from). Bumping that pin REQUIRES re-pinning this table (and
// the fixtures) or the golden build fails loudly at the vendor step: a
// manifest URL the UI no longer references, a leftover external asset tag,
// or a SHA-256 mismatch exits 1 — cloud-init's 'set -e' then fails the
// image — and a clean run logs 'HERMES-VENDORED assets=8 index.html=7
// boot.js=2' to the build log.
package build

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// hermesAsset pins one CDN asset vendored into the golden image.
type hermesAsset struct {
	URL    string // exact https://cdn.jsdelivr.net/... URL from pinned Hermes index.html / boot.js
	Local  string // safe basename under /opt/hermes-webui/static/vendor/
	SHA256 string // lowercase 64-hex SHA-256 of fetched bytes
}

// hermesVendorAssets is the authoritative pin against hermes-webui
// v0.52.735 (spike 0.2 tables 2.1/2.2, fetched 2026-12-17 from the versions
// named in each URL; the six SRI pins in the tag's HTML cross-checked the
// digests where present — the theme CSS has no upstream SRI on purpose, so
// this SHA-256 pin is its only integrity guarantee; the fixture index.html /
// boot.js hashes in hermes_vendor_test.go pin the exact UI these were read
// from). Bumping the hermes-webui pin REQUIRES re-pinning this table (and
// the fixtures) or the golden build fails loudly: the script exits 1 when a
// manifest URL is no longer referenced by the UI, when a leftover external
// asset tag survives the rewrite, or on any SHA-256 mismatch (drift guard).
var hermesVendorAssets = []hermesAsset{
	{URL: "https://cdn.jsdelivr.net/npm/xterm@5.3.0/css/xterm.css", Local: "xterm.css", SHA256: "832f3f2c603b43ad4351ff04970150cc7a873014276db126a6065c6dd81e4872"},
	{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism-tomorrow.min.css", Local: "prism-tomorrow.min.css", SHA256: "1b15fe2971998a048aebb60f26f6eed76122071db9ef3b995abd003224f52a98"},
	{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism.min.css", Local: "prism.min.css", SHA256: "928e23e6b9fcef82c5f1d1f05b6f7fc5a6e187c60195e59fbf16fc9d071ee057"},
	{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/components/prism-core.min.js", Local: "prism-core.min.js", SHA256: "e2624d4f66cc5f171cd460896b106630f7666a1e638b42dd9ddefd0ca7758683"},
	{URL: "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/plugins/autoloader/prism-autoloader.min.js", Local: "prism-autoloader.min.js", SHA256: "0233342795c86e2079f7406bce72c481918b9ce416aedeb6b37044abae50fc8d"},
	{URL: "https://cdn.jsdelivr.net/npm/xterm@5.3.0/lib/xterm.js", Local: "xterm.js", SHA256: "f0aea0f75f48559013ae6643c2479dd737d26da42d5524e6d2b70915ae6523c7"},
	{URL: "https://cdn.jsdelivr.net/npm/xterm-addon-fit@0.8.0/lib/xterm-addon-fit.js", Local: "xterm-addon-fit.js", SHA256: "10f3194c5f17c1786fb7d5db865c1ec8539b6736a318063fd38bdaaf7c46848f"},
	{URL: "https://cdn.jsdelivr.net/npm/xterm-addon-web-links@0.9.0/lib/xterm-addon-web-links.js", Local: "xterm-addon-web-links.js", SHA256: "d67624ab0e89e1d2ee27b64cc6e9283f4ce206d7343429d87d95370b0c971824"},
}

const (
	// hermesVendorScriptPath is where cloud-init write_files installs the
	// vendoring script inside the golden image.
	hermesVendorScriptPath = "/usr/local/bin/agent-sandbox-vendor-hermes.py"
	// hermesVendorCloudInitStep is the runcmd line after the Hermes install
	// that runs the vendoring script (no args: production defaults).
	hermesVendorCloudInitStep = "python3 " + hermesVendorScriptPath
)

// hermesVendorScript renders the Python 3 script + manifest JSON placed in
// the image, with the production pin embedded.
func hermesVendorScript() string {
	script, err := renderHermesVendorScript(hermesVendorAssets)
	if err != nil {
		// Unreachable for string-only manifest rows; fail loudly rather
		// than ship a broken script into the golden image (same posture as
		// webui's embed panic).
		panic("build: hermes vendor script: " + err.Error())
	}
	return script
}

// renderHermesVendorScript is the test seam: the identical script rendered
// with an injected manifest (e.g. fixture digests), so tests execute the
// real script without the network. Production callers use hermesVendorScript.
func renderHermesVendorScript(assets []hermesAsset) (string, error) {
	manifest, err := hermesManifestJSON(assets)
	if err != nil {
		return "", err
	}
	return strings.Replace(hermesVendorScriptTemplate, "__HERMES_MANIFEST_JSON__", manifest, 1), nil
}

// hermesAssetJSON is the wire form of the embedded manifest.
type hermesAssetJSON struct {
	URL    string `json:"url"`
	Local  string `json:"local"`
	SHA256 string `json:"sha256"`
}

func hermesManifestJSON(assets []hermesAsset) (string, error) {
	rows := make([]hermesAssetJSON, len(assets))
	for i, a := range assets {
		rows[i] = hermesAssetJSON(a)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rows); err != nil {
		// Unreachable for string-only rows; surfaced so callers never ship a
		// script with a broken manifest.
		return "", fmt.Errorf("marshal hermes vendor manifest: %w", err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// hermesVendorScriptTemplate is the vendoring script. Python 3 stdlib only;
// it runs at build time inside the provisioning VM (cloud-init runcmd, as
// root — the same precedent as agent-sandbox-install-hermes.sh). The
// manifest placeholder is replaced at render time.
const hermesVendorScriptTemplate = `#!/usr/bin/env python3
"""Vendor the pinned Hermes web assets into the golden image, build time only.

Runs once, as root, inside the provisioning VM (cloud-init runcmd), after
agent-sandbox-install-hermes.sh has cloned the pinned hermes-webui tag into
/opt/hermes-webui. The pinned UI must make zero requests to any origin but
its own (browser air-gap), so every cdn.jsdelivr.net reference in
static/index.html and static/boot.js is rewritten to a root-relative
/static/vendor/<file> path, and the bytes behind those paths are installed
from the pinned manifest below with SHA-256 verification.

Why boot.js too: its _setResolvedTheme() reassigns the Prism theme <link>
back to the CDN URLs on every page load, so rewriting index.html alone
still leaks one CDN request (spike 0.2 section 2.2). Both theme files
(dark + light) are therefore vendored and rewritten here.

Failure policy: any drift -- a manifest URL the UI no longer references, a
hash mismatch, or a leftover external reference after the rewrite -- exits 1
with a concise stderr message; cloud-init's 'set -e' then fails the golden
build. index.html/boot.js are replaced atomically only after every guard
passes, so a failed run never leaves a half-rewritten page.

Test-only bypass: ASB_VENDOR_ASSETS_DIR=<dir> copies <dir>/<local> bytes
instead of downloading; SHA-256 verification still applies.

Python 3 standard library only. Logs no secrets.
"""
import argparse
import hashlib
import json
import os
import re
import sys
import tempfile
import time
import urllib.request

MANIFEST = json.loads(r'''
__HERMES_MANIFEST_JSON__
''')

CDN_PREFIX = "https://cdn.jsdelivr.net/"
SHA256_RE = re.compile(r"\A[0-9a-f]{64}\Z")
# boot.js swaps between these two theme URLs at runtime; both must be
# present in the file or the Hermes pin has drifted.
BOOT_THEME_URLS = (
    "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism-tomorrow.min.css",
    "https://cdn.jsdelivr.net/npm/prismjs@1.29.0/themes/prism.min.css",
)
# External asset references that must not survive the rewrite: <script
# src="http..">, <link href='//..'>, unquoted attribute values and
# protocol-relative URLs included.
EXTERNAL_ASSET_RE = re.compile(
    r'''<(?:script|link)\b[^>]*?\b(?:src|href)\s*=\s*["']?(?:https?:)?//''',
    re.IGNORECASE,
)
DOWNLOAD_ATTEMPTS = 3
DOWNLOAD_TIMEOUT_SECONDS = 60


def fail(message):
    print("agent-sandbox vendor-hermes: " + message, file=sys.stderr)
    sys.exit(1)


def check_manifest(assets):
    seen_urls = set()
    seen_locals = set()
    for asset in assets:
        url = asset.get("url", "")
        local = asset.get("local", "")
        digest = asset.get("sha256", "")
        if not url.startswith(CDN_PREFIX) or any(ch.isspace() for ch in url):
            fail("manifest URL is not a clean https cdn.jsdelivr.net URL: %r" % (url,))
        if not local or local in (".", "..") or "/" in local or "\\" in local:
            fail("manifest local name is not a clean basename: %r" % (local,))
        if not SHA256_RE.match(digest):
            fail("manifest sha256 is not 64 lowercase hex chars: %r" % (local,))
        if url in seen_urls or local in seen_locals:
            fail("manifest has duplicate url/local entries: %s / %s" % (url, local))
        seen_urls.add(url)
        seen_locals.add(local)


def asset_bytes(asset, assets_dir):
    if assets_dir:
        source = os.path.join(assets_dir, asset["local"])
        try:
            with open(source, "rb") as handle:
                return handle.read()
        except OSError as exc:
            fail("asset fixture unreadable (%s): %s" % (source, exc))
    last_error = "unknown"
    for attempt in range(1, DOWNLOAD_ATTEMPTS + 1):
        try:
            request = urllib.request.Request(
                asset["url"], headers={"User-Agent": "agent-sandbox-golden-build"})
            with urllib.request.urlopen(request, timeout=DOWNLOAD_TIMEOUT_SECONDS) as response:
                return response.read()
        except Exception as exc:
            # Any fetch error (DNS, TLS, HTTP status, timeout) retries, then
            # fails the build. The message carries only the public URL.
            last_error = "%s: %s" % (type(exc).__name__, exc)
            if attempt < DOWNLOAD_ATTEMPTS:
                time.sleep(2 * attempt)
    fail("download failed after %d attempts: %s" % (DOWNLOAD_ATTEMPTS, last_error))


def write_atomic(path, data, mode):
    directory = os.path.dirname(path)
    fd, temporary = tempfile.mkstemp(prefix=".agent-sandbox-tmp-", dir=directory)
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(data)
        os.chmod(temporary, mode)
        os.replace(temporary, path)
    except BaseException:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise


def main():
    parser = argparse.ArgumentParser(
        description="vendor the pinned Hermes web assets into a hermes-webui checkout")
    parser.add_argument("--root", default="/opt/hermes-webui",
                        help="hermes-webui checkout root (production default: /opt/hermes-webui)")
    arguments = parser.parse_args()
    root = os.path.abspath(arguments.root)
    assets_dir = os.environ.get("ASB_VENDOR_ASSETS_DIR", "")

    check_manifest(MANIFEST)

    static_dir = os.path.join(root, "static")
    index_path = os.path.join(static_dir, "index.html")
    boot_path = os.path.join(static_dir, "boot.js")
    for path in (index_path, boot_path):
        if not os.path.isfile(path):
            fail("missing %s; run after agent-sandbox-install-hermes.sh" % path)

    vendor_dir = os.path.join(static_dir, "vendor")
    os.makedirs(vendor_dir, exist_ok=True)
    os.chmod(vendor_dir, 0o755)

    for asset in MANIFEST:
        data = asset_bytes(asset, assets_dir)
        digest = hashlib.sha256(data).hexdigest()
        if digest != asset["sha256"]:
            fail("SHA-256 mismatch for %s: got %s, want %s"
                 % (asset["local"], digest, asset["sha256"]))
        write_atomic(os.path.join(vendor_dir, asset["local"]), data, 0o644)

    with open(index_path, encoding="utf-8") as handle:
        index_text = handle.read()
    with open(boot_path, encoding="utf-8") as handle:
        boot_text = handle.read()

    # Drift guards BEFORE any rewrite: every pinned URL must still be
    # referenced by the UI, and boot.js must still hold both Prism theme
    # URLs (_setResolvedTheme reassigns the theme link at runtime, so a
    # theme URL missing from boot.js means the pin has drifted).
    for asset in MANIFEST:
        if asset["url"] not in index_text and asset["url"] not in boot_text:
            fail("manifest URL is not referenced by index.html or boot.js: %s"
                 % asset["url"])
    for url in BOOT_THEME_URLS:
        if url not in boot_text:
            fail("boot.js theme URL missing (Hermes pin drift?): %s" % url)

    index_count = boot_count = 0
    new_index = index_text
    new_boot = boot_text
    for asset in MANIFEST:
        replacement = "/static/vendor/" + asset["local"]
        if asset["url"] in new_index:
            index_count += new_index.count(asset["url"])
            new_index = new_index.replace(asset["url"], replacement)
        if asset["url"] in new_boot:
            boot_count += new_boot.count(asset["url"])
            new_boot = new_boot.replace(asset["url"], replacement)

    # Post-rewrite guards: nothing external may survive, in either file.
    for name, text in (("index.html", new_index), ("boot.js", new_boot)):
        if "cdn.jsdelivr.net" in text:
            fail("rewritten %s still references cdn.jsdelivr.net" % name)
    leftover = EXTERNAL_ASSET_RE.search(new_index)
    if leftover:
        fail("rewritten index.html still carries an external asset tag: %s"
             % leftover.group(0)[:80])

    # All guards passed: commit both files atomically, preserving modes.
    for path, text in ((index_path, new_index), (boot_path, new_boot)):
        mode = os.stat(path).st_mode & 0o777 or 0o644
        write_atomic(path, text.encode("utf-8"), mode)

    print("HERMES-VENDORED assets=%d index.html=%d boot.js=%d"
          % (len(MANIFEST), index_count, boot_count))


if __name__ == "__main__":
    main()
`
