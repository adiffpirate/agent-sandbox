package build

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const sshKeyName = "agent-sandbox_ed25519"

// EnsureSSHKey creates <stateDir>/agent-sandbox_ed25519 if it is missing and
// returns the private key path. Generation is quiet, as in the bash script.
//
// An flock serialises concurrent callers, and ssh-keygen writes into a private
// temp directory: a failed generation can therefore never remove a key that
// another caller has already published. The public key is published before the
// private key so no reader can observe a private key without its pair.
func EnsureSSHKey(stateDir string) (string, error) {
	if err := EnsureStateDir(stateDir); err != nil {
		return "", err
	}
	path := filepath.Join(stateDir, sshKeyName)

	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return "", fmt.Errorf("open ssh key lock: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", fmt.Errorf("lock ssh key: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	// Another caller may have generated the key while we waited for the lock.
	if keyPairExists(path) {
		return path, nil
	}

	tmpDir, err := os.MkdirTemp(stateDir, sshKeyName+".tmp-")
	if err != nil {
		return "", fmt.Errorf("create ssh key temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	tmpKey := filepath.Join(tmpDir, sshKeyName)

	cmd := exec.Command("ssh-keygen", "-t", "ed25519", "-N", "", "-f", tmpKey)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// A concurrent writer outside this lock may have published a valid key
		// while ssh-keygen ran. Never delete it: treat it as success.
		if _, statErr := os.Stat(path); statErr == nil {
			return path, nil
		}
		return "", fmt.Errorf("ssh-keygen: %w: stdout: %s stderr: %s",
			err, strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()))
	}

	if err := os.Rename(tmpKey+".pub", path+".pub"); err != nil {
		return "", fmt.Errorf("install public key: %w", err)
	}
	if err := os.Rename(tmpKey, path); err != nil {
		return "", fmt.Errorf("install private key: %w", err)
	}
	return path, nil
}

// keyPairExists requires both halves of the pair to be present. Readers that
// hold the lock cannot see the window between the two publish renames.
func keyPairExists(path string) bool {
	for _, name := range []string{path, path + ".pub"} {
		info, err := os.Stat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}
