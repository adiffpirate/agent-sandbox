// Package sandbox holds the sandbox registry and per-instance metadata.
package sandbox

// Addon is one optional service that can be enabled for a sandbox.
// Provider names the chosen backend for provider-driven add-ons (web); it is
// empty for add-ons that take no backend (docker).
type Addon struct {
	Enabled  bool     `json:"enabled"`
	Provider string   `json:"provider,omitempty"`
	Images   []string `json:"images"`
}

// Settings is the persisted configuration of a sandbox.
type Settings struct {
	Agent       string           `json:"agent"`
	Model       string           `json:"model"`
	ContextSize int              `json:"context_size"`
	Memory      string           `json:"memory"`
	NetworkMode string           `json:"network_mode"`
	Domains     []string         `json:"domains"`
	WorkdirRO   bool             `json:"workdir_ro"`
	Addons      map[string]Addon `json:"addons"`
}
