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
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Shared-folder files endpoints: list, upload, download and delete inside
// sb.Folder (the registry-stored absolute path from create).
//
// Symlink policy (one policy, pinned by files_routes_test.go): the folder is
// served as a plain tree and symlinks below it are never followed. A path is
// resolved by walking directory file descriptors from the folder's own fd,
// openat-ing each component with O_NOFOLLOW (filesOpenChain below), and every
// later operation (leaf-dir open, content open, temp create, rename, delete)
// goes through the held parent dirfd with openat/renameat/unlinkat — never
// through a re-resolved string path. A symlink component anywhere in the
// address makes the whole address unreachable: list omits symlinked entries
// and answers 404 for a path that runs through or addresses a symlink,
// content answers 404 (exactly like a missing file), and upload/delete refuse
// with bad_request. That also covers upload: renaming over a symlinked name
// would replace the link, and writing through a symlinked parent would
// escape the folder, so both are rejected before the temp file is created.
//
// Only regular files are downloadable: a FIFO opened without O_NONBLOCK
// would block the handler forever, and directories are not content, so the
// leaf's mode is probed through the held parent fd before anything opens.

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

// filesOpenat is the single seam through which every dirfd-relative
// openat(2) in this file goes; the default is syscall.Openat. Tests use it
// to stage the guest-side symlink swap a live folder sees mid-walk.
var filesOpenat = syscall.Openat

// filesReadDir is a link-time seam so tests can inject the readdir-vs-stat
// race a live guest sharing the folder through virtiofs creates. It reads
// through the open directory fd the listing resolved to.
var filesReadDir = func(d *os.File) ([]os.DirEntry, error) { return d.ReadDir(-1) }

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

// oPathRef mirrors Linux's O_PATH (asm-generic/fcntl.h 010000000 — the
// syscall package does not export it): it gives the leaf probe below a
// pure resolution handle that can never perform I/O or block on a FIFO.
const oPathRef = 0o10000000

// filesPathRef is one resolved file-path address: the leaf's parent
// directory held open as a dirfd, the checked leaf name, and the leaf's mode
// as seen through that dirfd (meaningful only when Exists). The caller must
// close Parent when non-nil; a resolution that failed before the parent was
// reached leaves it nil.
type filesPathRef struct {
	Parent *os.File
	Name   string
	Mode   os.FileMode
	Exists bool
}

