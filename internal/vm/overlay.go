package vm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/adiffpirate/agent-sandbox/internal/build"
)

// EnsureOverlay creates the per-session qcow2 backing the golden image. An
// existing session image is left alone: it carries the VM's changes across
// restarts and would otherwise be silently reset on every run.
func EnsureOverlay(goldenImage, sessionImage string) error {
	if _, err := os.Stat(sessionImage); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat session image %s: %w", sessionImage, err)
	}
	if err := os.MkdirAll(filepath.Dir(sessionImage), 0700); err != nil {
		return fmt.Errorf("create session image directory: %w", err)
	}
	if _, err := build.Exec(context.Background(), "", "qemu-img",
		"create", "-f", "qcow2", "-b", goldenImage, "-F", "qcow2", sessionImage, "20G"); err != nil {
		return fmt.Errorf("create session overlay %s: %w", sessionImage, err)
	}
	return nil
}
