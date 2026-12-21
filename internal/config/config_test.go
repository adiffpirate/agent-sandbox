package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	if cfg.SearxngPort != 8888 {
		t.Errorf("SearxngPort = %d, want 8888", cfg.SearxngPort)
	}
	if cfg.TorSocksPort != 9050 {
		t.Errorf("TorSocksPort = %d, want 9050", cfg.TorSocksPort)
	}
	if cfg.ReaderPort != 8081 {
		t.Errorf("ReaderPort = %d, want 8081", cfg.ReaderPort)
	}
}

func TestConfigSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	want := &ServerConfig{
		PanelPort:               8123,
		Accel:                   "tcg",
		ModelHost:               "127.0.0.1",
		ModelPort:               9000,
		ModelKey:                "sk-test",
		PassHash:                "pbkdf2$200000$salt$hash",
		OpenCodePin:             "v1.2.3",
		OpenCodeTarget:          "cli-linux-x64",
		HermesPin:               "abc123",
		HermesWebuiPin:          "v0.52.735",
		ExtraPackages:           []string{"jq", "curl"},
		BuildTimeout:            300,
		MonitoringRetentionDays: 30,
		// update_channel_url (Plan C Task 8) overrides the release channel;
		// the round trip must survive it, and an unset one stays omitted.
		UpdateChannelURL: "http://127.0.0.1:9/late.json",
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

func TestConfigMonitoringRetentionDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MonitoringRetentionDays != 7 {
		t.Errorf("MonitoringRetentionDays = %d, want default 7", cfg.MonitoringRetentionDays)
	}
}

func TestConfigMonitoringRetentionOldFileDecodesDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"panel_port":7678,"accel":"kvm"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MonitoringRetentionDays != 7 {
		t.Errorf("old config decoded MonitoringRetentionDays = %d, want default 7", cfg.MonitoringRetentionDays)
	}
}

// update_channel_url is optional: an appliance that never overrides the
// channel must not grow the key, and defaults must load it empty.
func TestConfigOmitsUnsetUpdateChannel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := defaults().Save(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "update_channel_url") {
		t.Errorf("default config carries an empty update_channel_url key: %s", data)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdateChannelURL != "" {
		t.Errorf("UpdateChannelURL = %q, want empty by default", got.UpdateChannelURL)
	}
}