// filesOpenChain resolves folder + rel (already vetted by filesSafePath, so
// no component is empty or dot-prefixed) without ever handing the joined
// path back to the kernel: it opens the folder's own fd, openat-s each
// intermediate component with O_RDONLY|O_NOFOLLOW|O_NONBLOCK relative to
// the previous fd, and probes the leaf with O_PATH|O_NOFOLLOW + fstat
// through the final dirfd. Symlinks are refused, never followed: a symlink
// component anywhere — including one a guest swapped in while the walk was
// already running — is met by ELOOP or by the leaf's own S_IFLNK bit, and
// maps to errFilesSymlink. Missing components give ENOENT (matching
// os.ErrNotExist); traversal through a non-directory lands on ENOTDIR,
// answered as files_error exactly like the old Lstat walk answered it.
// Known gap this closes: the old design Lstat-walked a string path and
// opened/deleted it later, leaving a guest a swap window between check and
// use; here the only handle that escapes is the parent dirfd, so the leaf
// open (O_NOFOLLOW), temp create (openat O_CREAT|O_EXCL), rename (renameat)
// and delete (unlinkat) all act on the ALREADY-resolved directory. A leaf
// name swapped in afterwards is replaced by rename/unlinkat — never
// followed into anything outside the folder; if the leaf turns into a
// directory mid-flight the rename/delete fails EISDIR as an honest 500,
// not a write through the swap.
func filesOpenChain(folder, rel string) (*filesPathRef, error) {
	root, err := os.Open(folder) // the folder itself is host-side config, not under the guest-facing policy
	if err != nil {
		return nil, err
	}
	parts := strings.Split(rel, "/")
	ref := &filesPathRef{Name: parts[len(parts)-1]}
	cur := root
	keepRoot := func() { // hand the caller the deepest dirfd we reached
		if cur != root {
			root.Close()
			ref.Parent = cur
		} else {
			ref.Parent = root
		}
	}
	dropAll := func() {
		if cur != root {
			cur.Close()
		}
		root.Close()
	}
	for _, part := range parts[:len(parts)-1] {
		// No O_DIRECTORY: with it the kernel reports a swapped-in symlink as
		// ENOTDIR instead of ELOOP, blurring the refuse-symlink answer. The
		// O_NONBLOCK keeps a planted FIFO from blocking the open. Traversing
		// a non-directory still lands on ENOTDIR at the NEXT openat — the
		// same 500 files_error the old Lstat walk produced.
		fd, err := filesOpenat(int(cur.Fd()), part, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			dropAll()
			if errors.Is(err, syscall.ELOOP) {
				return nil, errFilesSymlink
			}
			return nil, err // ENOENT matches os.ErrNotExist; ENOTDIR (through a non-dir) stays files_error, as before
		}
		next := os.NewFile(uintptr(fd), part)
		if cur != root {
			cur.Close()
		}
		cur = next
	}
	fd, err := filesOpenat(int(cur.Fd()), ref.Name, oPathRef|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			dropAll()
			return nil, errFilesSymlink
		}
		if errors.Is(err, os.ErrNotExist) {
			// Parent resolved, leaf absent — upload's ordinary new-file
			// case: hand back the held dirfd and the not-exist error.
			keepRoot()
			return ref, err
		}
		dropAll()
		return nil, err
	}
	leaf := os.NewFile(uintptr(fd), ref.Name)
	fi, statErr := leaf.Stat() // fstat(2) is legal on an O_PATH fd
	leaf.Close()
	if statErr != nil {
		dropAll()
		return nil, statErr
	}
	if fi.Mode()&os.ModeSymlink != 0 { // the O_PATH handle IS the link: refuse, never follow
		dropAll()
		ref.Mode = fi.Mode()
		return nil, fmt.Errorf("%w: %s", errFilesSymlink, ref.Name)
	}
	keepRoot()
	ref.Mode, ref.Exists = fi.Mode(), true
	return ref, nil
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
	// The folder to list, held as an open fd until the readdir is done.
	var dir *os.File
	defer func() {
		if dir != nil {
			_ = dir.Close()
		}
	}()
	if raw := r.URL.Query().Get("path"); raw != "" {
		abs, rel, ok := filesTarget(w, sb, raw)
		if !ok {
			return
		}
		ref, err := filesOpenChain(sb.Folder, rel)
		if ref != nil && ref.Parent != nil {
			defer ref.Parent.Close()
		}
		switch {
		case errors.Is(err, errFilesSymlink) || errors.Is(err, os.ErrNotExist):
			WriteError(w, http.StatusNotFound, "not_found", "Folder not found")
			return
		case err != nil:
			writeErr(w, http.StatusInternalServerError, "files_error", err)
			return
		case !ref.Mode.IsDir():
			WriteError(w, http.StatusBadRequest, "bad_request", "The listing path must address a folder inside the shared folder.")
			return
		}
		// Open the listed folder itself through the held parent dirfd,
		// O_NOFOLLOW again: a symlink swapped in between probe and open
		// gives ELOOP (refused, like the static policy answer); a non-dir
		// swap fails at the readdir's ENOTDIR, as an honest 500.
		fd, err := filesOpenat(int(ref.Parent.Fd()), ref.Name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
				WriteError(w, http.StatusNotFound, "not_found", "Folder not found")
			} else {
				writeErr(w, http.StatusInternalServerError, "files_error", err)
			}
			return
		}
		// The Name is the listing folder's path, not just its component:
		// File.ReadDir DirEntry Info() stats through that path, exactly as
		// the old path-based os.ReadDir did.
		dir = os.NewFile(uintptr(fd), abs)
	} else {
		d, err := os.Open(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				WriteError(w, http.StatusNotFound, "not_found", "Folder not found")
			} else {
				writeErr(w, http.StatusInternalServerError, "files_error", err)
			}
			return
		}
		dir = d
	}
	dirents, err := filesReadDir(dir)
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
// ServeContent supplies type sniffing and Range support. The leaf is probed
// through the held parent dirfd before anything opens — only regular files
// are served; missing targets and anything behind a symlink are 404 (the
// symlink policy above), and non-regular leaves (FIFOs, sockets, devices)
// are 404 too, because opening a FIFO without a writer would block this
// handler forever.
func (h *handler) downloadFile(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	_, rel, ok := filesTarget(w, sb, r.URL.Query().Get("path"))
	if !ok {
		return
	}
	ref, err := filesOpenChain(sb.Folder, rel)
	if ref != nil && ref.Parent != nil {
		defer ref.Parent.Close()
	}
	switch {
	case errors.Is(err, errFilesSymlink) || errors.Is(err, os.ErrNotExist):
		WriteError(w, http.StatusNotFound, "not_found", "File not found")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	case !ref.Mode.IsRegular():
		WriteError(w, http.StatusNotFound, "not_found", "Only regular files can be downloaded.")
		return
	}
	// Open through the held parent dirfd: O_NOFOLLOW refuses a leaf that a
	// guest swapped into a link after the probe, O_NONBLOCK keeps a
	// swapped-in FIFO from blocking the handler.
	fd, err := filesOpenat(int(ref.Parent.Fd()), ref.Name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
			WriteError(w, http.StatusNotFound, "not_found", "File not found")
		} else {
			writeErr(w, http.StatusInternalServerError, "files_error", err)
		}
		return
	}
	f := os.NewFile(uintptr(fd), ref.Name)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		WriteError(w, http.StatusNotFound, "not_found", "Only regular files can be downloaded.")
		return
	}
	http.ServeContent(w, r, ref.Name, fi.ModTime(), f)
}

