// Package webui serves the appliance's web panel: index.html, styles,
// scripts, fonts and icons are compiled into the binary under web/ and
// served with zero runtime dependencies on disk or the network (air-gap
// rule: the panel never fetches third-party assets).
package webui

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// all: keeps every asset (including future dot-prefixed ones) embedded.
//
//go:embed all:web
var webFS embed.FS

// reservedDirs hold only built assets: a miss below one of these prefixes is
// a typo or an attack, never a client-side route, so it must 404 instead of
// falling back to the HTML shell.
var reservedDirs = []string{"/css", "/js", "/fonts"}

// cacheControl is the deliberate split: app files (html/css/js) are served
// no-cache so a panel reload always picks up the running build, while fonts
// are content-stable per file name and get an immutable year-long cache.
func cacheControl(cleanPath string) string {
	if strings.HasPrefix(cleanPath, "/fonts/") {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache"
}

func isReserved(cleanPath string) bool {
	for _, dir := range reservedDirs {
		if cleanPath == dir || strings.HasPrefix(cleanPath, dir+"/") {
			return true
		}
	}
	return false
}

// notFound mirrors net/http's own wording so a missing asset looks like any
// other 404 on this server, and leaks nothing about the embedded tree.
func notFound(w http.ResponseWriter) {
	http.Error(w, "404 page not found", http.StatusNotFound)
}

// Handler returns the static panel handler. It serves the embedded tree,
// refuses dot-dot escapes with a plain 404, and falls back to the shell for
// unknown extension-less paths (deep links and reloads). Paths under the
// reserved asset prefixes, and anything with a file extension, never fall
// back: a typo in a script or style URL surfaces as a 404.
//
// Every response passes through withSecurityHeaders (§1.7): the panel is
// never framed (X-Frame-Options: DENY + frame-ancestors 'none'), unlike the
// agent proxy, which replaces upstream framing with the exact
// frame-ancestors <panelOrigin>.
//
// Mount registers this handler at "/", where Go's ServeMux has already
// cleaned the path; Handler guards escapes itself so it is safe to use bare.
func Handler() http.Handler {
	tree, err := fs.Sub(webFS, "web")
	if err != nil {
		// Unreachable: web/ exists at compile time because go:embed needs it.
		panic("webui: embedded web tree missing: " + err.Error())
	}
	return withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "405 method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if strings.Contains(r.URL.Path, "..") {
			notFound(w)
			return
		}
		clean := path.Clean("/" + r.URL.Path)
		name := strings.TrimPrefix(clean, "/")
		if name == "" {
			name = "index.html"
		}
		info, statErr := fs.Stat(tree, name)
		if statErr != nil || info.IsDir() {
			if path.Ext(clean) != "" || isReserved(clean) {
				notFound(w)
				return
			}
			w.Header().Set("Cache-Control", cacheControl("/index.html"))
			serveShell(w, r, tree)
			return
		}
		data, err := fs.ReadFile(tree, name)
		if err != nil {
			notFound(w)
			return
		}
		w.Header().Set("Cache-Control", cacheControl(clean))
		http.ServeContent(w, r, path.Base(name), info.ModTime(), bytes.NewReader(data))
	}))
}

// serveShell answers a deep link that belongs to no asset: the SPA boots at
// any extension-less URL. (Hash routing means only "/" is strictly needed,
// but a hand-typed or bookmarked deep link must never dead-end.)
func serveShell(w http.ResponseWriter, r *http.Request, tree fs.FS) {
	data, err := fs.ReadFile(tree, "index.html")
	if err != nil {
		notFound(w)
		return
	}
	// Zero modtime: an embedded file has no meaningful mtime; Cache-Control
	// no-cache keeps browsers revalidating anyway.
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(data))
}

// Mount registers the panel on mux. It claims only the "/" subtree: the API
// keeps its own "/api/" patterns, and Go's ServeMux routes every /api/...
// request to the more specific pattern, so mounting never shadows — or
// bypasses the auth wrapper of — the API.
func Mount(mux *http.ServeMux) {
	mux.Handle("/", Handler())
}
