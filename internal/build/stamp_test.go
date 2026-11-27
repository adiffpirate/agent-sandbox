package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeStampFixture(t *testing.T, stateDir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(stateDir, "vm-image.stamp"), []byte(content), 0600); err != nil {
		t.Fatalf("write stamp fixture: %v", err)
	}
}

func TestStampParse(t *testing.T) {
	stateDir := t.TempDir()
	writeStampFixture(t, stateDir, strings.Join([]string{
		"base_image=ubuntu-24.04-server-cloudimg-amd64.qcow2",
		"opencode=cli-linux-x64 2.2.7",
		"hermes=abc123",
		"hermes-webui=v0.52.735",
		"built=2026-11-27T12:00:00+00:00",
		"builder=go",
		"",
	}, "\n"))

	got, err := ReadStamp(stateDir)
	if err != nil {
		t.Fatalf("ReadStamp: %v", err)
	}
	want := Stamp{
		BaseImage:   "ubuntu-24.04-server-cloudimg-amd64.qcow2",
		OpenCode:    "cli-linux-x64 2.2.7",
		Hermes:      "abc123",
		HermesWebui: "v0.52.735",
		Built:       "2026-11-27T12:00:00+00:00",
		Builder:     "go",
	}
	if got != want {
		t.Errorf("ReadStamp = %+v, want %+v", got, want)
	}
	if !got.HasHermes() {
		t.Error("HasHermes() = false, want true")
	}
	if !got.BuiltByGo() {
		t.Error("BuiltByGo() = false, want true")
	}
}

func TestStampWithoutHermesLine(t *testing.T) {
	stateDir := t.TempDir()
	writeStampFixture(t, stateDir, "base_image=image.qcow2\nopencode=cli-linux-x64 2.2.7\nhermes-webui=v0.52.735\nbuilt=2026-11-27T12:00:00+00:00\n")

	got, err := ReadStamp(stateDir)
	if err != nil {
		t.Fatalf("ReadStamp: %v", err)
	}
	if got.HasHermes() {
		t.Error("HasHermes() = true for stamp with no hermes= line")
	}
	if got.BuiltByGo() {
		t.Error("BuiltByGo() = true for stamp with no builder=go line")
	}
}

func TestStampWithEmptyHermesValue(t *testing.T) {
	stateDir := t.TempDir()
	writeStampFixture(t, stateDir, "base_image=image.qcow2\nhermes=\n")

	got, err := ReadStamp(stateDir)
	if err != nil {
		t.Fatalf("ReadStamp: %v", err)
	}
	if got.HasHermes() {
		t.Error("HasHermes() = true for an empty hermes= value")
	}
}

func TestStampMissingFileReturnsError(t *testing.T) {
	if _, err := ReadStamp(t.TempDir()); err == nil {
		t.Error("ReadStamp on empty state dir succeeded, want an error")
	}
}

func TestWriteStampRoundTrip(t *testing.T) {
	stateDir := t.TempDir()
	want := Stamp{
		BaseImage:   "ubuntu-24.04-server-cloudimg-amd64.qcow2",
		OpenCode:    "cli-linux-x64 2.2.7",
		Hermes:      "abc123",
		HermesWebui: "v0.52.735",
		Built:       "2026-11-27T12:00:00+00:00",
		Builder:     "go",
	}
	if err := WriteStamp(stateDir, want); err != nil {
		t.Fatalf("WriteStamp: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(stateDir, "vm-image.stamp"))
	if err != nil {
		t.Fatalf("read written stamp: %v", err)
	}
	wantText := "base_image=ubuntu-24.04-server-cloudimg-amd64.qcow2\n" +
		"opencode=cli-linux-x64 2.2.7\n" +
		"hermes=abc123\n" +
		"hermes-webui=v0.52.735\n" +
		"built=2026-11-27T12:00:00+00:00\n" +
		"builder=go\n"
	if string(data) != wantText {
		t.Errorf("stamp content = %q, want %q", data, wantText)
	}

	got, err := ReadStamp(stateDir)
	if err != nil {
		t.Fatalf("ReadStamp after WriteStamp: %v", err)
	}
	if got != want {
		t.Errorf("ReadStamp after WriteStamp = %+v, want %+v", got, want)
	}
}

func TestWriteStampOmitsBuilderWhenUnset(t *testing.T) {
	stateDir := t.TempDir()
	if err := WriteStamp(stateDir, Stamp{BaseImage: "image.qcow2"}); err != nil {
		t.Fatalf("WriteStamp: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(stateDir, "vm-image.stamp"))
	if err != nil {
		t.Fatalf("read written stamp: %v", err)
	}
	if strings.Contains(string(data), "builder=") {
		t.Errorf("stamp has a builder line with Builder unset: %q", data)
	}
}
