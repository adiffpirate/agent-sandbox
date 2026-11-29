package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// filesTestSandbox registers a sandbox whose shared Folder is a fresh temp
// dir, mirroring how createSandbox stores sb.Folder in the registry.
func filesTestSandbox(t *testing.T, svc *sandboxService) (*sandbox.Sandbox, string) {
	t.Helper()
	folder := t.TempDir()
	sb, err := svc.reg.Create("files demo", folder, sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	return sb, folder
}

// doRaw fires a request with a raw (non-JSON) body, the upload contract.
func doRaw(t *testing.T, h http.Handler, method, path string, body []byte) (int, []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewReader(body)))
	return rec.Code, rec.Body.Bytes()
}

type filesListResp struct {
	Entries []struct {
		Name    string `json:"name"`
		Size    int64  `json:"size"`
		ModTime string `json:"modTime"`
		Dir     bool   `json:"dir"`
	} `json:"entries"`
	Truncated bool `json:"truncated"`
}

func entryNames(resp filesListResp) []string {
	names := make([]string, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		names = append(names, e.Name)
	}
	return names
}

// TestFilesRoundTripAndOverwrite: upload raw bytes, see the entry in list,
// download byte-identical content; a second upload replaces the first.
func TestFilesRoundTripAndOverwrite(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	payload := make([]byte, 3000)
	for i := range payload {
		payload[i] = byte(i % 251) // includes NULs and high bytes
	}
	code, body := doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path=notes.bin", payload)
	if code != http.StatusOK {
		t.Fatalf("upload = %d %s", code, body)
	}

	// No temp file may survive a successful upload (assert the raw dir,
	// which shows dot entries the list endpoint would hide).
	dirEntries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 1 || dirEntries[0].Name() != "notes.bin" {
		t.Fatalf("folder after upload = %v, want only notes.bin", dirEntries)
	}

	code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files", nil)
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, body)
	}
	var list filesListResp
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if list.Truncated {
		t.Errorf("truncated = true for three entries")
	}
	if len(list.Entries) != 1 {
		t.Fatalf("entries = %v", entryNames(list))
	}
	entry := list.Entries[0]
	if entry.Name != "notes.bin" || entry.Size != int64(len(payload)) || entry.Dir {
		t.Errorf("entry = %+v", entry)
	}
	if _, err := time.Parse(time.RFC3339, entry.ModTime); err != nil {
		t.Errorf("modTime %q is not RFC3339: %v", entry.ModTime, err)
	}

	code, got := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path=notes.bin", nil)
	if code != http.StatusOK {
		t.Fatalf("download = %d %s", code, got)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("downloaded %d bytes, want the %d uploaded bytes verbatim", len(got), len(payload))
	}

	second := []byte("replaced content")
	if code, body = doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path=notes.bin", second); code != http.StatusOK {
		t.Fatalf("overwrite upload = %d %s", code, body)
	}
	if code, got = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path=notes.bin", nil); code != http.StatusOK || !bytes.Equal(got, second) {
		t.Fatalf("download after overwrite = %d %q, want %q", code, got, second)
	}
	dirEntries, err = os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 1 {
		t.Fatalf("folder after overwrite = %v, want only notes.bin", dirEntries)
	}
}

// TestFilesUploadRejectsBadNames pins the brief's escape cases: a dot-prefixed
// name and a traversal past the folder are bad_request before disk is touched.
func TestFilesUploadRejectsBadNames(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	for _, name := range []string{".evil", "../../etc/x", "/etc/passwd", "a/../b", "a/./b", ""} {
		code, body := doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path="+name, []byte("nope"))
		if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
			t.Errorf("upload path %q = %d %s, want 400 bad_request", name, code, body)
		}
	}
	dirEntries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 0 {
		t.Errorf("refused uploads wrote to the folder: %v", dirEntries)
	}
}

