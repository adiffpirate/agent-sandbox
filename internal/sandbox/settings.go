// Package sandbox holds the sandbox registry and per-instance metadata.
package sandbox

// Addon is one optional service that can be enabled for a sandbox. The
// web add-on is {enabled} only — the host web pipe it turns on carries no
// provider choice; docker is {enabled, images}.
type Addon struct {
	Enabled bool     `json:"enabled"`
	Images  []string `json:"images"`
}

// Settings is the persisted configuration of a sandbox.
type Settings struct {
	Agent       string   `json:"agent"`
	Model       string   `json:"model"`
	ContextSize int      `json:"context_size"`
	Memory      string   `json:"memory"`
	NetworkMode string   `json:"network_mode"`
	Domains     []string `json:"domains"`
	Forwards    []int    `json:"forwards"`
	// ForwardsLAN is the operator's LAN toggle for the whole forward list:
	// on, the declared hostfwd binds every host interface; off (the default)
	// keeps them loopback-only. The fixed control pair never rides it.
	ForwardsLAN bool `json:"forwards_lan"`
	// Instructions is the operator's optional global instruction text: it
	// rides under the appliance's standing notice in both agents' instruction
	// files at every boot (guest.RenderNotice). Empty = the notice alone.
	Instructions string           `json:"instructions"`
	WorkdirRO    bool             `json:"workdir_ro"`
	Addons       map[string]Addon `json:"addons"`
}
