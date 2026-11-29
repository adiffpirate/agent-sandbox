package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// This file pins the install-time half of the update contract: install.sh
// (Plan C Task 9) and the self-update engine in this package must agree on
// the binary, unit, and release-asset names, and the deploy/ unit file must
// carry the rules the appliance depends on (KillMode=process, the serve
// command, user-level install). These repo files are committed, so a missing
// file is a failure, never a skip.

func TestUnitFileNameMatchesContract(t *testing.T) {
	// The path itself pins the name: the file must be named exactly UnitName.
	unitPath := filepath.Join("..", "..", "deploy", UnitName)
	if base := filepath.Base(unitPath); base != UnitName {
		t.Fatalf("unit path basename %q must equal UnitName %q", base, UnitName)
	}
	data, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("read the committed unit file %s: %v (install.sh and the self-update restart both key off this name)", unitPath, err)
	}
	var execStart, killMode, restart, wantedBy string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "ExecStart="):
			execStart = line
		case strings.HasPrefix(line, "KillMode="):
			killMode = line
		case strings.HasPrefix(line, "Restart="):
			restart = line
		case strings.HasPrefix(line, "WantedBy="):
			wantedBy = line
		}
	}
	if !strings.HasPrefix(execStart, "ExecStart=%h/.local/bin/"+BinaryName) || !strings.HasSuffix(execStart, BinaryName+" serve") {
		t.Errorf("ExecStart = %q, want %q ending in %q", execStart, "ExecStart=%h/.local/bin/"+BinaryName, BinaryName+" serve")
	}
	if killMode != "KillMode=process" {
		t.Errorf("KillMode = %q, want KillMode=process (VMs must outlive daemon restarts)", killMode)
	}
	if restart != "Restart=on-failure" {
		t.Errorf("Restart = %q, want Restart=on-failure", restart)
	}
	if wantedBy != "WantedBy=default.target" {
		t.Errorf("WantedBy = %q, want WantedBy=default.target (user unit)", wantedBy)
	}
	// Both commented DOCKER_HOST lines are pinned: the plan-literal %h form
	// and the rootless-socket %t form (install.sh narrates around them).
	for _, want := range []string{
		"# Environment=DOCKER_HOST=%t/docker.sock",
		"# Environment=DOCKER_HOST=%h/.docker/run/docker.sock",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("unit file must carry the commented line %q verbatim", want)
		}
	}
}

func TestInstallScriptMirrorsNamingConstants(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatalf("read the committed install.sh: %v", err)
	}
	text := string(data)
	for _, pair := range []struct{ assign, name string }{
		{`BINARY_NAME="`, BinaryName},
		{`UNIT_NAME="`, UnitName},
		{`ASSET_NAME="`, AssetName},
		{`SUMS_NAME="`, SumsName},
	} {
		if !strings.Contains(text, pair.assign+pair.name+`"`) {
			t.Errorf("install.sh must set %s%q\" — it installs/verifies the same names this package swaps (see the constants in update.go)", pair.assign, pair.name)
		}
	}
}

func TestInstallScriptHelpAndDryRunAreHermetic(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available on this host")
	}
	script := filepath.Join("..", "..", "install.sh")

	out, err := exec.Command(bash, script, "--help").CombinedOutput()
	if err != nil {
		t.Fatalf("bash install.sh --help: %v\n%s", err, out)
	}
	if !strings.Contains(strings.ToLower(string(out)), "usage") {
		t.Errorf("--help must print usage text, got:\n%s", out)
	}

	// Non-root --dry-run: exits 0, touches nothing, uses no network, and
	// still narrates every contract name.
	out, err = exec.Command(bash, script, "--dry-run").CombinedOutput()
	if err != nil {
		t.Fatalf("bash install.sh --dry-run (as uid %d): %v\n%s", os.Getuid(), err, out)
	}
	text := string(out)
	for _, want := range []string{AssetName, SumsName, UnitName, BinaryName, "dry-run:"} {
		if !strings.Contains(text, want) {
			t.Errorf("--dry-run output never mentions %q. Output:\n%s", want, text)
		}
	}
	// Exact apt line: pins the full package mapping off prereqs.go (and the
	// DEBIAN_FRONTEND env), so a dropped or added package fails the test.
	const wantApt = "dry-run: env DEBIAN_FRONTEND=noninteractive apt-get install -y curl openssh-client qemu-system-x86 qemu-utils ovmf virtiofsd haproxy socat xorriso uidmap rsync python3 netcat-openbsd"
	aptLine := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "dry-run: ") && strings.Contains(line, "apt-get install") {
			aptLine = line
		}
	}
	if aptLine != wantApt {
		t.Errorf("dry-run apt line = %q, want exactly %q", aptLine, wantApt)
	}
}