// TestFilesSafePath pins the shared helper directly: rejects absolute, empty,
// any dot-prefixed component, NUL bytes and escapes after Clean; the folder
// itself is only addressable as the empty path, which the helper refuses.
func TestFilesSafePath(t *testing.T) {
	for _, folder := range []string{"", "relative/folder"} {
		if _, err := filesSafePath(folder, "x"); !errors.Is(err, errFilesBadFolder) {
			t.Errorf("filesSafePath(%q, \"x\") = %v, want errFilesBadFolder", folder, err)
		}
	}
	folder := filepath.Join(t.TempDir(), "shared")
	for _, raw := range []string{"", "/", "/etc/passwd", "/x/../y", ".evil", "..", "../x", "a/../../x", "a/../b", "a/./b", "a//b", "a\x00b"} {
		if got, err := filesSafePath(folder, raw); err == nil {
			t.Errorf("filesSafePath(%q) = %q, want refusal", raw, got)
		}
	}
	for _, rel := range []string{"x", "notes.txt", "sub/dir/file.md", "a b/c"} {
		got, err := filesSafePath(folder, rel)
		if err != nil {
			t.Errorf("filesSafePath(%q) = %v, want accepted", rel, err)
			continue
		}
		if got != filepath.Join(folder, filepath.FromSlash(rel)) {
			t.Errorf("filesSafePath(%q) = %q", rel, got)
		}
	}
}

// TestFilesRejectsNulInPath: a %00 in ?path= decodes to a raw NUL the
// syscall layer can never address; without a pre-check the Lstat walks fail
// with an opaque "invalid argument" and every route 500s with files_error.
// The request must be refused as bad_request (400) on all four routes.
func TestFilesRejectsNulInPath(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, _ := filesTestSandbox(t, svc)
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, "/api/sandboxes/" + sb.ID + "/files?path=notes%00.txt"},
		{http.MethodGet, "/api/sandboxes/" + sb.ID + "/files/content?path=notes%00.txt"},
		{http.MethodPost, "/api/sandboxes/" + sb.ID + "/files?path=notes%00.txt"},
		{http.MethodDelete, "/api/sandboxes/" + sb.ID + "/files?path=notes%00.txt"},
	} {
		code, body := doRequest(t, h, req.method, req.path, nil)
		if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
			t.Errorf("%s %s = %d %s, want 400 bad_request", req.method, req.path, code, body)
		}
	}
}

// TestFilesListSkipsAndCaps: dot entries and symlinks never appear, dirs sort
// first then names, and the listCap seam truncates with truncated:true.
func TestFilesListSkipsAndCaps(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	for _, name := range []string{".hidden", "b.txt", "a.txt"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(folder, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(victim, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}

	code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files", nil)
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, body)
	}
	var list filesListResp
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	want := []string{"sub", "a.txt", "b.txt"} // dirs first, then name order; .hidden and symlinks skipped
	if strings.Join(entryNames(list), ",") != strings.Join(want, ",") {
		t.Fatalf("entries = %v, want %v", entryNames(list), want)
	}
	for _, e := range list.Entries {
		if e.Name == "sub" && !e.Dir {
			t.Errorf("sub should be dir=true")
		}
	}

	orig := listCap
	t.Cleanup(func() { listCap = orig })
	listCap = 2
	code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files", nil)
	if code != http.StatusOK {
		t.Fatalf("capped list = %d %s", code, body)
	}
	var capped filesListResp
	if err := json.Unmarshal(body, &capped); err != nil {
		t.Fatal(err)
	}
	if len(capped.Entries) != 2 || !capped.Truncated {
		t.Fatalf("capped list = %v truncated=%v, want 2 entries and truncated:true", entryNames(capped), capped.Truncated)
	}
}

// TestFilesDeletePolicy: files delete fine; directories and dot-names are
// bad_request; missing is 404; a symlink out of the folder is refused and its
// target survives.
func TestFilesDeletePolicy(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("do not touch"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "gone.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, ".secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(folder, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}

	if code, body := doRequest(t, h, http.MethodDelete, "/api/sandboxes/"+sb.ID+"/files?path=sub", nil); code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
		t.Fatalf("delete directory = %d %s, want 400 bad_request", code, body)
	}
	if _, err := os.Stat(filepath.Join(folder, "sub")); err != nil {
		t.Errorf("refused delete removed the directory: %v", err)
	}
	if code, body := doRequest(t, h, http.MethodDelete, "/api/sandboxes/"+sb.ID+"/files?path=.secret", nil); code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
		t.Fatalf("delete dotfile = %d %s, want 400 bad_request", code, body)
	}
	if _, err := os.Stat(filepath.Join(folder, ".secret")); err != nil {
		t.Errorf("refused delete removed the dotfile: %v", err)
	}
	if code, body := doRequest(t, h, http.MethodDelete, "/api/sandboxes/"+sb.ID+"/files?path=link", nil); code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
		t.Fatalf("delete symlink = %d %s, want 400 bad_request", code, body)
	}
	if _, err := os.ReadFile(victim); err != nil {
		t.Errorf("delete through symlink touched the outside target: %v", err)
	}
	if code, body := doRequest(t, h, http.MethodDelete, "/api/sandboxes/"+sb.ID+"/files?path=nope.txt", nil); code != http.StatusNotFound {
		t.Fatalf("delete missing = %d %s, want 404", code, body)
	}
	if code, body := doRequest(t, h, http.MethodDelete, "/api/sandboxes/"+sb.ID+"/files?path=gone.txt", nil); code != http.StatusOK {
		t.Fatalf("delete file = %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(folder, "gone.txt")); !os.IsNotExist(err) {
		t.Errorf("deleted file still there: %v", err)
	}
}

