// Package config stores the global server configuration in config.json.
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// ServerConfig is the persistent configuration of the appliance server.
type ServerConfig struct {
	PanelPort      int      `json:"panel_port"`
	Accel          string   `json:"accel"`
	ModelHost      string   `json:"model_host"`
	ModelPort      int      `json:"model_port"`
	ModelKey       string   `json:"model_key"`
	PassHash       string   `json:"pass_hash"`
	OpenCodePin    string   `json:"opencode_pin"`
	OpenCodeTarget string   `json:"opencode_target"`
	HermesPin      string   `json:"hermes_pin"`
	HermesWebuiPin string   `json:"hermes_webui_pin"`
	ExtraPackages  []string `json:"extra_packages"`
	BuildTimeout   int      `json:"build_timeout"`
}

func defaults() *ServerConfig {
	return &ServerConfig{
		PanelPort:      7678,
		Accel:          "kvm",
		ModelPort:      8080,
		OpenCodeTarget: "cli-linux-x64",
		BuildTimeout:   2400,
	}
}

// Load reads the config at path; a missing file yields defaults.
func Load(path string) (*ServerConfig, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaults(), nil
	}
	if err != nil {
		return nil, err
	}
	cfg := defaults()
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Save writes the config as 0600 JSON, replacing it atomically.
func (c *ServerConfig) Save(path string) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config.json.tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		f.Close()
		os.Remove(tmp)
	}
	if err := f.Chmod(0600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
