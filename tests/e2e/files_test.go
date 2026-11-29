package e2e

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/guest"
)

// filesCall is the raw-body sibling of the harness `request`: the shared-
// folder upload/download routes stream bytes, not JSON, and the download
// must come back byte-for-byte. The 1 MiB read cap is safe here because the
// scenario only ever transfers the tiny marker it wrote itself.
func filesCall(t *testing.T, method, path string, body []byte) (int, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), requestBudget)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Requested-With", "fetch") // same CSRF header as `request`
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := authClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, []byte(err.Error())
	}
	return resp.StatusCode, out
}

// TestFilesAndLogsRoundTrip drives the shared-folder files API against a
// live VM: upload a marker, read it back inside the guest through the
// virtiofs workdir, download it byte-identical, see it in the listing with
// its size, have a dotfile upload refused, then delete it and prove the
// guest lost the file and the download route went 404. In the same booted
// state it checks the log-tail route: after a real start the boot console
// log must come back non-empty, and only names from the fixed
// boot/proxy/registry/fs/net set may appear.
func TestFilesAndLogsRoundTrip(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, cj := createSandboxWithJob(t, sandboxOptions{
		Name: "Files Logs E2E", Agent: "opencode", Memory: "4G", NetworkMode: "model-only",
	})
	if done := waitJob(t, cj.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	filesPath := "/api/sandboxes/" + sb.ID + "/files"
	marker := []byte("e2e-files-marker line one\nline two\n")

	// Upload lands in the sandbox's shared folder root.
	code, body := filesCall(t, http.MethodPost, filesPath+"?path=e2e-marker.txt", marker)
	var up struct {
		OK   bool   `json:"ok"`
		Name string `json:"name"`
	}
	decodeOK(t, code, body, &up)
	if !up.OK || up.Name != "e2e-marker.txt" {
		t.Fatalf("upload response = %+v (%s)", up, body)
	}

	// The guest (agent user) sees the upload through the virtiofs mount.
	r := guestRunner(t, sb)
	guestFile := guest.GuestWorkdir + "/e2e-marker.txt"
	if got := guestExec(t, r, "agent", "cat "+guestFile); !strings.Contains(got, "e2e-files-marker") {
		t.Fatalf("guest cat %s = %q, want the marker content", guestFile, got)
	}

	// Download is byte-identical.
	code, got := filesCall(t, http.MethodGet, filesPath+"/content?path=e2e-marker.txt", nil)
	if code != http.StatusOK || !bytes.Equal(got, marker) {
		t.Fatalf("download = %d, %d bytes; want 200 and %d identical bytes", code, len(got), len(marker))
	}

	// The listing carries the entry with its exact size.
	code, body = filesCall(t, http.MethodGet, filesPath, nil)
	var listing struct {
		Entries []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
			Dir  bool   `json:"dir"`
		} `json:"entries"`
	}
	decodeOK(t, code, body, &listing)
	var entrySeen bool
	for _, e := range listing.Entries {
		if e.Name != "e2e-marker.txt" {
			continue
		}
		entrySeen = true
		if e.Dir || e.Size != int64(len(marker)) {
			t.Fatalf("listing entry = %+v, want file of size %d", e, len(marker))
		}
	}
	if !entrySeen {
		t.Fatalf("listing has no e2e-marker.txt entry: %s", body)
	}

	// Dotfiles are refused before anything touches disk.
	if code, body = filesCall(t, http.MethodPost, filesPath+"?path=.evil", []byte("nope")); code != http.StatusBadRequest {
		t.Fatalf("upload of .evil = %d: %s, want 400 bad_request", code, body)
	}

	// Log tails: the VM really booted, so the serial console tail must be
	// there, and nothing outside the five known names may appear.
	code, body = request(context.Background(), authClient, http.MethodGet,
		"/api/sandboxes/"+sb.ID+"/logs", nil)
	var logResp struct {
		Logs []struct {
			Name string `json:"name"`
			Text string `json:"text"`
		} `json:"logs"`
	}
	decodeOK(t, code, body, &logResp)
	known := map[string]bool{"boot": true, "proxy": true, "registry": true, "fs": true, "net": true}
	var bootSeen bool
	for _, l := range logResp.Logs {
		if !known[l.Name] {
			t.Errorf("logs route returned unknown name %q", l.Name)
		}
		if l.Text == "" {
			t.Errorf("logs entry %q came back empty", l.Name)
		}
		if l.Name == "boot" {
			bootSeen = true
		}
	}
	if !bootSeen {
		t.Fatalf("no boot log after a real VM start: %s", body)
	}
	t.Logf("logs route returned %d tail(s) including a non-empty boot console", len(logResp.Logs))

	// Delete: the content route goes 404 and the host-side file is gone.
	code, body = filesCall(t, http.MethodDelete, filesPath+"?path=e2e-marker.txt", nil)
	var del struct {
		OK bool `json:"ok"`
	}
	decodeOK(t, code, body, &del)
	if !del.OK {
		t.Fatalf("delete response = %s", body)
	}
	if _, err := os.Stat(filepath.Join(sb.Folder, "e2e-marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("API delete left the host-side file: %v", err)
	}

	// Guest visibility of the host-side delete: virtiofsd runs with no
	// --cache flag (the bash reference start_virtiofsd passes none either),
	// i.e. auto coherence — a directory listing cached in the guest can stay
	// stale, so `cat` right after the DELETE may still hit the cached file.
	// That is bash-era parity behavior, not a production bug; the test drops
	// the guest caches (root, test-only) and only then demands ENOENT.
	guestExec(t, r, "root", "sync && echo 2 > /proc/sys/vm/drop_caches")
	out, err := guestExecResult(r, "agent", "cat "+guestFile)
	if err == nil {
		t.Fatalf("guest still reads the deleted file after drop_caches: %q", out)
	}
	if !strings.Contains(out, "No such file") {
		t.Fatalf("guest cat after delete+drop_caches (err %v) = %q, want the missing-file complaint", err, out)
	}
	if code, body = filesCall(t, http.MethodGet, filesPath+"/content?path=e2e-marker.txt", nil); code != http.StatusNotFound {
		t.Fatalf("content GET after delete = %d: %s, want 404", code, body)
	}
	t.Logf("marker round-tripped through the files API and vanished on delete")

	stopSandbox(t, sb.ID)
}
