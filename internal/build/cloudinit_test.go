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
