package sandbox

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestPortsForSlot(t *testing.T) {
	want0 := Ports{SSH: 2222, LLMProxy: 11434, AgentWeb: 9090, AgentVM: 19090, Registry: 5000, HostProxy: 14000, WebPipe: 15000}
	if got := PortsForSlot(0); got != want0 {
		t.Fatalf("slot 0 ports = %+v, want %+v", got, want0)
	}
	want1 := Ports{SSH: 2232, LLMProxy: 11444, AgentWeb: 9100, AgentVM: 19100, Registry: 5010, HostProxy: 14010, WebPipe: 15010}
	if got := PortsForSlot(1); got != want1 {
		t.Fatalf("slot 1 ports = %+v, want %+v", got, want1)
	}
	want7 := Ports{SSH: 2292, LLMProxy: 11504, AgentWeb: 9160, AgentVM: 19160, Registry: 5070, HostProxy: 14070, WebPipe: 15070}
	if got := PortsForSlot(7); got != want7 {
		t.Fatalf("slot 7 ports = %+v, want %+v", got, want7)
	}

	// Each of the seven ports must move independently with the slot.
	p0 := reflect.ValueOf(want0)
	p1 := reflect.ValueOf(want1)
	for i := 0; i < p0.NumField(); i++ {
		if p0.Field(i).Int() == p1.Field(i).Int() {
			t.Errorf("port %s unchanged between slots 0 and 1", p0.Type().Field(i).Name)
		}
	}
}

