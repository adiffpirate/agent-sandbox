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
)

// Shared-folder files endpoints: list, upload, download and delete inside
// sb.Folder (the registry-stored absolute path from create).
//
// Symlink policy (one policy, pinned by files_routes_test.go): the folder is
// served as a plain tree and symlinks below it are never followed. Every
// component of an addressed path is Lstat-ed before any content is touched;
// a symlink component anywhere in the path makes the whole address
// unreachable: list omits symlinked entries entirely, content answers 404
// (exactly like a missing file), and upload/delete refuse with bad_request.
// That also covers upload: renaming over a symlinked name would replace the
// link, and writing through a symlinked parent would escape the folder, so
// both are rejected before the temp file is created.

// listCap and uploadCap are link-time test seams. The defaults are the API
// contract: at most listCap list entries, and at most uploadCap (2 GiB)
// bytes per upload.
var (
	listCap         = 10000
	uploadCap int64 = 1 << 31
)

// filesSafePath resolves a user-supplied slash path inside the sandbox's
// shared folder, mirroring the ConfineFolder escape discipline for the
// per-file level. It rejects: an empty raw path (the folder itself is only
// addressable as the empty path, i.e. never through this helper), an
// absolute raw path, any "."-prefixed component (which covers ".", ".."
// traversal in any position, and dotfiles like ".evil") and empty
// components, and — as a second gate after filepath.Clean — any result that
// is not strictly inside folder. The return value is the absolute target.
func filesSafePath(folder, raw string) (string, error) {
	if raw == "" {
		return "", errors.New("Choose a file path inside the shared folder.")
	}
	if strings.HasPrefix(raw, "/") || filepath.IsAbs(raw) {
		return "", fmt.Errorf("Absolute file paths are not allowed (%q).", raw)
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
	return abs, nil
}

// filesHasSymlink Lstats each component of rel (slash-separated, relative to
// folder) from folder down and reports true when any existing component is
// a symlink. A not-yet-existing component has no symlinks below it, so the
// walk stops there and the later file operation surfaces the miss.
func filesHasSymlink(folder, rel string) (bool, error) {
	cur := folder
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return true, nil
		}
	}
	return false, nil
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

// fileEntryDTO is one row of the files listing.
type fileEntryDTO struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`
	Dir     bool   `json:"dir"`
}

// listFiles handles GET /api/sandboxes/{id}/files: direct children of the
// shared folder, dirs first then name order. Dot-prefixed names (including
// leftover upload temps, which are always dot-prefixed) and symlinked
// entries are skipped; beyond listCap entries the rest is dropped and
// truncated:true is reported.
func (h *handler) listFiles(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	dirents, err := os.ReadDir(sb.Folder)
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
			writeErr(w, http.StatusInternalServerError, "files_error", err)
			return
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
// ServeContent supplies type sniffing and Range support; only regular files
// inside the folder are served — missing files, directories and anything
// behind a symlink are 404 (the symlink policy above).
func (h *handler) downloadFile(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	abs, err := filesSafePath(sb.Folder, r.URL.Query().Get("path"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rel, err := filesRel(sb.Folder, abs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	linked, err := filesHasSymlink(sb.Folder, rel)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	if linked {
		WriteError(w, http.StatusNotFound, "not_found", "File not found")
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
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		WriteError(w, http.StatusNotFound, "not_found", "File not found")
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
	abs, err := filesSafePath(sb.Folder, r.URL.Query().Get("path"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rel, err := filesRel(sb.Folder, abs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	linked, err := filesHasSymlink(sb.Folder, rel)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	if linked {
		WriteError(w, http.StatusBadRequest, "bad_request", "Symbolic links in the shared folder are not reachable through this API.")
		return
	}
	if fi, err := os.Lstat(abs); err == nil && fi.IsDir() {
		WriteError(w, http.StatusBadRequest, "bad_request", "A directory with that name already exists in the shared folder.")
		return
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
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
// files only: directories and anything behind a symlink are bad_request,
// a missing target is 404. Dot-names are already refused by filesSafePath.
func (h *handler) deleteFile(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	abs, err := filesSafePath(sb.Folder, r.URL.Query().Get("path"))
	if err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rel, err := filesRel(sb.Folder, abs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	linked, err := filesHasSymlink(sb.Folder, rel)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	if linked {
		WriteError(w, http.StatusBadRequest, "bad_request", "Symbolic links in the shared folder are not reachable through this API.")
		return
	}
	fi, err := os.Lstat(abs)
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
