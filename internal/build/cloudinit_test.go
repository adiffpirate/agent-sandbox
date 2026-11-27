package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureUserKey = "ssh-ed25519 AAAATEST fixture-key"

func fixtureCloudInitInput() CloudInitInput {
	return CloudInitInput{
		SSHPub:           fixtureUserKey,
		AgentUser:        "agent",
		AgentUID:         1001,
		AgentGID:         1002,
		OpenCodeTarget:   "",
		OpenCodeVersion:  "2.2.7",
		HermesRef:        "",
		HermesWebui:      "v0.52.735",
		HermesMode:       "stable",
		RootPassword:     "rootpw",
		RegistryEndpoint: "10.0.2.100:5000",
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "tests", "fixtures", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func TestCloudInitMatchesFixture(t *testing.T) {
	want := readFixture(t, "cloudinit-user-data")
	got := []byte(CloudInitUserData(fixtureCloudInitInput()))
	if string(got) != string(want) {
		n := 0
		for n < len(got) && n < len(want) && got[n] == want[n] {
			n++
		}
		t.Errorf("CloudInitUserData differs from fixture at byte %d\ngot:  %q\nwant: %q", n, shorter(got, n), shorter(want, n))
	}
}

func TestCloudInitExtraPackagesMatchesBash(t *testing.T) {
	// Captured from the real bash create_cloud_init with EXTRA_PACKAGES="pkg1 pkg2".
	want := readFixture(t, "cloudinit-user-data-extra-packages")
	in := fixtureCloudInitInput()
	in.ExtraPackages = []string{"pkg1", "pkg2"}
	got := []byte(CloudInitUserData(in))
	if string(got) != string(want) {
		n := 0
		for n < len(got) && n < len(want) && got[n] == want[n] {
			n++
		}
		t.Errorf("CloudInitUserData with extra packages differs from bash at byte %d\ngot:  %q\nwant: %q", n, shorter(got, n), shorter(want, n))
	}
}

func TestCloudInitTrimsSSHPub(t *testing.T) {
	// bash expands $(cat "$SSH_PUB"), which strips trailing newlines.
	want := CloudInitUserData(fixtureCloudInitInput())
	in := fixtureCloudInitInput()
	in.SSHPub = fixtureUserKey + "\r\n\n"
	got := CloudInitUserData(in)
	if got != want {
		n := 0
		for n < len(got) && n < len(want) && got[n] == want[n] {
			n++
		}
		t.Errorf("trailing newlines in SSHPub changed user-data at byte %d\ngot:  %q\nwant: %q", n, shorter([]byte(got), n), shorter([]byte(want), n))
	}
}

func shorter(data []byte, at int) []byte {
	start := at - 40
	if start < 0 {
		start = 0
	}
	end := at + 80
	if end > len(data) {
		end = len(data)
	}
	return data[start:end]
}

func TestCloudInitMetaData(t *testing.T) {
	if got, want := CloudInitMetaData(), "instance-id: agent-sandbox\nlocal-hostname: agent-sandbox\n"; got != want {
		t.Errorf("CloudInitMetaData = %q, want %q", got, want)
	}
}

func TestCloudInitCustomCABlockPosition(t *testing.T) {
	// Shape produced by the bash create_cloud_init custom_ca_config block.
	block := "bootcmd:\n" +
		"  - [ cloud-init-per, instance, setup-ca, sh, -c, \"update-ca-certificates\" ]\n\n" +
		"ca_certs:\n  trusted:\n    - |\n" +
		"      -----BEGIN CERTIFICATE-----\n      Zm9v\n      -----END CERTIFICATE-----"
	in := fixtureCloudInitInput()
	in.CustomCAConfig = block
	out := CloudInitUserData(in)
	// bash heredoc: '#cloud-config', blank, $(echo -e "$custom_ca_config"),
	// blank, 'package_update: true'.
	wantPrefix := "#cloud-config\n\n" + block + "\n\npackage_update: true\n"
	if !strings.HasPrefix(out, wantPrefix) {
		t.Errorf("custom CA block is not at the bash position; got prefix %q", shorter([]byte(out), 0))
	}
	if !strings.Contains(CloudInitUserData(fixtureCloudInitInput()), "#cloud-config\n\n\n\npackage_update: true\n") {
		t.Error("empty CustomCAConfig did not keep the fixture's three blank lines")
	}
}

func TestCollectCustomCA(t *testing.T) {
	dir := t.TempDir()
	previous := customCADir
	customCADir = dir
	t.Cleanup(func() { customCADir = previous })

	for name, data := range map[string]string{
		"a.crt": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
		"b.crt": "BBBB\n\nCCCC",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := "bootcmd:\n" +
		"  - [ cloud-init-per, instance, setup-ca, sh, -c, \"update-ca-certificates\" ]\n\n" +
		"ca_certs:\n  trusted:" +
		"\n    - |\n      -----BEGIN CERTIFICATE-----\n      AAAA\n      -----END CERTIFICATE-----" +
		"\n    - |\n      BBBB\n      \n      CCCC"
	if got := CollectCustomCA(); got != want {
		t.Errorf("CollectCustomCA =\n%q\nwant\n%q", got, want)
	}
}

func TestCollectCustomCAEmpty(t *testing.T) {
	previous := customCADir
	customCADir = t.TempDir()
	t.Cleanup(func() { customCADir = previous })
	if got := CollectCustomCA(); got != "" {
		t.Errorf("CollectCustomCA with no certs = %q, want empty", got)
	}
}

func TestCloudInitPinsUidFirst(t *testing.T) {
	out := CloudInitUserData(fixtureCloudInitInput())
	start := strings.Index(out, "runcmd:\n")
	end := strings.Index(out, "\nchpasswd:")
	if start < 0 || end < start {
		t.Fatalf("runcmd block not found in user-data:\n%s", out)
	}
	runcmd := out[start:end]
	groupLine := "- getent group agent || groupadd -g 1002 agent"
	groupAt := strings.Index(runcmd, groupLine)
	if groupAt < 0 {
		t.Fatal("runcmd has no pinned groupadd step")
	}
	for _, later := range []string{"- usermod -u 1001 agent", "- curl -fsSL"} {
		at := strings.Index(runcmd, later)
		if at < 0 {
			t.Errorf("runcmd is missing %q", later)
		} else if at < groupAt {
			t.Errorf("%q appears before the pinned groupadd step", later)
		}
	}
	last := ""
	for _, line := range strings.Split(runcmd, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		last = trimmed
	}
	if want := "- echo agent-sandbox-provision-ok > /dev/console"; last != want {
		t.Errorf("last runcmd entry = %q, want %q", last, want)
	}
	powerAt, finalAt := strings.Index(out, "power_state:"), strings.Index(out, "final_message:")
	if powerAt < 0 || finalAt < 0 || powerAt > finalAt {
		t.Errorf("power_state: (offset %d) must precede final_message: (offset %d)", powerAt, finalAt)
	}
}

func TestSeedISO(t *testing.T) {
	if _, err := ISOTool(); err != nil {
		t.Skipf("no ISO tool available: %v", err)
	}
	dir := t.TempDir()
	userData := filepath.Join(dir, "user-data")
	metaData := filepath.Join(dir, "meta-data")
	if err := os.WriteFile(userData, readFixture(t, "cloudinit-user-data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaData, readFixture(t, "cloudinit-metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dir, "seed.iso")
	if err := SeedISO(userData, metaData, iso); err != nil {
		t.Fatalf("SeedISO: %v", err)
	}
	info, err := os.Stat(iso)
	if err != nil {
		t.Fatalf("stat seed ISO: %v", err)
	}
	if info.Size() == 0 {
		t.Error("seed ISO is empty")
	}
}
