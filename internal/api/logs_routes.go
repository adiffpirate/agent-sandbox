package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Per-instance log tails: boot (qemu serial console), proxy (haproxy),
// registry, fs (virtiofsd) and net (host proxy). The reads are bounded — a
// log file only ever grows on disk, never in this handler's memory: the
// size comes from fstat and the read starts at max(0, size-tailBytes).

// tailBytes is a link-time test seam. The default is the API contract: each
// log is served as its last 64 KiB.
var tailBytes int64 = 65536

// logTailDTO is one entry of the logs response.
type logTailDTO struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// logSource pairs a response name with the instance file behind it. The
// slice order IS the response order (boot, proxy, registry, fs, net), so
// the listing is stable no matter what exists on disk.
type logSource struct {
	name string
	path string
}

func logSources(p sandbox.Paths) []logSource {
	return []logSource{
		{"boot", p.QEMULog},
		{"proxy", p.HAProxyLog},
		{"registry", p.RegistryLog},
		{"fs", p.VirtiofsdLog},
		{"net", p.HostProxyLog},
	}
}

// sanitizeUTF8 replaces every byte that cannot be decoded as UTF-8 with
// U+FFFD (range over a string emits one utf8.RuneError per invalid byte).
func sanitizeUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(r)
	}
	return b.String()
}

// tailLogFile returns the tail of one instance log, sanitized and redacted,
// or "" for anything that must be omitted from the response: missing files
// (os.ErrNotExist is returned and the caller omits it), empty files and
// non-regular leaves. The Lstat gate runs before Open because a FIFO opened
// without O_NONBLOCK would block this handler forever; the size then comes
// from the open fd's Stat, and at most tailBytes bytes are ever read.
func tailLogFile(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err = f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", nil // swapped to a non-regular file between the gates
	}
	size := fi.Size()
	if size <= 0 {
		return "", nil
	}
	off := size - tailBytes
	if off < 0 {
		off = 0
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, tailBytes))
	if err != nil {
		return "", err
	}
	return jobs.Redact(sanitizeUTF8(string(data))), nil
}

// sandboxLogs handles GET /api/sandboxes/{id}/logs. Files that are missing,
// empty or non-regular are omitted; everything else comes back as its last
// tailBytes bytes, UTF-8-sanitized and run through jobs.Redact, so a leaked
// generated secret or KEY=value echo can never reach the browser.
func (h *handler) sandboxLogs(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	sources := logSources(h.svc.paths(sb))
	logs := make([]logTailDTO, 0, len(sources))
	for _, src := range sources {
		text, err := tailLogFile(src.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "logs_error", err)
			return
		}
		if text == "" {
			continue
		}
		logs = append(logs, logTailDTO{Name: src.name, Text: text})
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
}
