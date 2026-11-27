package orchestrator

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// sequenceRunner records reset order and refuses to back up a wiped VM.
type sequenceRunner struct {
	seq *[]string
	p   Paths
	err error
}

func (r *sequenceRunner) Exec(user, cmd string, quiet bool) (string, error) {
	*r.seq = append(*r.seq, "exec")
	return "", nil
}
func (r *sequenceRunner) StreamOut(user, cmd string, w io.Writer) error {
	*r.seq = append(*r.seq, "backup")
	if _, err := os.Stat(r.p.OVMFVars); err != nil {
		return fmt.Errorf("backup ran after wipe: %w", err)
	}
	if _, err := os.Stat(r.p.QEMUPID); err != nil {
		return fmt.Errorf("backup ran after stop: %w", err)
	}
	if r.err != nil {
		return r.err
	}
	_, _ = io.WriteString(w, "TARPAYLOAD")
	return nil
}
func (r *sequenceRunner) CopyToVM(src, dest, mode string) error {
	*r.seq = append(*r.seq, "copy")
	return nil
}

func resetFixture(t *testing.T) (Paths, *[]string) {
	t.Helper()
	p := PathsFor(t.TempDir(), "inst-1")
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{p.SessionImage, p.OVMFVars, p.QEMUPID} {
		if err := os.WriteFile(path, []byte("state"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	oldSleep := stopSleep
	stopSleep = func(time.Duration) {}
	t.Cleanup(func() { stopSleep = oldSleep })
	var seq []string
	oldRunner := instanceRunner
	t.Cleanup(func() { instanceRunner = oldRunner })
	instanceRunner = func(_ *sandbox.Sandbox, _ Paths, _ func(string)) (guest.Runner, error) {
		seq = append(seq, "runner")
		return &sequenceRunner{seq: &seq, p: p}, nil
	}
	return p, &seq
}

// TestResetBacksUpWhileRunning: backupFirst backs up the still-running guest
// before Stop and the state wipe; a backup failure aborts before either.
func TestResetBacksUpWhileRunning(t *testing.T) {
	p, seq := resetFixture(t)
	if err := Reset(&sandbox.Sandbox{Name: "demo"}, p, true, nil); err != nil {
		t.Fatalf("Reset backupFirst: %v", err)
	}
	if got := fmt.Sprint(*seq); got != "[runner backup]" {
		t.Fatalf("reset order = %s, want runner then backup", got)
	}
	for _, path := range []string{p.SessionImage, p.OVMFVars, p.QEMUPID} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived reset: %v", path, err)
		}
	}
	backups, err := filepath.Glob(filepath.Join(p.HomeBackups, "*.tar.gz"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, err %v", backups, err)
	}
	data, err := os.ReadFile(backups[0])
	if err != nil || string(data) != "TARPAYLOAD" {
		t.Fatalf("backup payload = %q, err %v", data, err)
	}
}

func TestResetBackupFailureLeavesStateIntact(t *testing.T) {
	p, seq := resetFixture(t)
	old := instanceRunner
	instanceRunner = func(_ *sandbox.Sandbox, _ Paths, _ func(string)) (guest.Runner, error) {
		*seq = append(*seq, "runner")
		return &sequenceRunner{seq: seq, p: p, err: errors.New("backup failed")}, nil
	}
	t.Cleanup(func() { instanceRunner = old })
	if err := Reset(&sandbox.Sandbox{Name: "demo"}, p, true, nil); err == nil {
		t.Fatal("Reset succeeded despite a failed backup")
	}
	if got := fmt.Sprint(*seq); got != "[runner backup]" {
		t.Fatalf("reset order after failure = %s", got)
	}
	for _, path := range []string{p.SessionImage, p.OVMFVars, p.QEMUPID} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was lost before backup succeeded: %v", path, err)
		}
	}
	backups, _ := filepath.Glob(filepath.Join(p.HomeBackups, "*.tar.gz"))
	if len(backups) != 0 {
		t.Fatalf("failed backup left an archive: %v", backups)
	}
}

func TestResetWithoutBackupStopsThenWipes(t *testing.T) {
	p, seq := resetFixture(t)
	if err := Reset(&sandbox.Sandbox{Name: "demo"}, p, false, nil); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if len(*seq) != 0 {
		t.Fatalf("backupFirst=false contacted the guest: %v", *seq)
	}
	if _, err := os.Stat(p.SessionImage); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("session image survived reset: %v", err)
	}
	if _, err := os.Stat(p.QEMUPID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("VM was not stopped: %v", err)
	}
}

func deleteFixture(t *testing.T, folder string) (*sandbox.Registry, *sandbox.Sandbox, Paths, string) {
	t.Helper()
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := reg.Create("demo", folder, sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(stateDir, sb.ID)
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	return reg, sb, p, stateDir
}

// TestDeletePurgeRefusesEscapedFolder: a user-supplied folder outside
// <stateDir>/projects is never removed, even with purge=true.
func TestDeletePurgeRefusesEscapedFolder(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	reg, sb, p, _ := deleteFixture(t, outside)
	if err := Delete(sb, reg, false, p); err == nil {
		t.Fatal("Delete purged a folder outside projects/")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("outside folder was damaged: %v", err)
	}
	if _, err := reg.Get(sb.ID); err != nil {
		t.Fatalf("registry entry vanished on refused purge: %v", err)
	}
}

func TestDeletePurgeRemovesConfinedFolder(t *testing.T) {
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := reg.Create("demo", "", sandbox.Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.PathsFor(stateDir, sb.ID)
	folder := filepath.Join(stateDir, "projects", sb.ID)
	sb.Folder = folder
	if err := reg.Update(sb); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Delete(sb, reg, false, p); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, path := range []string{folder, p.Dir} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived purge: %v", path, err)
		}
	}
	if _, err := reg.Get(sb.ID); !errors.Is(err, sandbox.ErrNotFound) {
		t.Errorf("registry entry survived delete: %v", err)
	}
}

// TestDeleteKeepsRegistrationOnRemovalFailure: the instance directory is
// removed before reg.Remove, so a failed removal keeps the name and slot.
func TestDeleteKeepsRegistrationOnRemovalFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses the directory permissions used to force RemoveAll failure")
	}
	reg, sb, p, _ := deleteFixture(t, "")
	blocked := filepath.Join(p.Dir, "blocked")
	if err := os.MkdirAll(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "child"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	if err := Delete(sb, reg, true, p); err == nil {
		t.Fatal("Delete succeeded despite an undeletable instance directory")
	}
	if _, err := reg.Get(sb.ID); err != nil {
		t.Fatalf("registry entry was removed before the instance dir: %v", err)
	}
}
