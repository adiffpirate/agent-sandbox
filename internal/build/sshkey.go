package build

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const sshKeyName = "agent-sandbox_ed25519"

// EnsureSSHKey creates <stateDir>/agent-sandbox_ed25519 if it is missing and
// returns the private key path. Generation is quiet, as in the bash script.
func EnsureSSHKey(stateDir string) (string, error) {
	if err := EnsureStateDir(stateDir); err != nil {
		return "", err
	}
	path := filepath.Join(stateDir, sshKeyName)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	cmd := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		os.Remove(path)
		os.Remove(path + ".pub")
		return "", fmt.Errorf("ssh-keygen: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return path, nil
}
