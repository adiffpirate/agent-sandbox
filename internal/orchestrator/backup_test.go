package orchestrator

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type backupRunner struct {
	cmds   []string
	users  []string
	quiet  []bool
	out    string
	err    error
	copies int
}

func (r *backupRunner) Exec(user, cmd string, quiet bool) (string, error) {
	r.users = append(r.users, user)
	r.cmds = append(r.cmds, cmd)
	r.quiet = append(r.quiet, quiet)
	return r.out, r.err
}

func (r *backupRunner) CopyToVM(_, _, _ string) error { r.copies++; return nil }

func backupPaths(t *testing.T) Paths {
	t.Helper()
	p := PathsFor(t.TempDir(), "inst-1")
	if err := os.MkdirAll(p.HomeBackups, 0700); err != nil {
		t.Fatal(err)
	}
	return p
}

func useBackupStamp(t *testing.T, names []string) {
	t.Helper()
	old := backupStamp
	var i int
	backupStamp = func() string {
		name := names[i%len(names)]
		i++
		return name
	}
	t.Cleanup(func() { backupStamp = old })
}

// TestBackupStreamsAndPrunes: the quiet tar stream lands in home-backups and
// retention keeps only the newest three archives.
func TestBackupStreamsAndPrunes(t *testing.T) {
	p := backupPaths(t)
	useBackupStamp(t, []string{
		"2020-01-01T00-00-01Z",
		"2020-01-01T00-00-02Z",
		"2020-01-01T00-00-03Z",
		"2020-01-01T00-00-04Z",
	})
	r := &backupRunner{out: "TARPAYLOAD"}
	for i := 0; i < 4; i++ {
		path, err := BackupHome(r, p)
		if err != nil {
			t.Fatalf("BackupHome #%d: %v", i, err)
		}
		if got, want := filepath.Base(path), "2020-01-01T00-00-0"+string(rune('1'+i))+"Z.tar.gz"; got != want {
			t.Errorf("backup #%d name = %q, want %q", i, got, want)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "TARPAYLOAD" {
			t.Errorf("backup #%d contents = %q, err %v", i, data, err)
		}
	}
	if len(r.cmds) != 4 {
		t.Fatalf("Exec calls = %d, want 4", len(r.cmds))
	}
	const wantCmd = "tar -C /home/agent --exclude=./workdir -czf - ."
	for i, cmd := range r.cmds {
		if cmd != wantCmd || !r.quiet[i] {
			t.Errorf("Exec #%d = %q quiet=%v, want %q quiet=true", i, cmd, r.quiet[i], wantCmd)
		}
	}

	if err := PruneBackups(p); err != nil {
		t.Fatalf("PruneBackups: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(p.HomeBackups, "*.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 3 {
		t.Fatalf("backups after prune = %d, want 3: %v", len(matches), matches)
	}
	if _, err := os.Stat(filepath.Join(p.HomeBackups, "2020-01-01T00-00-01Z.tar.gz")); !os.IsNotExist(err) {
		t.Errorf("oldest backup survived prune: %v", matches)
	}
}

func TestRestoreHomeRequiresStopped(t *testing.T) {
	p := backupPaths(t)
	r := &backupRunner{}
	old := instanceRunning
	instanceRunning = func(string) bool { return true }
	t.Cleanup(func() { instanceRunning = old })
	if err := RestoreHome(r, p, "2020-01-01T00-00-01Z.tar.gz"); err == nil || err.Error() != "Stop the sandbox before restoring." {
		t.Fatalf("RestoreHome on live VM: err = %v", err)
	}
	if len(r.cmds) != 0 {
		t.Errorf("live VM ran %d commands", len(r.cmds))
	}

	instanceRunning = func(string) bool { return false }
	archive := filepath.Join(p.HomeBackups, "home.tar.gz")
	payload := "ARCHIVEBYTES"
	if err := os.WriteFile(archive, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreHome(r, p, "home.tar.gz"); err != nil {
		t.Fatalf("RestoreHome: %v", err)
	}
	if len(r.cmds) != 1 || !r.quiet[0] {
		t.Fatalf("restore Exec = %#v quiet %#v", r.cmds, r.quiet)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(payload))
	if !strings.Contains(r.cmds[0], encoded) || !strings.Contains(r.cmds[0], "tar -C /home/agent") {
		t.Errorf("restore command = %q", r.cmds[0])
	}
	// A path outside home-backups must be refused.
	if err := RestoreHome(r, p, "../secrets.tar.gz"); err == nil {
		t.Error("RestoreHome accepted a path outside home-backups")
	}
}
