package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestForwardHostPortsFamily(t *testing.T) {
	got := ForwardHostPorts(PortsForSlot(0), []int{3000, 5173})
	want := []ForwardPort{{Host: 20000, Guest: 3000}, {Host: 20001, Guest: 5173}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ForwardHostPorts(slot 0) = %+v, want %+v", got, want)
	}
	got3 := ForwardHostPorts(PortsForSlot(3), []int{8080})
	want3 := []ForwardPort{{Host: 20030, Guest: 8080}}
	if !reflect.DeepEqual(got3, want3) {
		t.Fatalf("ForwardHostPorts(slot 3) = %+v, want %+v", got3, want3)
	}
	if empty := ForwardHostPorts(PortsForSlot(0), nil); len(empty) != 0 {
		t.Fatalf("ForwardHostPorts(nil) = %+v, want empty", empty)
	}
}

func TestConfineFolderRejectsEscapes(t *testing.T) {
	stateDir := t.TempDir()
	root := ProjectsDir(stateDir)
	inside := filepath.Join(root, "notes")
	if got, err := ConfineFolder(stateDir, inside); err != nil || got != inside {
		t.Fatalf("ConfineFolder(%q) = %q, %v", inside, got, err)
	}
	if _, err := ConfineFolder(stateDir, filepath.Join(root, "..", "outside")); !errors.Is(err, ErrBadFolder) {
		t.Errorf("lexical escape: err = %v", err)
	}
	if _, err := ConfineFolder(stateDir, root); !errors.Is(err, ErrBadFolder) {
		t.Errorf("projects root itself: err = %v", err)
	}
	if _, err := ConfineFolder(stateDir, "/etc"); !errors.Is(err, ErrBadFolder) {
		t.Errorf("absolute escape: err = %v", err)
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfineFolder(stateDir, filepath.Join(link, "notes")); !errors.Is(err, ErrBadFolder) {
		t.Errorf("symlink escape: err = %v", err)
	}
}