// TestFilesDownloadPolicy: missing is 404; directories and symlinks (leaf or
// traversed) are 404 too — the symlinked outside file is never readable;
// nested files inside the folder download fine.
func TestFilesDownloadPolicy(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(folder, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "sub", "inner.txt"), []byte("nested"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}

	if code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path=nope.txt", nil); code != http.StatusNotFound {
		t.Fatalf("download missing = %d %s, want 404", code, body)
	}
	if code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path=sub", nil); code != http.StatusNotFound {
		t.Fatalf("download directory = %d %s, want 404", code, body)
	}
	for _, name := range []string{"link/secret.txt", "link"} {
		code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path="+name, nil)
		if code == http.StatusOK || strings.Contains(string(body), "outside") {
			t.Fatalf("download through symlink %q = %d %s, must not expose the outside file", name, code, body)
		}
	}
	if code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path=sub/inner.txt", nil); code != http.StatusOK || string(body) != "nested" {
		t.Fatalf("nested download = %d %s", code, body)
	}
}

// TestFilesUploadOverCapUsesSeam: the cap is the seam, not the literal 2 GiB;
// the rejection names the 2 GB limit and leaves no temp file behind, and an
// at-cap upload succeeds with no temp file either.
func TestFilesUploadOverCapUsesSeam(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	orig := uploadCap
	t.Cleanup(func() { uploadCap = orig })
	uploadCap = 8

	code, body := doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path=big.bin", bytes.Repeat([]byte("x"), 9))
	if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
		t.Fatalf("over-cap upload = %d %s, want 400 bad_request", code, body)
	}
	if !strings.Contains(string(body), "file too large (limit 2 GB)") {
		t.Errorf("over-cap message = %s", body)
	}
	dirEntries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 0 {
		t.Fatalf("refused upload left temp files: %v", dirEntries)
	}

	if code, body = doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path=ok.bin", bytes.Repeat([]byte("y"), 8)); code != http.StatusOK {
		t.Fatalf("at-cap upload = %d %s", code, body)
	}
	dirEntries, err = os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 1 || dirEntries[0].Name() != "ok.bin" {
		t.Fatalf("folder after upload = %v, want only ok.bin", dirEntries)
	}
}

// TestFilesUploadRefusesSymlinks: an existing symlink name or a symlinked
// parent dir is refused, and the outside target is untouched.
func TestFilesUploadRefusesSymlinks(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("do not touch"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "dirlink")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"link", "dirlink/inside.txt"} {
		code, body := doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path="+name, []byte("evil"))
		if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
			t.Fatalf("upload through symlink %q = %d %s, want 400 bad_request", name, code, body)
		}
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "do not touch" {
		t.Errorf("outside target changed: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "inside.txt")); !os.IsNotExist(err) {
		t.Errorf("upload through a symlinked dir wrote outside: %v", err)
	}
}

// TestFilesUploadMissingParentAndMissingSandbox: uploads need an existing
// parent inside the folder, and every files route on an unknown sandbox is 404.
func TestFilesUploadMissingParentAndMissingSandbox(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	code, body := doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path=nosuch/x.txt", []byte("x"))
	if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
		t.Fatalf("upload into missing dir = %d %s, want 400 bad_request", code, body)
	}
	dirEntries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 0 {
		t.Errorf("refused upload wrote to the folder: %v", dirEntries)
	}

	for _, req := range []struct{ method, path string }{
		{http.MethodGet, "/api/sandboxes/nope-000000/files"},
		{http.MethodGet, "/api/sandboxes/nope-000000/files/content?path=x"},
		{http.MethodPost, "/api/sandboxes/nope-000000/files?path=x"},
		{http.MethodDelete, "/api/sandboxes/nope-000000/files?path=x"},
	} {
		var c int
		if req.method == http.MethodPost {
			c, body = doRaw(t, h, req.method, req.path, []byte("x"))
		} else {
			c, body = doRequest(t, h, req.method, req.path, nil)
		}
		if c != http.StatusNotFound {
			t.Errorf("%s %s = %d %s, want 404", req.method, req.path, c, body)
		}
	}
}

