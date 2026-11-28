package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWhitelistRoundTrip proves the guest firewall only allows whitelisted
// sites in `sites` mode, and that switching to `model-only` blocks both.
func TestWhitelistRoundTrip(t *testing.T) {
	auditProcesses(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "Whitelist E2E", Agent: "opencode",
		NetworkMode: "sites", Domains: []string{"github.com"},
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("sites start = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	r := guestRunner(t, sb)

	github := guestExec(t, r, "agent",
		"curl -sS -m 20 -o /dev/null -w '%{http_code}' https://github.com/")
	if got := guestHTTPStatus(github); got != "200" {
		t.Fatalf("github through whitelist = %q (status %q), want 200", github, got)
	}
	blocked, err := guestExecResult(r, "agent",
		"curl -sS -m 10 -o /dev/null -w '%{http_code}' https://example.com/")
	if err == nil && guestHTTPStatus(blocked) == "200" {
		t.Fatalf("example.com was allowed with only github.com whitelisted: %q", blocked)
	}
	t.Logf("sites mode: github=200, example.com refused (%v)", err)

	// model-only has no whitelist: both requests must fail.
	j = patchSettings(t, sb.ID, map[string]any{"networkMode": "model-only"})
	if j.ID != "" {
		if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
			t.Fatalf("switch to model-only = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
		}
	}
	for _, site := range []string{"github.com", "example.com"} {
		out, err := guestExecResult(r, "agent",
			fmt.Sprintf("curl -sS -m 10 -o /dev/null -w '%%{http_code}' https://%s/", site))
		if err == nil && guestHTTPStatus(out) == "200" {
			t.Errorf("%s was reachable in model-only mode", site)
		}
	}
}

// TestResetDeleteSemantics checks that reset only wipes VM state, that a
// non-purging delete keeps the shared folder, and that purge removes it.
func TestResetDeleteSemantics(t *testing.T) {
	auditProcesses(t)
	ensureGolden(t)
	a, aJob := createSandboxWithJob(t, sandboxOptions{Name: "Reset Keep", Agent: "opencode"})
	if done := waitJob(t, aJob.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("create A = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if err := os.WriteFile(filepath.Join(a.Folder, "instance-folder.txt"), []byte("keep me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(a.Folder, "instance-folder.txt")
	paths := pathsFor(a)
	j := postJob(t, "/api/sandboxes/"+a.ID+"/reset", map[string]any{"backupFirst": false})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("reset = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("reset removed the shared folder file: %v", err)
	}
	if _, err := os.Stat(paths.SessionImage); !os.IsNotExist(err) {
		t.Fatalf("reset kept the session overlay: %v", err)
	}
	if _, err := os.Stat(paths.Dir); err != nil {
		t.Fatalf("reset removed the instance directory: %v", err)
	}

	// Delete with keepFolder: registry entry and instance dir go, folder stays.
	j = postJob(t, "/api/sandboxes/"+a.ID+"/delete", map[string]any{"purge": false})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("delete keep-folder = %+v", done)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("delete without purge removed the folder: %v", err)
	}
	if _, err := os.Stat(paths.Dir); !os.IsNotExist(err) {
		t.Fatalf("delete kept the instance directory: %v", err)
	}

	// A purging delete removes the folder too.
	b, bJob := createSandboxWithJob(t, sandboxOptions{Name: "Purge Me", Agent: "opencode"})
	if done := waitJob(t, bJob.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("create B = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	purgeMarker := filepath.Join(b.Folder, "instance-folder.txt")
	if err := os.WriteFile(purgeMarker, []byte("purge me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	j = postJob(t, "/api/sandboxes/"+b.ID+"/delete", map[string]any{"purge": true})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("delete purge = %+v", done)
	}
	if _, err := os.Stat(purgeMarker); !os.IsNotExist(err) {
		t.Fatalf("purge kept the folder: %v", err)
	}
}

// TestMemoryRefusalMessage proves a second 4 G start is refused with the
// names of the running sandbox and a "Stop ... first." instruction.
//
// Adaptation: the host's real MemAvailable is ~4.3 G (the co-resident bash VM
// holds 3 G), so the brief's 8 G variant would refuse even the FIRST start.
// The e2e daemon reads a link-time meminfo fixture of 6000 MB instead: one
// 4 G VM fits 85% of it, two do not. No production budget logic is changed.
func TestMemoryRefusalMessage(t *testing.T) {
	auditProcesses(t)
	ensureGolden(t)
	first, firstJob := createSandboxWithJob(t, sandboxOptions{
		Name: "Memory First", Agent: "opencode", Memory: "4G",
	})
	if done := waitJob(t, firstJob.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("first 4G start = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	second, secondCreate := createSandboxWithJob(t, sandboxOptions{
		Name: "Memory Second", Agent: "opencode", Memory: "4G",
	})
	// The create job itself is expected to refuse (first VM is still live).
	if done := waitJob(t, secondCreate.ID, vmJobTimeout); done.Status != "error" {
		t.Fatalf("second create = %+v, want a budget refusal", done)
	}
	j := startSandbox(t, second.ID)
	done := waitJob(t, j.ID, vmJobTimeout)
	if done.Status != "error" {
		t.Fatalf("second 4G start = %+v, want a budget refusal", done)
	}
	if !strings.Contains(done.Error, first.Name) || !strings.Contains(done.Error, "Stop ") ||
		!strings.Contains(done.Error, "first") {
		t.Fatalf("refusal = %q, want it to name %q and say Stop ... first", done.Error, first.Name)
	}
	t.Logf("memory refusal named %q as required", first.Name)
}

// TestBackupRestoreRoundTrip writes a marker into the VM home, resets with
// backupFirst and restores it through restore-home, then starts the sandbox
// again to read the marker back from the guest.
func TestBackupRestoreRoundTrip(t *testing.T) {
	auditProcesses(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{Name: "Backup Restore", Agent: "opencode"})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	r := guestRunner(t, sb)
	guestExec(t, r, "agent", "printf 'e2e-marker' > /home/agent/.e2e-backup-marker")

	j = postJob(t, "/api/sandboxes/"+sb.ID+"/reset", map[string]any{"backupFirst": true})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("reset with backup = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	code, raw := request(context.Background(), authClient, http.MethodGet,
		"/api/sandboxes/"+sb.ID+"/home-backups", nil)
	var backups struct {
		Backups []string `json:"backups"`
	}
	decodeOK(t, code, raw, &backups)
	if len(backups.Backups) == 0 {
		t.Fatalf("no home backup after reset: %s", raw)
	}

	j = postJob(t, "/api/sandboxes/"+sb.ID+"/restore-home",
		map[string]any{"file": backups.Backups[0]})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("restore-home = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	j = startSandbox(t, sb.ID)
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("start after restore = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if got := guestExec(t, r, "agent", "cat /home/agent/.e2e-backup-marker"); !strings.Contains(got, "e2e-marker") {
		t.Fatalf("restored marker = %q", got)
	}
	t.Logf("home marker survived reset+backup+restore")
}
