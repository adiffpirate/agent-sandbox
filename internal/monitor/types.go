// Package monitor samples host and per-sandbox resource usage and keeps a
// bounded, tiered history for the panel.
package monitor

import "time"

const (
	SampleInterval       = 10 * time.Second
	MinRetentionDays     = 1
	MaxRetentionDays     = 365
	DefaultRetentionDays = 7
	MaxSeriesPoints      = 300
)

// PresetRetentionDays are the retention choices offered by the panel; a
// custom whole number of days in [MinRetentionDays, MaxRetentionDays] is
// also accepted.
var PresetRetentionDays = []int{7, 15, 30, 90}

// HostMetrics is one sample of host-wide resource usage. A nil pointer means
// the reading was unavailable for that sample (never coerced to zero).
type HostMetrics struct {
	CPUPct            *float64 `json:"cpuPct,omitempty"`
	MemUsedBytes      *int64   `json:"memUsedBytes,omitempty"`
	MemTotalBytes     *int64   `json:"memTotalBytes,omitempty"`
	MemAvailableBytes *int64   `json:"memAvailableBytes,omitempty"`
	DiskUsedBytes     *int64   `json:"diskUsedBytes,omitempty"`
	DiskTotalBytes    *int64   `json:"diskTotalBytes,omitempty"`
	DiskFreeBytes     *int64   `json:"diskFreeBytes,omitempty"`
	Load1             *float64 `json:"load1,omitempty"`
	Load5             *float64 `json:"load5,omitempty"`
	Load15            *float64 `json:"load15,omitempty"`
}

// SandboxMetrics is one sample of a sandbox's host-side footprint. Stopped
// sandboxes record Running=false with zero CPU/memory pointers (real zeros)
// while their disk footprint is still measured.
type SandboxMetrics struct {
	Running   bool     `json:"running"`
	CPUPct    *float64 `json:"cpuPct,omitempty"`
	MemBytes  *int64   `json:"memBytes,omitempty"`
	DiskBytes *int64   `json:"diskBytes,omitempty"`
}

// Sample is one stored timeline point. N is the number of raw samples a
// rolled-up bucket represents (omitempty when 1).
type Sample struct {
	T         int64                     `json:"t"`
	N         int                       `json:"n,omitempty"`
	Host      HostMetrics               `json:"host"`
	Sandboxes map[string]SandboxMetrics `json:"sandboxes,omitempty"`
}

// SandboxInfo is the host-side file layout the sampler reads for one sandbox.
type SandboxInfo struct {
	ID           string
	Folder       string
	SessionImage string
	QEMUPID      string
}

// Health is the server-side health verdict derived from stored samples.
type Health struct {
	State   string   `json:"state"`
	Reasons []string `json:"reasons"`
}

// HostPoint is one API host-series point (flat JSON with t + host fields).
type HostPoint struct {
	T int64 `json:"t"`
	HostMetrics
}

// SandboxPoint is one API sandbox-series point (flat JSON with t + metrics).
type SandboxPoint struct {
	T int64 `json:"t"`
	SandboxMetrics
}

// Snapshot is the result of Monitor.View.
type Snapshot struct {
	RetentionDays int
	Now           int64
	Health        Health
	Latest        *Sample
	Host          []HostPoint
	Sandboxes     map[string][]SandboxPoint
}

// Config configures a Monitor.
type Config struct {
	StateDir      string
	RetentionDays int
	// Interval overrides the sampling cadence (defaults to SampleInterval).
	// The browser acceptance harness links a long interval so seeded history
	// stays deterministic; production keeps the 10s default.
	Interval  time.Duration
	Sandboxes func() []SandboxInfo
	Logf      func(string)
}

func ptrF(v float64) *float64 { return &v }
func ptrI(v int64) *int64     { return &v }