// TestFilesBadFolderState (fix C1): a registry record whose Folder is empty
// or not absolute is bad state — every files route answers 500 bad_state and
// nothing is written under the daemon's working directory.
func TestFilesBadFolderState(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cwdProbe := t.TempDir()
	if err := os.Chdir(cwdProbe); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	for i, folder := range []string{"", "relative/folder"} {
		sb, err := svc.reg.Create(fmt.Sprintf("broken %d", i), folder, sandbox.Settings{Agent: "opencode", Memory: "4G"})
		if err != nil {
			t.Fatal(err)
		}
		base := "/api/sandboxes/" + sb.ID + "/files"
		reqs := []struct{ method, path string }{
			{http.MethodGet, base},
			{http.MethodGet, base + "/content?path=notes.txt"},
			{http.MethodPost, base + "?path=notes.txt"},
			{http.MethodDelete, base + "?path=notes.txt"},
		}
		for _, req := range reqs {
			var code int
			var body []byte
			if req.method == http.MethodPost {
				code, body = doRaw(t, h, req.method, req.path, []byte("x"))
			} else {
				code, body = doRequest(t, h, req.method, req.path, nil)
			}
			if code != http.StatusInternalServerError || errorCode(t, body) != "bad_state" {
				t.Errorf("folder %q: %s %s = %d %s, want 500 bad_state", folder, req.method, req.path, code, body)
			}
			if !strings.Contains(string(body), "sandbox folder is not set") {
				t.Errorf("folder %q: bad_state message = %s", folder, body)
			}
		}
	}
	if entries, err := os.ReadDir(cwdProbe); err != nil || len(entries) != 0 {
		t.Errorf("bad-state sandboxes touched the working directory: %v, %v", entries, err)
	}
}

// TestFilesListSurvivesRacingDelete (fix I2): an entry deleted between the
// readdir and its stat (ordinary live-guest activity through virtiofs) must
// be skipped, not fail the whole listing. The seam wrapper performs the
// deletion at exactly that point.
func TestFilesListSurvivesRacingDelete(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)
	for _, name := range []string{"keeper.txt", "vanishing.txt"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig := filesReadDir
	t.Cleanup(func() { filesReadDir = orig })
	filesReadDir = func(d *os.File) ([]os.DirEntry, error) {
		entries, err := orig(d)
		if err != nil {
			return nil, err
		}
		return entries, os.Remove(filepath.Join(d.Name(), "vanishing.txt"))
	}

	code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files", nil)
	if code != http.StatusOK {
		t.Fatalf("list with racing delete = %d %s, want 200", code, body)
	}
	var list filesListResp
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if strings.Join(entryNames(list), ",") != "keeper.txt" {
		t.Errorf("entries = %v, want only keeper.txt", entryNames(list))
	}
}

