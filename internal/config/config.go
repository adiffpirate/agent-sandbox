// Package config stores the global server configuration in config.json.
package config

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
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
	// MonitoringRetentionDays is how many days of host/sandbox resource
	// history the monitor keeps (presets 7/15/30/90; custom 1..365).
	MonitoringRetentionDays int `json:"monitoring_retention_days"`
	// The web pipe (internal/webservices) publishes these host-global ports
	// on 127.0.0.1 only. Boot deliberately does NOT collision-check them:
	// the pipe's own asb-* containers (restart unless-stopped) own these
	// ports across host and daemon restarts — that is the expected steady
	// state, and Manager.Ensure tolerates it (it re-adopts or recreates the
	// containers). Third-party clashes and docker-absent fail closed at
	// sandbox boot, where Ensure reports them honestly.
	SearxngPort  int `json:"searxng_port"`
	TorSocksPort int `json:"tor_socks_port"`
	ReaderPort   int `json:"reader_port"`
	// UpdateChannelURL overrides the self-update release channel
	// (internal/update.DefaultChannelURL when empty). Tests and live
	// rehearsals point it at a local static server; the panel never edits it.
	UpdateChannelURL string `json:"update_channel_url,omitempty"`
}

func defaults() *ServerConfig {
	return &ServerConfig{
		PanelPort:               7678,
		Accel:                   "kvm",
		ModelPort:               8080,
		OpenCodeTarget:          "cli-linux-x64",
		BuildTimeout:            2400,
		MonitoringRetentionDays: 7,
		SearxngPort:             8888,
		TorSocksPort:            9050,
		ReaderPort:              8081,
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
	return fsutil.WriteFileAtomic(path, data, 0600)
}
