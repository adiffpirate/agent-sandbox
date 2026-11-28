package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRebuildFlow checks the running-sandbox guard, the stopAll rebuild job,
// and that the next start recreates the overlay while keeping folder files.
func TestRebuildFlow(t *testing.T) {
	auditProcesses(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{Name: "Rebuild Flow", Agent: "opencode"})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("create = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	marker := filepath.Join(sb.Folder, "instance-folder.txt")
	if err := os.WriteFile(marker, []byte("survive rebuild\n"), 0600); err != nil {
		t.Fatal(err)
	}
	paths := pathsFor(sb)

	code, raw := request(context.Background(), authClient, http.MethodPost,
		"/api/server/build", map[string]any{"backupFirst": false})
	if code != http.StatusConflict || !strings.Contains(string(raw), sb.Name) ||
		!strings.Contains(string(raw), "sandboxes_running") {
		t.Fatalf("build with a running sandbox = %d: %s", code, raw)
	}
	var apiErr struct {
		Error struct {
			Code    string   `json:"code"`
			Message string   `json:"message"`
			Names   []string `json:"sandboxes"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &apiErr); err != nil {
		t.Fatal(err)
	}
	if len(apiErr.Error.Names) == 0 || apiErr.Error.Names[0] != sb.Name {
		t.Fatalf("refusal did not list running sandbox names: %s", raw)
	}

	// stopAll makes the same rebuild acceptable. This is the second full
	// golden provision of the suite and is deliberately streamed over SSE.
	j = postJob(t, "/api/server/build", map[string]any{
		"stopAll": true, "backupFirst": false,
	})
	done := streamJob(t, j.ID, jobTimeout)
	if done.Status != "done" {
		t.Fatalf("rebuild = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	if _, err := os.Stat(paths.SessionImage); !os.IsNotExist(err) {
		t.Fatalf("stale overlay survived the rebuild: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("rebuild removed the sandbox folder file: %v", err)
	}

	j = startSandbox(t, sb.ID)
	if started := waitJob(t, j.ID, vmJobTimeout); started.Status != "done" {
		t.Fatalf("start after rebuild = %+v\nlogs:\n%s", started, strings.Join(started.Logs, "\n"))
	}
	if info, err := os.Stat(paths.SessionImage); err != nil || info.Size() == 0 {
		t.Fatalf("overlay was not recreated on next start: %v", err)
	}
}