// TestFilesDownloadNonRegularIs404 (fix I3): a FIFO in the shared folder is
// answered 404 promptly — the handler must not open it before checking
// regularity (os.Open on a FIFO without a writer blocks forever).
func TestFilesDownloadNonRegularIs404(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)
	if err := syscall.Mkfifo(filepath.Join(folder, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		code int
		body []byte
	}
	done := make(chan answer, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path=pipe", nil))
		done <- answer{rec.Code, rec.Body.Bytes()}
	}()
	select {
	case got := <-done:
		if got.code != http.StatusNotFound {
			t.Fatalf("download FIFO = %d %s, want 404", got.code, got.body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("download of a FIFO did not answer promptly: the handler blocked opening it")
	}
}

// TestFilesListScopedByPath (fix I4): ?path=<rel> lists that subfolder; the
// root stays the empty path; paths addressing files are bad_request; missing
// and symlinked folders are 404; the escape/dot guards ride sub-paths too.
func TestFilesListScopedByPath(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	if err := os.MkdirAll(filepath.Join(folder, "sub", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sub/b.txt", "sub/a.txt", "notes.txt", ".secret"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(folder, "sub"), filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}

	code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files?path=sub", nil)
	if code != http.StatusOK {
		t.Fatalf("list sub = %d %s", code, body)
	}
	var list filesListResp
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if strings.Join(entryNames(list), ",") != "nested,a.txt,b.txt" || list.Truncated {
		t.Errorf("sub listing = %v truncated=%v, want [nested,a.txt,b.txt]", entryNames(list), list.Truncated)
	}

	code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files?path=sub/nested", nil)
	if code != http.StatusOK {
		t.Fatalf("list nested = %d %s", code, body)
	}
	var nested filesListResp
	if err := json.Unmarshal(body, &nested); err != nil {
		t.Fatal(err)
	}
	if len(nested.Entries) != 0 {
		t.Errorf("nested listing = %v, want empty", entryNames(nested))
	}

	for _, name := range []string{"notes.txt", "sub/a.txt", ".secret", "../../etc", "sub/../../etc"} {
		code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files?path="+name, nil)
		if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" {
			t.Errorf("list file/dot/escape path %q = %d %s, want 400 bad_request", name, code, body)
		}
	}
	for _, name := range []string{"nosuch", "link"} {
		code, body = doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files?path="+name, nil)
		if code != http.StatusNotFound {
			t.Errorf("list missing/symlink %q = %d %s, want 404", name, code, body)
		}
	}
}

// TestFilesSymlinkSwapDuringWalkIsRefused (final hardening wave): the old
// Lstat-walk-then-open design let a guest swap a walked component into a
// symlink in the window between the check and the use. The chain now opens
// every component with openat(O_NOFOLLOW) relative to the parent dirfd, so
// the swap lands on an O_NOFOLLOW wall instead of being followed: each route
// answers with exactly the honest refusal the static symlink-policy tests
// pin, and nothing outside the shared folder is touched. The seam fires at
// the exact moment the chain is about to open the component "sub" — the
// naive design would already have Lstat-ed it as a real directory by then.
func TestFilesSymlinkSwapDuringWalkIsRefused(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, folder := filesTestSandbox(t, svc)

	if err := os.Mkdir(filepath.Join(folder, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "sub", "x.txt"), []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("do not touch"), 0o644); err != nil {
		t.Fatal(err)
	}

	orig := filesOpenat
	t.Cleanup(func() { filesOpenat = orig })
	swapped := false
	filesOpenat = func(dirfd int, name string, flags int, mode uint32) (int, error) {
		if !swapped && name == "sub" && flags&syscall.O_NOFOLLOW != 0 {
			swapped = true // fire once, just before the chain opens the component
			if err := os.Rename(filepath.Join(folder, "sub"), filepath.Join(folder, "sub.grown")); err != nil {
				t.Errorf("stage the swap: %v", err)
				return orig(dirfd, name, flags, mode)
			}
			if err := os.Symlink(outside, filepath.Join(folder, "sub")); err != nil {
				t.Errorf("stage the swap: %v", err)
			}
		}
		return orig(dirfd, name, flags, mode)
	}

	// download runs first so the swap fires mid-walk (the open of "sub" as
	// an intermediate component hits the swapped name with O_NOFOLLOW on).
	if code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files/content?path=sub/x.txt", nil); code != http.StatusNotFound || !strings.Contains(string(body), "File not found") {
		t.Errorf("download through swapped component = %d %s, want the honest 404 sentence", code, body)
	}
	if !swapped {
		t.Fatal("the swap never fired — the chain did not open the component where the pin expects it")
	}
	// The tree is now a static symlink; every route owes the same policy
	// answer it owes the un-raced cases.
	if code, body := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+sb.ID+"/files?path=sub/x.txt", nil); code != http.StatusNotFound || !strings.Contains(string(body), "Folder not found") {
		t.Errorf("list through swapped component = %d %s, want the honest 404 sentence", code, body)
	}
	for _, name := range []string{"sub/x.txt", "sub"} {
		code, body := doRaw(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/files?path="+name, []byte("evil"))
		if code != http.StatusBadRequest || errorCode(t, body) != "bad_request" || !strings.Contains(string(body), "Symbolic links in the shared folder are not reachable through this API.") {
			t.Errorf("upload through swapped component %q = %d %s, want the honest 400 sentence", name, code, body)
		}
		if code, body = doRequest(t, h, http.MethodDelete, "/api/sandboxes/"+sb.ID+"/files?path="+name, nil); code != http.StatusBadRequest || errorCode(t, body) != "bad_request" || !strings.Contains(string(body), "Symbolic links in the shared folder are not reachable through this API.") {
			t.Errorf("delete through swapped component %q = %d %s, want the honest 400 sentence", name, code, body)
		}
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "do not touch" {
		t.Errorf("the swap let a route touch the outside target: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "x.txt")); !os.IsNotExist(err) {
		t.Errorf("an upload landed through the swap: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(folder, "sub.grown", "x.txt"))
	if err != nil || string(got) != "inside" {
		t.Errorf("the real directory's file changed: %q, %v", got, err)
	}
}
