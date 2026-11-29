package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Shared-folder files endpoints: list, upload, download and delete inside
// sb.Folder (the registry-stored absolute path from create).
//
// Symlink policy (one policy, pinned by files_routes_test.go): the folder is
// served as a plain tree and symlinks below it are never followed. Every
// component of an addressed path is Lstat-ed before any content is touched;
// a symlink component anywhere in the path makes the whole address
// unreachable: list omits symlinked entries and answers 404 for a path that
// runs through or addresses a symlink, content answers 404 (exactly like a
// missing file), and upload/delete refuse with bad_request. That also covers
// upload: renaming over a symlinked name would replace the link, and writing
// through a symlinked parent would escape the folder, so both are rejected
// before the temp file is created.
//
// Only regular files are downloadable: a FIFO opened without O_NONBLOCK
// would block the handler forever, and directories are not content, so the
// leaf's mode is checked from the Lstat walk before anything is opened.

var (
	// errFilesBadFolder marks a registry record without a usable absolute
	// shared folder (the shape a crash between reg.Create's and reg.Update's
	// saves can leave behind). Serving it would address the daemon's own
	// working directory, so every files route answers 500 bad_state.
	errFilesBadFolder = errors.New("sandbox folder is not set — recreate or repair the sandbox record")

	// errFilesSymlink is returned by filesStatPath for the first symlinked
	// component of a path; the returned FileInfo belongs to that component.
	errFilesSymlink = errors.New("symlinked path component")
)

// listCap and uploadCap are link-time test seams. The defaults are the API
// contract: at most listCap list entries, and at most uploadCap (2 GiB)
// bytes per upload.
var (
	listCap         = 10000
	uploadCap int64 = 1 << 31
)

// filesReadDir is a link-time seam so tests can inject the readdir-vs-stat
// race a live guest sharing the folder through virtiofs creates.
var filesReadDir = os.ReadDir

// filesSafePath resolves a user-supplied slash path inside the sandbox's
// shared folder, mirroring the ConfineFolder escape discipline for the
// per-file level. It first refuses records whose folder is missing or not
// absolute (errFilesBadFolder): with a blank folder every path below would
// resolve against the daemon's working directory. It then rejects an empty
// raw path (the folder itself is only addressable as the empty path, i.e.
// never through this helper), an absolute raw path, any "."-prefixed
// component (which covers ".", ".." traversal in any position, and dotfiles
// like ".evil"), empty components, and NUL bytes, and — as a second gate after
// filepath.Clean — any result that is not strictly inside folder. The return
// value is the absolute target.
func filesSafePath(folder, raw string) (string, error) {
	if folder == "" || !filepath.IsAbs(folder) {
		return "", errFilesBadFolder
	}
	if raw == "" {
		return "", errors.New("Choose a file path inside the shared folder.")
	}
	if strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("Absolute file paths are not allowed (%q).", raw)
	}
	if strings.ContainsRune(raw, 0) {
		// A decoded %00 can never be addressed by any syscall; refusing it
		// here keeps the routes at bad_request instead of a 500 files_error.
		return "", fmt.Errorf("File path %q must not contain NUL bytes.", raw)
	}
	for _, part := range strings.Split(raw, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("File path %q must not contain hidden, empty or parent-directory parts.", raw)
		}
	}
	rel := path.Clean(raw) // dot parts are already gone, so this only normalizes
	abs := filepath.Join(folder, filepath.FromSlash(rel))
	relBack, err := filepath.Rel(folder, abs)
	if err != nil || relBack == "." || relBack == ".." || strings.HasPrefix(relBack, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("File path %q escapes the shared folder.", raw)
	}
	if !filepath.IsAbs(abs) { // unreachable with the guard above; keeps the contract honest
		return "", errFilesBadFolder
	}
	return abs, nil
}

