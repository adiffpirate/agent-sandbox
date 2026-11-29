package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
// any dot-prefixed component and escapes after Clean; the folder itself is
// only addressable as the empty path, which the helper refuses.
func TestFilesSafePath(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "shared")
	for _, raw := range []string{"", "/", "/etc/passwd", "/x/../y", ".evil", "..", "../x", "a/../../x", "a/../b", "a/./b", "a//b"} {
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
