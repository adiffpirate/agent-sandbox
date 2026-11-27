package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEnsureSSHKeyConcurrent(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not available")
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	const callers = 2
	start := make(chan struct{})
	paths := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			paths[i], errs[i] = EnsureSSHKey(stateDir)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := range paths {
		if errs[i] != nil {
			t.Fatalf("caller %d: EnsureSSHKey: %v", i, errs[i])
		}
	}
	want := filepath.Join(stateDir, sshKeyName)
	for i, path := range paths {
		if path != want {
			t.Errorf("caller %d path = %q, want %q", i, path, want)
		}
	}
	for _, suffix := range []string{"", ".pub"} {
		info, err := os.Stat(want + suffix)
		if err != nil {
			t.Fatalf("key file %q missing: %v", want+suffix, err)
		}
		if info.Size() == 0 {
			t.Errorf("key file %q is empty", want+suffix)
		}
	}
	derived, err := exec.Command("ssh-keygen", "-y", "-f", want).Output()
	if err != nil {
		t.Fatalf("private key is not valid: %v", err)
	}
	pub, err := os.ReadFile(want + ".pub")
	if err != nil {
		t.Fatalf("read public key: %v", err)
	}
	derivedFields, pubFields := strings.Fields(string(derived)), strings.Fields(string(pub))
	if len(derivedFields) < 2 || len(pubFields) < 2 ||
		derivedFields[0] != pubFields[0] || derivedFields[1] != pubFields[1] {
		t.Errorf("public key does not match private key: derived %q, stored %q", derived, pub)
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), sshKeyName+".tmp-") {
			t.Errorf("leftover generation directory: %s", entry.Name())
		}
	}
}

func TestEnsureSSHKeyFailureKeepsConcurrentKey(t *testing.T) {
	stateDir := t.TempDir()
	path := filepath.Join(stateDir, sshKeyName)
	binDir := t.TempDir()
	// Simulate a loser whose ssh-keygen fails after another writer published
	// a complete key pair. The old code deleted that pair on failure.
	winner := filepath.Join(binDir, "winner.pub")
	if err := os.WriteFile(winner, []byte("ssh-ed25519 AAAA winner"), 0600); err != nil {
		t.Fatal(err)
	}
	shim := "#!/bin/sh\n" +
		"printf '%s\\n' 'winner-private' > \"$WINNER_KEY\"\n" +
		"cp \"$WINNER_PUB\" \"$WINNER_KEY.pub\"\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "ssh-keygen"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WINNER_KEY", path)
	t.Setenv("WINNER_PUB", winner)

	got, err := EnsureSSHKey(stateDir)
	if err != nil || got != path {
		t.Fatalf("EnsureSSHKey = (%q, %v), want (%q, nil)", got, err, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("winner's private key was deleted: %v", err)
	}
	if string(data) != "winner-private\n" {
		t.Errorf("winner's private key changed: %q", data)
	}
	if data, err := os.ReadFile(path + ".pub"); err != nil || string(data) != "ssh-ed25519 AAAA winner" {
		t.Errorf("winner's public key changed: %q, %v", data, err)
	}
}