// filesStatPath Lstats each component of rel (slash-separated, relative to
// folder) from folder down and returns the leaf's FileInfo. It returns
// errFilesSymlink (with the symlink's own info) as soon as any component is
// a symlink, so callers apply the refuse-symlinks policy before opening
// anything, and os.ErrNotExist when a component does not exist (components
// below it cannot exist either). Known gap: the Lstat walk and the later
// open/rename/delete are separate steps, so a guest-side TOCTOU symlink swap
// window — hardening via openat/O_NOFOLLOW is a Plan C task.
func filesStatPath(folder, rel string) (os.FileInfo, error) {
	cur := folder
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fi, errFilesSymlink
		}
		if i == len(parts)-1 {
			return fi, nil
		}
	}
	return nil, fmt.Errorf("no components to stat in %q", rel) // unreachable: filesSafePath rejects empty
}

// filesRel re-derives the checked slash-relative path from a filesSafePath
// result (folders come from the registry and may hold native separators).
func filesRel(folder, abs string) (string, error) {
	rel, err := filepath.Rel(folder, abs)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

// filesTarget resolves one route's ?path= value into the absolute target and
// the checked slash-relative path. ok=false means the response is written:
// 500 bad_state for an unusable record folder, 400 bad_request otherwise.
func filesTarget(w http.ResponseWriter, sb *sandbox.Sandbox, raw string) (string, string, bool) {
	abs, err := filesSafePath(sb.Folder, raw)
	if errors.Is(err, errFilesBadFolder) {
		WriteError(w, http.StatusInternalServerError, "bad_state", err.Error())
		return "", "", false
	}
	if err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return "", "", false
	}
	rel, err := filesRel(sb.Folder, abs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return "", "", false
	}
	return abs, rel, true
}