func TestCreateSlugAndId(t *testing.T) {
	dir := t.TempDir()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	settings := Settings{Agent: "hermes", Model: "code", ContextSize: 124000, Memory: "8G", NetworkMode: "sites", Domains: []string{"example.com"}, WorkdirRO: true}
	sb, err := reg.Create("Kitchen Notes", "/srv/notes", settings)
	if err != nil {
		t.Fatal(err)
	}
	if sb.Name != "Kitchen Notes" || sb.Folder != "/srv/notes" {
		t.Fatalf("name/folder = %q/%q", sb.Name, sb.Folder)
	}
	if !strings.HasPrefix(sb.ID, "kitchen-notes-") {
		t.Fatalf("id %q has no kitchen-notes slug prefix", sb.ID)
	}
	if !regexp.MustCompile(`^kitchen-notes-[0-9a-f]{6}$`).MatchString(sb.ID) {
		t.Fatalf("id %q does not match slug + 6 hex", sb.ID)
	}
	if sb.Slot != 0 || sb.Ports != PortsForSlot(0) {
		t.Fatalf("slot/ports = %d/%+v", sb.Slot, sb.Ports)
	}
	if sb.Created == "" {
		t.Error("Created is empty")
	}
	if !reflect.DeepEqual(sb.Settings, settings) {
		t.Fatalf("settings = %+v, want %+v", sb.Settings, settings)
	}

	// A single-character slug is legal.
	one, err := reg.Create("a", "", Settings{})
	if err != nil {
		t.Fatalf("single-character name: %v", err)
	}
	if !regexp.MustCompile(`^a-[0-9a-f]{6}$`).MatchString(one.ID) {
		t.Fatalf("single-character id %q", one.ID)
	}
	if one.Slot != 1 {
		t.Fatalf("second sandbox slot = %d, want 1", one.Slot)
	}

	info, err := os.Stat(filepath.Join(dir, "sandboxes.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("sandboxes.json mode = %04o, want 0600", got)
	}
}

func TestBadNamesRejected(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cases := []string{
		"",
		"  ",
		"a b ",                  // trailing space
		strings.Repeat("a", 41), // 41 chars
		"!!",                    // slug fails the regex
		"a!!b",                  // punctuation inside also fails
	}
	for _, name := range cases {
		sb, err := reg.Create(name, "", Settings{})
		if !errors.Is(err, ErrBadName) {
			t.Errorf("Create(%q) error = %v, want ErrBadName (sandbox %+v)", name, err, sb)
		}
		if sb != nil {
			t.Errorf("Create(%q) returned a sandbox on error", name)
		}
	}
	if got := len(reg.List()); got != 0 {
		t.Fatalf("registry has %d entries after bad names, want 0", got)
	}
}

func TestDuplicateNamesRejected(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Create("Kitchen Notes", "", Settings{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kitchen-notes", "KITCHEN  NOTES", "Kitchen notes"} {
		if _, err := reg.Create(name, "", Settings{}); !errors.Is(err, ErrNameTaken) {
			t.Errorf("Create(%q) error = %v, want ErrNameTaken", name, err)
		}
	}
	if got := len(reg.List()); got != 1 {
		t.Fatalf("registry has %d entries after duplicate names, want 1", got)
	}
}

func TestSlotExhaustion(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		sb, err := reg.Create("Sandbox "+string(rune('A'+i)), "", Settings{})
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if sb.Slot != i || sb.Ports != PortsForSlot(i) {
			t.Fatalf("create %d: slot/ports = %d/%+v", i, sb.Slot, sb.Ports)
		}
	}
	sb, err := reg.Create("Eleventh", "", Settings{})
	if !errors.Is(err, ErrNoSlots) {
		t.Fatalf("11th Create error = %v, want ErrNoSlots (sandbox %+v)", err, sb)
	}
	if got := len(reg.List()); got != 10 {
		t.Fatalf("registry has %d entries after exhaustion, want 10", got)
	}
}

func TestRegistryReload(t *testing.T) {
	dir := t.TempDir()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, err := reg.Create("Kitchen Notes", "/srv/notes", Settings{Agent: "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := reg.Create("Work", "/srv/work", Settings{Agent: "hermes"})
	if err != nil {
		t.Fatal(err)
	}
	b.Settings.Model = "code"
	b.Settings.Memory = "4G"
	if err := reg.Update(b); err != nil {
		t.Fatal(err)
	}

	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	reg, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gotA, err := reg.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotB, err := reg.Get(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotA, a) || !reflect.DeepEqual(gotB, b) {
		t.Fatalf("reload mismatch:\n got A=%+v\nwant A=%+v\n got B=%+v\nwant B=%+v", gotA, a, gotB, b)
	}
	if gotA.Slot != 0 || gotA.Ports != PortsForSlot(0) || gotB.Slot != 1 || gotB.Ports != PortsForSlot(1) {
		t.Fatalf("reloaded slots/ports changed: A=%+v B=%+v", gotA, gotB)
	}
	if got := len(reg.List()); got != 2 {
		t.Fatalf("reloaded list length = %d, want 2", got)
	}

	// A rename onto an existing slug must be refused, leaving state untouched.
	gotB.Name = "KITCHEN  NOTES"
	if err := reg.Update(gotB); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("Update duplicate error = %v, want ErrNameTaken", err)
	}

	if err := reg.Remove(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Get(a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get removed error = %v, want ErrNotFound", err)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	reg, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(reg.List()); got != 1 || reg.List()[0].ID != b.ID {
		t.Fatalf("reload after Remove = %+v, want only B", reg.List())
	}
}

func TestPathsFor(t *testing.T) {
	p := PathsFor("/var/lib/agent-sandbox", "kitchen-notes-abc123")
	dir := filepath.Join("/var/lib/agent-sandbox", "instances", "kitchen-notes-abc123")
	want := Paths{
		Dir:             dir,
		SessionImage:    filepath.Join(dir, "vm-session-disk.qcow2"),
		OVMFVars:        filepath.Join(dir, "OVMF_VARS.fd"),
		FSSock:          filepath.Join(dir, "virtiofsd.sock"),
		QEMUPID:         filepath.Join(dir, "qemu.pid"),
		QEMULog:         filepath.Join(dir, "qemu.log"),
		VirtiofsdPID:    filepath.Join(dir, "virtiofsd.pid"),
		VirtiofsdLog:    filepath.Join(dir, "virtiofsd.log"),
		HAProxyConf:     filepath.Join(dir, "haproxy.conf"),
		HAProxyPID:      filepath.Join(dir, "haproxy.pid"),
		HAProxyLog:      filepath.Join(dir, "haproxy.log"),
		RegistryConf:    filepath.Join(dir, "registry.conf"),
		RegistryPID:     filepath.Join(dir, "registry.pid"),
		RegistryLog:     filepath.Join(dir, "registry.log"),
		RegistryDir:     filepath.Join(dir, "registry"),
		HostProxyScript: filepath.Join(dir, "host_proxy.py"),
		HostProxyPID:    filepath.Join(dir, "host_proxy.pid"),
		HostProxyLog:    filepath.Join(dir, "host_proxy.log"),
		WhitelistFile:   filepath.Join(dir, "dns-whitelist.txt"),
		EnvFile:         filepath.Join(dir, ".env"),
		HomeBackups:     filepath.Join(dir, "home-backups"),
	}
	if got := p; got != want {
		t.Fatalf("PathsFor = %+v, want %+v", got, want)
	}
}

// TestAddonIgnoresStaleProviderRow: rows written before the web add-on
// became {enabled}-only may still carry a "provider" key on disk. The
// Addon type no longer has that field, and encoding/json quietly drops
// unknown keys — an upgraded daemon must read an old sandboxes.json
// cleanly, the field simply gone. This pin is that json tolerance.
func TestAddonIgnoresStaleProviderRow(t *testing.T) {
	var a Addon
	if err := json.Unmarshal([]byte(`{"enabled":true,"provider":"legacy-row","images":["alpine:3.20"]}`), &a); err != nil {
		t.Fatal(err)
	}
	if want := (Addon{Enabled: true, Images: []string{"alpine:3.20"}}); !reflect.DeepEqual(a, want) {
		t.Fatalf("stale add-on row decoded as %+v, want %+v", a, want)
	}
	var s Settings
	if err := json.Unmarshal([]byte(`{"addons":{"web":{"enabled":true,"provider":"legacy-row"}}}`), &s); err != nil {
		t.Fatal(err)
	}
	if want := (Addon{Enabled: true}); !reflect.DeepEqual(s.Addons["web"], want) {
		t.Fatalf("stale web row decoded as %+v, want %+v", s.Addons["web"], want)
	}
}

func TestCloneSettingsCopiesForwards(t *testing.T) {
	s := Settings{Forwards: []int{3000, 5173}}
	c := cloneSettings(s)
	c.Forwards[0] = 9999
	if s.Forwards[0] != 3000 {
		t.Fatalf("clone aliased the Forwards slice: original now %v", s.Forwards)
	}
}
