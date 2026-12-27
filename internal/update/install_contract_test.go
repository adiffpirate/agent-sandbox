package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	// Both commented DOCKER_HOST lines are pinned verbatim — unix://
	// scheme included: a bare path is parsed by the docker CLI as a path
	// on tcp://localhost:2375, so the unit must not ship the trap.
	for _, want := range []string{
		"# Environment=DOCKER_HOST=unix://%t/docker.sock",
		"# Environment=DOCKER_HOST=unix://%h/.docker/run/docker.sock",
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
	// User-mode contract: the installer never runs as root and never
	// installs system packages — root-equivalent choices belong to the
	// user. The refusal guard must stay, with its "run it as yourself,
	// gaps are PRINTED" message. TestInstallScriptHelpAndDryRunAreHermetic
	// behaviorally re-checks the refusal when the test itself runs as root.
	if !strings.Contains(text, `"$EUID" -eq 0`) || !strings.Contains(text, "must NOT run as root") {
		t.Errorf(`install.sh must keep the root-refusal guard ([ "$EUID" -eq 0 ] + a "must NOT run as root" message) — it is the guarantee that nothing system-wide is ever installed`)
	}
	// The rootless wiring must write DOCKER_HOST with the unix:// scheme
	// (and systemd's %t specifier): a scheme-less socket path is parsed by
	// the docker CLI as a path on tcp://localhost:2375 — a silent wrong
	// endpoint (bug caught live when a wired rootless service still
	// reported no daemon).
	if !strings.Contains(text, `WIRE_SPEC='unix://%t/docker.sock'`) {
		t.Errorf("install.sh must wire DOCKER_HOST=unix://%%t/docker.sock — the scheme is load-bearing, not decoration")
	}
}

func TestInstallScriptHelpAndDryRunAreHermetic(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available on this host")
	}
	script := filepath.Join("..", "..", "install.sh")

	// --help works for everyone.
	out, err := exec.Command(bash, script, "--help").CombinedOutput()
	if err != nil {
		t.Fatalf("bash install.sh --help: %v\n%s", err, out)
	}
	if !strings.Contains(strings.ToLower(string(out)), "usage") {
		t.Errorf("--help must print usage text, got:\n%s", out)
	}

	// Running the installer as root must be REFUSED out loud (see the
	// textual guard pin above; this is the behavioral check, only possible
	// when the test suite itself runs as root).
	if os.Getuid() == 0 {
		out, err := exec.Command(bash, script, "--dry-run").CombinedOutput()
		if err == nil {
			t.Errorf("install.sh --dry-run as root exited 0; it must refuse root and exit nonzero")
		}
		if !strings.Contains(string(out), "must NOT run as root") {
			t.Errorf("install.sh as root must print the refusal, got:\n%s", out)
		}
		return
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
	// Exact prereq-guidance line: the sudo command the USER runs (the
	// installer prints it, never runs it). Pins the full package mapping
	// off prereqs.go, so a dropped or added package fails the test.
	const wantApt = "dry-run: sudo apt-get update && sudo apt-get install -y curl openssh-client qemu-system-x86 qemu-utils ovmf virtiofsd haproxy socat xorriso uidmap rsync python3 netcat-openbsd"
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

// TestInstallScriptNeverExecutesSudo is the static half of the user-mode
// guarantee (AGENTS.md principle 1): install.sh may PRINT sudo guidance
// for the human to run and decide on, but never executes a privileged
// command itself. Every line mentioning sudo/pkexec must be a comment, a
// guidance print (say/printf/die), the canonical APT_LINE assignment, or
// prose about the rule — any live privileged line fails with its number.
func TestInstallScriptNeverExecutesSudo(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatalf("read the committed install.sh: %v", err)
	}
	priv := regexp.MustCompile(`\b(sudo|pkexec)\b`)
	for i, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if !priv.MatchString(trimmed) {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "#"): // comment
		case strings.HasPrefix(trimmed, "say "), strings.Contains(trimmed, ` say "`),
			strings.HasPrefix(trimmed, "printf "), strings.HasPrefix(trimmed, "die "): // printed guidance
		case strings.HasPrefix(trimmed, `APT_LINE="`): // the canonical printed line
		case strings.Contains(trimmed, "sudo command"), strings.Contains(trimmed, "no sudo"),
			strings.Contains(trimmed, "sudo fallback"): // prose about the rule itself
		default:
			t.Errorf("install.sh:%d carries a live privileged command: %s — guidance must be printed, never executed (AGENTS.md principle 1)", i+1, trimmed)
		}
	}
}

// The dev deployment must record where and from which branch it was built:
// the panel's branch-tracking upgrade (internal/update/branch.go) only works
// because install.sh --dev writes this stamp. Pin the write's shape, its
// placement AFTER the successful swap (a failed build must not leave a stamp
// claiming a deploy), and the dry-run + panel narration.
func TestInstallScriptWritesDeployStamp(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatalf("read the committed install.sh: %v", err)
	}
	text := string(data)
	printf := `printf 'branch=%s\ncommit=%s\ncheckout=%s\ndeployed=%s\n'`
	if !strings.Contains(text, printf) {
		t.Errorf("install.sh must write the deploy stamp with exactly the keys the parser reads (branch/commit/checkout/deployed): missing %q", printf)
	}
	if !strings.Contains(text, `.local/share/agent-sandbox/deploy.stamp`) {
		t.Errorf("install.sh must write the stamp into the daemon's default state dir (.local/share/agent-sandbox/deploy.stamp) — the daemon reads it from its own state dir")
	}
	if !strings.Contains(text, `mkdir -p "$stamp_dir"`) {
		t.Errorf("install.sh must create the stamp dir before writing (a first install has no state dir yet)")
	}
	iStamp := strings.Index(text, printf)
	iSwap := strings.Index(text, `mv -f "$tmp_bin" "$USER_BIN/$BINARY_NAME"`)
	if iStamp < 0 || iSwap < 0 || iStamp < iSwap {
		t.Errorf("the stamp write (offset %d) must come AFTER the successful swap (offset %d) — a failed build must not leave a stamp claiming a deploy", iStamp, iSwap)
	}
	if !strings.Contains(text, "dry-run: write") || !strings.Contains(text, "deploy.stamp (branch/commit/checkout/deployed)") {
		t.Errorf("install.sh --dry-run must narrate the stamp write (hermetic dry-run contract)")
	}
	if !strings.Contains(text, "Check branch / Upgrade now") {
		t.Errorf("install.sh's closing dev narration must point at the panel button (Check branch / Upgrade now), not only the manual ritual")
	}
	if !strings.Contains(text, "WARNING: this checkout is detached") {
		t.Errorf("install.sh must warn on a detached HEAD: the stamp would record branch=HEAD and every later upgrade would refuse — the operator deserves to hear it at install time")
	}
}