// fileEntryDTO is one row of the files listing.
type fileEntryDTO struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`
	Dir     bool   `json:"dir"`
}

// listFiles handles GET /api/sandboxes/{id}/files?path=<rel>: direct children
// of the addressed folder (the shared folder itself when path is empty — the
// only way to address it), dirs first then name order. Dot-prefixed names
// (including leftover upload temps, which are always dot-prefixed) and
// symlinked entries are skipped; beyond listCap entries the rest is dropped
// and truncated:true is reported. A path addressing a file (rather than a
// folder) is bad_request; missing or symlinked folders are 404. An entry
// that vanishes between the readdir and its stat — ordinary traffic from a
// live guest sharing the folder — is skipped, not a 500.
func (h *handler) listFiles(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	target := sb.Folder
	if target == "" || !filepath.IsAbs(target) {
		WriteError(w, http.StatusInternalServerError, "bad_state", errFilesBadFolder.Error())
		return
	}
	if raw := r.URL.Query().Get("path"); raw != "" {
		abs, rel, ok := filesTarget(w, sb, raw)
		if !ok {
			return
		}
		fi, err := filesStatPath(sb.Folder, rel)
		switch {
		case errors.Is(err, errFilesSymlink) || errors.Is(err, os.ErrNotExist):
			WriteError(w, http.StatusNotFound, "not_found", "Folder not found")
			return
		case err != nil:
			writeErr(w, http.StatusInternalServerError, "files_error", err)
			return
		case !fi.IsDir():
			WriteError(w, http.StatusBadRequest, "bad_request", "The listing path must address a folder inside the shared folder.")
			return
		}
		target = abs
	}
	dirents, err := filesReadDir(target)
	if errors.Is(err, os.ErrNotExist) {
		WriteError(w, http.StatusNotFound, "not_found", "Folder not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	entries := make([]fileEntryDTO, 0, len(dirents))
	truncated := false
	for _, de := range dirents {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if de.Type()&os.ModeSymlink != 0 {
			continue // symlink policy: not listable, not addressable
		}
		if len(entries) >= listCap {
			truncated = true
			break
		}
		fi, err := de.Info()
		if err != nil {
			continue // raced with a guest-side delete between readdir and stat
		}
		entries = append(entries, fileEntryDTO{
			Name:    name,
			Size:    fi.Size(),
			ModTime: fi.ModTime().Format(time.RFC3339),
			Dir:     de.IsDir(),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Dir != entries[j].Dir {
			return entries[i].Dir
		}
		return entries[i].Name < entries[j].Name
	})
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "truncated": truncated})
}

// downloadFile handles GET /api/sandboxes/{id}/files/content?path=<rel>.
// ServeContent supplies type sniffing and Range support. The leaf is checked
// through the Lstat walk before anything is opened — only regular files are
// served; missing targets and anything behind a symlink are 404 (the symlink
// policy above), and non-regular leaves (FIFOs, sockets, devices) are 404
// too, because opening a FIFO without a writer would block this handler
// forever.
func (h *handler) downloadFile(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	abs, rel, ok := filesTarget(w, sb, r.URL.Query().Get("path"))
	if !ok {
		return
	}
	fi, err := filesStatPath(sb.Folder, rel)
	if errors.Is(err, errFilesSymlink) || errors.Is(err, os.ErrNotExist) {
		WriteError(w, http.StatusNotFound, "not_found", "File not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	if !fi.Mode().IsRegular() {
		WriteError(w, http.StatusNotFound, "not_found", "Only regular files can be downloaded.")
		return
	}
	f, err := os.Open(abs)
	if errors.Is(err, os.ErrNotExist) {
		WriteError(w, http.StatusNotFound, "not_found", "File not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		WriteError(w, http.StatusNotFound, "not_found", "Only regular files can be downloaded.")
		return
	}
	http.ServeContent(w, r, filepath.Base(abs), fi.ModTime(), f)
}

// uploadFile handles POST /api/sandboxes/{id}/files?path=<rel> with the raw
// request body (no multipart). The body streams into a dot-prefixed temp
// file "<dir>/.<name>.upload-<randhex>" in the target's directory and is
// renamed over the target, so readers never see a half-written file and a
// crash leaves only a hidden temp behind. At most uploadCap bytes are
// accepted (reading never exceeds uploadCap+1, so an oversized body cannot
// fill the disk). Anything that already exists at the target as a directory
// or symlink, or whose parent is missing or symlinked, is bad_request.
func (h *handler) uploadFile(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	abs, rel, ok := filesTarget(w, sb, r.URL.Query().Get("path"))
	if !ok {
		return
	}
	fi, err := filesStatPath(sb.Folder, rel)
	switch {
	case errors.Is(err, errFilesSymlink):
		WriteError(w, http.StatusBadRequest, "bad_request", "Symbolic links in the shared folder are not reachable through this API.")
		return
	case err == nil && fi.IsDir():
		WriteError(w, http.StatusBadRequest, "bad_request", "A directory with that name already exists in the shared folder.")
		return
	case err != nil && !errors.Is(err, os.ErrNotExist):
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}

	name := filepath.Base(abs)
	rnd := make([]byte, 6)
	if _, err := rand.Read(rnd); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	tmp := filepath.Join(filepath.Dir(abs), "."+name+".upload-"+hex.EncodeToString(rnd))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrNotExist) {
		WriteError(w, http.StatusBadRequest, "bad_request", "The parent folder of the upload path does not exist in the shared folder.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	committed := false
	defer func() {
		if !committed { // no rename happened: the temp must not linger
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()

	if _, err := io.Copy(f, io.LimitReader(r.Body, uploadCap+1)); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	if fi, err := f.Stat(); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	} else if fi.Size() > uploadCap {
		WriteError(w, http.StatusBadRequest, "bad_request", "file too large (limit 2 GB)")
		return
	}
	if err := f.Close(); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	if err := os.Rename(tmp, abs); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	committed = true
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": rel})
}

// deleteFile handles DELETE /api/sandboxes/{id}/files?path=<rel>. It removes
// files only: directories are bad_request (as are symlinked paths, per the
// policy), a missing target is 404. Dot-names are already refused by
// filesSafePath. A FIFO or socket is not a directory and removes fine.
func (h *handler) deleteFile(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	abs, rel, ok := filesTarget(w, sb, r.URL.Query().Get("path"))
	if !ok {
		return
	}
	fi, err := filesStatPath(sb.Folder, rel)
	if errors.Is(err, errFilesSymlink) {
		WriteError(w, http.StatusBadRequest, "bad_request", "Symbolic links in the shared folder are not reachable through this API.")
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		WriteError(w, http.StatusNotFound, "not_found", "File not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	if fi.IsDir() {
		WriteError(w, http.StatusBadRequest, "bad_request", "Only files can be deleted here — remove directories from inside the sandbox.")
		return
	}
	if err := os.Remove(abs); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
