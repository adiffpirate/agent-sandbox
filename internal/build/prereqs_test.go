package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckPrereqsStructure(t *testing.T) {
	checks := CheckPrereqs()
	wantNames := []string{
		"curl", "ssh", "ssh-keygen", "qemu-system-x86_64", "qemu-img",
		"newuidmap", "nc", "haproxy", "socat", "rsync", "python3",
		"OCI registry", "ISO tool", "virtiofsd", "UEFI firmware", "/dev/kvm",
		"docker",
	}
	if len(checks) != len(wantNames) {
		t.Fatalf("CheckPrereqs returned %d checks (%v), want %d", len(checks), checkNames(checks), len(wantNames))
	}
	for i, check := range checks {
		if check.Name != wantNames[i] {
			t.Errorf("check %d name = %q, want %q", i, check.Name, wantNames[i])
		}
		if !check.OK && check.Help == "" {
			t.Errorf("check %q is not OK but has no Help text", check.Name)
		}
		if check.Name != "docker" && check.Advisory {
			t.Errorf("check %q is advisory; only docker may be advisory", check.Name)
		}
	}
	byName := map[string]PrereqCheck{}
	for _, check := range checks {
		byName[check.Name] = check
	}
	kvm, ok := byName["/dev/kvm"]
	if !ok {
		t.Fatal("no /dev/kvm check")
	}
	if !strings.Contains(kvm.Help, "sudo usermod -aG kvm") {
		t.Errorf("/dev/kvm Help %q does not quote the kvm-group command", kvm.Help)
	}
	docker, ok := byName["docker"]
	if !ok {
		t.Fatal("no docker check")
	}
	if !docker.Advisory {
		t.Error("docker check is not advisory")
	}
	if !strings.Contains(docker.Help, "the Docker add-on needs this") {
		t.Errorf("docker Help %q does not explain the add-on", docker.Help)
	}
}

func checkNames(checks []PrereqCheck) []string {
	names := make([]string, 0, len(checks))
	for _, check := range checks {
		names = append(names, check.Name)
	}
	return names
}

func TestUEFICandidateListsMatchBash(t *testing.T) {
	t.Setenv("OVMF_CODE_SOURCE", "/tmp/override-code.fd")
	t.Setenv("OVMF_VARS_SOURCE", "/tmp/override-vars.fd")
	wantCode := []string{
		"/tmp/override-code.fd",
		"/usr/share/OVMF/OVMF_CODE_4M.fd",
		"/usr/share/OVMF/OVMF_CODE.fd",
		"/usr/share/qemu/OVMF_CODE_4M.fd",
		"/usr/share/edk2/ovmf/OVMF_CODE_4M.fd",
		"/usr/share/ovmf/OVMF_CODE.fd",
		"/usr/share/ovmf/OVMF.fd",
	}
	if got := UEFICodeCandidates(); !equalStrings(got, wantCode) {
		t.Errorf("UEFICodeCandidates = %v, want %v", got, wantCode)
	}
	wantVars := []string{
		"/tmp/override-vars.fd",
		"/usr/share/OVMF/OVMF_VARS_4M.fd",
		"/usr/share/OVMF/OVMF_VARS.fd",
		"/usr/share/qemu/OVMF_VARS_4M.fd",
		"/usr/share/edk2/ovmf/OVMF_VARS_4M.fd",
		"/usr/share/ovmf/OVMF_VARS.fd",
	}
	if got := UEFIVarsCandidates(); !equalStrings(got, wantVars) {
		t.Errorf("UEFIVarsCandidates = %v, want %v", got, wantVars)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestISOToolPriority(t *testing.T) {
	dir := t.TempDir()
	writeFakeTool(t, dir, "xorriso")
	t.Setenv("PATH", dir)
	got, err := ISOTool()
	if err != nil {
		t.Fatalf("ISOTool with xorriso only: %v", err)
	}
	if want := []string{"xorriso", "-as", "mkisofs"}; !equalStrings(got, want) {
		t.Errorf("ISOTool = %v, want %v", got, want)
	}
	writeFakeTool(t, dir, "genisoimage")
	got, err = ISOTool()
	if err != nil {
		t.Fatalf("ISOTool with genisoimage: %v", err)
	}
	if want := []string{"genisoimage"}; !equalStrings(got, want) {
		t.Errorf("ISOTool = %v, want %v", got, want)
	}
}

func writeFakeTool(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
}

func TestRegistryBinaryEnvOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", t.TempDir())
	writeFakeTool(t, dir, "registry")
	override := filepath.Join(t.TempDir(), "registry-from-env")
	t.Setenv("REGISTRY_BIN", override)
	if got := RegistryBinary(); got != override {
		t.Errorf("RegistryBinary = %q, want REGISTRY_BIN %q", got, override)
	}
}

func TestRegistryBinaryFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got, want := RegistryBinary(), filepath.Join(home, ".local/bin/registry"); got != want {
		t.Errorf("RegistryBinary = %q, want %q", got, want)
	}
	writeFakeTool(t, dir, "registry")
	got, err := exec.LookPath("registry")
	if err != nil {
		t.Fatalf("LookPath(registry): %v", err)
	}
	if want := RegistryBinary(); got != want {
		t.Errorf("RegistryBinary = %q, want PATH result %q", want, got)
	}
}

func TestEnsureSSHKey(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not available")
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	path, err := EnsureSSHKey(stateDir)
	if err != nil {
		t.Fatalf("EnsureSSHKey: %v", err)
	}
	if want := filepath.Join(stateDir, "agent-sandbox_ed25519"); path != want {
		t.Errorf("EnsureSSHKey path = %q, want %q", path, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read private key: %v", err)
	}
	if !strings.Contains(string(data), "OPENSSH PRIVATE KEY") {
		t.Errorf("private key does not look like an OpenSSH key: %q", data)
	}
	if _, err := os.Stat(path + ".pub"); err != nil {
		t.Errorf("public key missing: %v", err)
	}
	again, err := EnsureSSHKey(stateDir)
	if err != nil || again != path {
		t.Fatalf("second EnsureSSHKey = (%q, %v), want (%q, nil)", again, err, path)
	}
	data2, err := os.ReadFile(path)
	if err != nil || string(data2) != string(data) {
		t.Errorf("second EnsureSSHKey regenerated the key: err=%v", err)
	}
}
