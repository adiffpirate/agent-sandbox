package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestConfigDefaultsOnMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(%q) on missing file: %v", path, err)
	}
	if cfg == nil {
		t.Fatal("Load returned a nil config")
	}
	if cfg.PanelPort != 7678 {
		t.Errorf("PanelPort = %d, want 7678", cfg.PanelPort)
	}
	if cfg.BuildTimeout != 2400 {
		t.Errorf("BuildTimeout = %d, want 2400", cfg.BuildTimeout)
	}
	if cfg.Accel != "kvm" {
		t.Errorf("Accel = %q, want %q", cfg.Accel, "kvm")
	}
	if cfg.ModelPort != 8080 {
		t.Errorf("ModelPort = %d, want 8080", cfg.ModelPort)
	}
	if cfg.OpenCodeTarget != "cli-linux-x64" {
		t.Errorf("OpenCodeTarget = %q, want %q", cfg.OpenCodeTarget, "cli-linux-x64")
	}
}

func TestConfigSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	want := &ServerConfig{
		PanelPort:      8123,
		Accel:          "tcg",
		ModelHost:      "127.0.0.1",
		ModelPort:      9000,
		ModelKey:       "sk-test",
		PassHash:       "pbkdf2$200000$salt$hash",
		OpenCodePin:    "v1.2.3",
		OpenCodeTarget: "cli-linux-x64",
		HermesPin:      "abc123",
		HermesWebuiPin: "v0.52.735",
		ExtraPackages:  []string{"jq", "curl"},
		BuildTimeout:   300,
	}

	if err := want.Save(path); err != nil {
		t.Fatalf("Save(%q): %v", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q): %v", path, err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("config mode = %04o, want 0600", mode)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load(%q): %v", path, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load after Save = %+v, want %+v", got, want)
	}
}