// uploadFile handles POST /api/sandboxes/{id}/files?path=<rel> with the raw
// request body (no multipart). The body streams into a dot-prefixed temp
// file "<dir>/.<name>.upload-<randhex>" in the target's directory and is
// renamed over the target through the held parent dirfd (renameat), so
// readers never see a half-written file, a crash leaves only a hidden temp
// behind, and a guest-side symlink swap cannot point the rename outside
// the folder. At most uploadCap bytes are accepted (reading never exceeds
// uploadCap+1, so an oversized body cannot fill the disk). Anything that
// already exists at the target as a directory or symlink, or whose parent
// is missing or symlinked, is bad_request.
func (h *handler) uploadFile(w http.ResponseWriter, r *http.Request) {
	sb, ok := h.sandboxOr404(w, r)
	if !ok {
		return
	}
	_, rel, ok := filesTarget(w, sb, r.URL.Query().Get("path"))
	if !ok {
		return
	}
	ref, err := filesOpenChain(sb.Folder, rel)
	if ref != nil && ref.Parent != nil {
		defer ref.Parent.Close()
	}
	switch {
	case errors.Is(err, errFilesSymlink):
		WriteError(w, http.StatusBadRequest, "bad_request", "Symbolic links in the shared folder are not reachable through this API.")
		return
	case err == nil && ref.Exists && ref.Mode.IsDir():
		WriteError(w, http.StatusBadRequest, "bad_request", "A directory with that name already exists in the shared folder.")
		return
	case err != nil && !errors.Is(err, os.ErrNotExist):
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	case err != nil: // not-exist: parent reached with the leaf absent (the ordinary new-file case), or not reached at all
		if ref == nil || ref.Parent == nil {
			WriteError(w, http.StatusBadRequest, "bad_request", "The parent folder of the upload path does not exist in the shared folder.")
			return
		}
	}

	name := ref.Name
	rnd := make([]byte, 6)
	if _, err := rand.Read(rnd); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	tmp := "." + name + ".upload-" + hex.EncodeToString(rnd)
	// The temp is created with openat in the HELD parent dir: the name is
	// ours, and O_CREAT|O_EXCL|O_NOFOLLOW creates it inside the folder we
	// resolved — never through a link swapped in after the walk.
	fd, err := filesOpenat(int(ref.Parent.Fd()), tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if errors.Is(err, os.ErrNotExist) { // parent rmdir-ed under us (live-guest traffic)
		WriteError(w, http.StatusBadRequest, "bad_request", "The parent folder of the upload path does not exist in the shared folder.")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	f := os.NewFile(uintptr(fd), tmp)
	committed := false
	defer func() {
		if !committed { // no rename happened: the temp must not linger
			_ = f.Close()
			_ = syscall.Unlinkat(int(ref.Parent.Fd()), tmp)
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
	// renameat between two names in the HELD parent dir: no path is
	// re-resolved, so a link swapped in at the target name mid-write is
	// replaced (rename never follows the final component) — never written
	// through. If a guest turned the target into a directory mid-flight the
	// rename fails EISDIR and the request is an honest 500 files_error.
	if err := syscall.Renameat(int(ref.Parent.Fd()), tmp, int(ref.Parent.Fd()), name); err != nil {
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
	_, rel, ok := filesTarget(w, sb, r.URL.Query().Get("path"))
	if !ok {
		return
	}
	ref, err := filesOpenChain(sb.Folder, rel)
	if ref != nil && ref.Parent != nil {
		defer ref.Parent.Close()
	}
	switch {
	case errors.Is(err, errFilesSymlink):
		WriteError(w, http.StatusBadRequest, "bad_request", "Symbolic links in the shared folder are not reachable through this API.")
		return
	case errors.Is(err, os.ErrNotExist):
		WriteError(w, http.StatusNotFound, "not_found", "File not found")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	case ref.Mode.IsDir():
		WriteError(w, http.StatusBadRequest, "bad_request", "Only files can be deleted here — remove directories from inside the sandbox.")
		return
	}
	// unlinkat in the HELD parent dir removes exactly the entry the probe
	// saw: an entry swapped into a link afterwards is unlinked as a link,
	// never as its target; a swap into a directory fails EISDIR as an
	// honest 500 instead.
	if err := syscall.Unlinkat(int(ref.Parent.Fd()), ref.Name); err != nil {
		writeErr(w, http.StatusInternalServerError, "files_error", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
