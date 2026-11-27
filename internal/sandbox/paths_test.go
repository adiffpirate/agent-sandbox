package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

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
