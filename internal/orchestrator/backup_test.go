package orchestrator

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// backupRunner emulates SSH: Exec returns combined output, StreamOut sends
// only stdout to w and reports stderr noise separately (as the real runner
// does for OpenSSH's "Permanently added" warning).
type backupRunner struct {
	cmds      []string
	users     []string
	quiet     []bool
	streams   []string
	out       string
	streamOut string
	streamErr error
	err       error
	copies    int
	copyArgs  []string
	stderr    string
}

func (r *backupRunner) Exec(user, cmd string, quiet bool) (string, error) {
	r.users = append(r.users, user)
	r.cmds = append(r.cmds, cmd)
	r.quiet = append(r.quiet, quiet)
	return r.out + r.stderr, r.err
}

func (r *backupRunner) StreamOut(user, cmd string, w io.Writer) error {
	r.streams = append(r.streams, cmd)
	_, _ = io.WriteString(w, r.streamOut)
	return r.streamErr
}

func (r *backupRunner) CopyToVM(src, dest, mode string) error {
	r.copies++
	r.copyArgs = append(r.copyArgs, src+"|"+dest+"|"+mode)
	return nil
}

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
	r := &backupRunner{
		streamOut: "TARPAYLOAD",
		stderr:    "Warning: Permanently added 127.0.0.1 (ED25519) to the list of known hosts.\ntar: harmless stderr\n",
	}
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
			t.Errorf("backup #%d contents = %q, want stdout only; err %v", i, data, err)
		}
	}
	if len(r.streams) != 4 {
		t.Fatalf("StreamOut calls = %d, want 4", len(r.streams))
	}
	if len(r.cmds) != 0 {
		t.Fatalf("backup used Exec (combined stdout+stderr): %q", r.cmds)
	}
	const wantCmd = "tar -C /home/agent --exclude=./workdir -czf - ."
	for i, cmd := range r.streams {
		if cmd != wantCmd {
			t.Errorf("StreamOut #%d = %q, want %q", i, cmd, wantCmd)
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

// TestRestoreHomeRequiresStopped: RestoreHome still refuses a live VM, then
// installs the archive via CopyToVM and extracts+removes it with quiet Exec.
func TestRestoreHomeRequiresStopped(t *testing.T) {
	p := backupPaths(t)
	r := &backupRunner{}
	old := instanceRunning
	instanceRunning = func(string) bool { return true }
	t.Cleanup(func() { instanceRunning = old })
	if err := RestoreHome(r, p, "2020-01-01T00-00-01Z.tar.gz"); err == nil || err.Error() != "Stop the sandbox before restoring." {
		t.Fatalf("RestoreHome on live VM: err = %v", err)
	}
	if len(r.cmds) != 0 || r.copies != 0 {
		t.Errorf("live VM ran %d commands and %d copies", len(r.cmds), r.copies)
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
	if r.copies != 1 || len(r.copyArgs) != 1 || !strings.Contains(r.copyArgs[0], archive) ||
		!strings.Contains(r.copyArgs[0], restoreArchiveDest) {
		t.Fatalf("restore copy = %#v", r.copyArgs)
	}
	if len(r.cmds) != 1 || !r.quiet[0] {
		t.Fatalf("restore Exec = %#v quiet %#v", r.cmds, r.quiet)
	}
	if !strings.Contains(r.cmds[0], "tar -C /home/agent -xzf "+restoreArchiveDest) ||
		!strings.Contains(r.cmds[0], "rm -f "+restoreArchiveDest) {
		t.Errorf("restore command = %q", r.cmds[0])
	}
	// A path outside home-backups must be refused before any VM work.
	if err := RestoreHome(r, p, "../secrets.tar.gz"); err == nil {
		t.Error("RestoreHome accepted a path outside home-backups")
	}
	if r.copies != 1 || len(r.cmds) != 1 {
		t.Error("invalid backup name still touched the guest")
	}
}

// TestBackupHomeFailsOnStreamError: an SSH failure keeps stderr out of the
// archive and leaves no partial .tar.gz behind.
func TestBackupHomeFailsOnStreamError(t *testing.T) {
	p := backupPaths(t)
	r := &backupRunner{streamOut: "PARTIAL", streamErr: errors.New("ssh: exit status 255: connection lost")}
	path, err := BackupHome(r, p)
	if err == nil || !strings.Contains(err.Error(), "connection lost") {
		t.Fatalf("BackupHome error = %v", err)
	}
	if path != "" {
		t.Fatalf("BackupHome returned path %q after failure", path)
	}
	matches, _ := filepath.Glob(filepath.Join(p.HomeBackups, "*.tar.gz"))
	if len(matches) != 0 {
		t.Fatalf("partial backup left behind: %v", matches)
	}
}
