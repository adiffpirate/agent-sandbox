package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// TestVersionFlagPinsBuildStamp: install.sh logs old->new daemon versions by
// running `agentsandboxd --version` before swapping the binary; the printed
// line must be exactly the ldflag build stamp (the stamp the API later
// echoes as internal/api.Version) and the exit must be clean (run returns
// nil). No state dir, no network, no server — --version is inert.
func TestVersionFlagPinsBuildStamp(t *testing.T) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stdout: %v", err)
	}
	os.Stdout = w
	runErr := run([]string{"--version"})
	_ = w.Close()
	os.Stdout = old
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read captured stdout: %v", readErr)
	}
	if runErr != nil {
		t.Fatalf("--version must succeed, run returned %v", runErr)
	}
	if got := strings.TrimSpace(string(out)); got != version {
		t.Errorf("--version printed %q, want the build stamp %q", got, version)
	}
}
