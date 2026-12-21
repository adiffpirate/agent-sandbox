package monitor

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// Monitor samples host and sandbox metrics on a fixed cadence and keeps the
// bounded history view used by the API.
type Monitor struct {
	cfg Config

	// Probe and clock seams (overridable by same-package tests before use).
	now       func() time.Time
	readFile  func(string) ([]byte, error)
	statFS    func(string, *syscall.Statfs_t) error
	running   func(string, string) bool
	newTicker func(time.Duration) (<-chan time.Time, func())

	sampler *sampler
	history *history

	mu        sync.Mutex
	sampleMu  sync.Mutex
	retention int
	interval  time.Duration
	samples   []Sample
	tickCount int
	started   bool
	stopped   bool
	stopCh    chan struct{}
	doneCh    chan struct{}
}

// New builds a Monitor for cfg. Invalid or unset retention falls back to
// DefaultRetentionDays; history is loaded from the state dir (a missing or
// corrupt file yields an empty/partial history).
func New(cfg Config) *Monitor {
	if cfg.RetentionDays < MinRetentionDays || cfg.RetentionDays > MaxRetentionDays {
		cfg.RetentionDays = DefaultRetentionDays
	}
	if cfg.Interval <= 0 {
		cfg.Interval = SampleInterval
	}
	m := &Monitor{
		cfg:       cfg,
		now:       time.Now,
		readFile:  os.ReadFile,
		statFS:    syscall.Statfs,
		running:   vm.Running,
		retention: cfg.RetentionDays,
		interval:  cfg.Interval,
		stopCh:    make(chan struct{}),
		doneCh:    make(chan struct{}),
	}
	m.newTicker = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTicker(d)
		return t.C, t.Stop
	}
	m.sampler = newSampler()
	m.applyProbesLocked()
	path := filepath.Join(cfg.StateDir, "monitoring", "samples.jsonl")
	m.history = loadHistory(path, cfg.Logf)
	m.samples = m.history.samples
	// Compaction on load: a restart after downtime (or a crash between a
	// retention change and its compact write) must not serve expired samples
	// or deleted-sandbox series, and the file self-heals immediately.
	m.compactLocked(m.now())
	return m
}

// applyProbesLocked copies the Monitor's probe seams into its sampler. The
// caller must hold sampleMu.
func (m *Monitor) applyProbesLocked() {
	m.sampler.readFile = m.readFile
	m.sampler.statFS = m.statFS
	m.sampler.running = m.running
}

func (m *Monitor) sandboxInfos() []SandboxInfo {
	if m.cfg.Sandboxes == nil {
		return nil
	}
	return m.cfg.Sandboxes()
}

// Start establishes the CPU baseline and begins the sampling loop. It is
// idempotent; the first stored sample arrives after one SampleInterval.
func (m *Monitor) Start() {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.mu.Unlock()

	// Baseline: computes deltas' starting counters without storing a sample.
	m.sampleMu.Lock()
	m.applyProbesLocked()
	_ = m.sampler.sample(m.now(), m.cfg.StateDir, m.sandboxInfos())
	m.sampleMu.Unlock()

	tick, stopTicker := m.newTicker(m.interval)
	go m.loop(tick, stopTicker)
}

func (m *Monitor) loop(tick <-chan time.Time, stopTicker func()) {
	defer close(m.doneCh)
	defer stopTicker()
	for {
		select {
		case <-m.stopCh:
			m.mu.Lock()
			m.compactLocked(m.now())
			m.mu.Unlock()
			return
		case <-tick:
			now := m.now()
			infos := m.sandboxInfos()
			m.sampleMu.Lock()
			m.applyProbesLocked()
			s := m.sampler.sample(now, m.cfg.StateDir, infos)
			m.sampleMu.Unlock()

			m.mu.Lock()
			m.history.samples = m.samples
			_ = m.history.appendSample(s)
			m.samples = m.history.samples
			m.tickCount++
			cutoff := now.Unix() - int64(m.retention)*86400
			kept := m.samples[:0]
			for _, x := range m.samples {
				if x.T >= cutoff {
					kept = append(kept, x)
				}
			}
			m.samples = kept
			m.history.samples = m.samples
			if m.tickCount%60 == 0 {
				m.compactLocked(now)
			}
			m.mu.Unlock()
		}
	}
}

// Stop stops the sampling loop and compacts the stored history. It is
// idempotent and safe to call when Start was never called.
func (m *Monitor) Stop() {
	m.mu.Lock()
	if !m.started || m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	m.mu.Unlock()
	close(m.stopCh)
	<-m.doneCh
}

// SetRetention updates retention days (ignoring out-of-range values), prunes
// expired samples immediately and compacts the stored file.
func (m *Monitor) SetRetention(days int) {
	if days < MinRetentionDays || days > MaxRetentionDays {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retention = days
	m.compactLocked(m.now())
}

// compactLocked rolls up and rewrites history using the current retention and
// sandbox registry. The caller must hold mu.
func (m *Monitor) compactLocked(now time.Time) {
	var keep map[string]bool
	if m.cfg.Sandboxes != nil {
		keep = make(map[string]bool)
		for _, sb := range m.cfg.Sandboxes() {
			keep[sb.ID] = true
		}
	}
	m.history.samples = m.samples
	_ = m.history.compact(now, m.retention, keep)
	m.samples = m.history.samples
}

// View returns a deep-copied snapshot for the requested window (window <= 0
// means all retained history). Series are thinned to MaxSeriesPoints.
func (m *Monitor) View(window time.Duration) Snapshot {
	m.mu.Lock()
	nowUnix := m.now().Unix()
	retention := m.retention
	var clipped, healthSamples []Sample
	var latest *Sample
	if n := len(m.samples); n > 0 {
		last := m.samples[n-1]
		l := cloneSample(last)
		latest = &l
		// evaluateHealth only reads the latest sample and the last 60s; clone
		// just that tail rather than the whole retained history.
		tailStart := n - 1
		for tailStart > 0 && m.samples[tailStart-1].T >= last.T-60 {
			tailStart--
		}
		healthSamples = cloneSamples(m.samples[tailStart:])
		startIdx := 0
		if window > 0 {
			cutoff := nowUnix - int64(window.Seconds())
			for startIdx < n && m.samples[startIdx].T < cutoff {
				startIdx++
			}
		}
		clipped = cloneSamples(m.samples[startIdx:])
	}
	m.mu.Unlock()

	health := evaluateHealth(healthSamples)

	hostSamples := make([]Sample, len(clipped))
	for i, s := range clipped {
		hostSamples[i] = Sample{T: s.T, N: s.N, Host: s.Host}
	}
	hostSamples = thinSamples(hostSamples, MaxSeriesPoints)
	host := make([]HostPoint, 0, len(hostSamples))
	for _, s := range hostSamples {
		host = append(host, HostPoint{T: s.T, HostMetrics: cloneHostMetrics(s.Host)})
	}

	seriesByID := make(map[string][]Sample)
	for _, s := range clipped {
		for id, metrics := range s.Sandboxes {
			seriesByID[id] = append(seriesByID[id], Sample{
				T:         s.T,
				N:         s.N,
				Sandboxes: map[string]SandboxMetrics{id: metrics},
			})
		}
	}
	sandboxes := make(map[string][]SandboxPoint, len(seriesByID))
	for id, series := range seriesByID {
		thinned := thinSamples(series, MaxSeriesPoints)
		points := make([]SandboxPoint, 0, len(thinned))
		for _, s := range thinned {
			metrics, ok := s.Sandboxes[id]
			if !ok {
				continue
			}
			points = append(points, SandboxPoint{T: s.T, SandboxMetrics: cloneSandboxMetrics(metrics)})
		}
		sandboxes[id] = points
	}

	return Snapshot{
		RetentionDays: retention,
		Now:           nowUnix,
		Health:        health,
		Latest:        latest,
		Host:          host,
		Sandboxes:     sandboxes,
	}
}

func cloneHostMetrics(in HostMetrics) HostMetrics {
	out := in
	if in.CPUPct != nil {
		out.CPUPct = ptrF(*in.CPUPct)
	}
	if in.MemUsedBytes != nil {
		out.MemUsedBytes = ptrI(*in.MemUsedBytes)
	}
	if in.MemTotalBytes != nil {
		out.MemTotalBytes = ptrI(*in.MemTotalBytes)
	}
	if in.MemAvailableBytes != nil {
		out.MemAvailableBytes = ptrI(*in.MemAvailableBytes)
	}
	if in.DiskUsedBytes != nil {
		out.DiskUsedBytes = ptrI(*in.DiskUsedBytes)
	}
	if in.DiskTotalBytes != nil {
		out.DiskTotalBytes = ptrI(*in.DiskTotalBytes)
	}
	if in.DiskFreeBytes != nil {
		out.DiskFreeBytes = ptrI(*in.DiskFreeBytes)
	}
	if in.Load1 != nil {
		out.Load1 = ptrF(*in.Load1)
	}
	if in.Load5 != nil {
		out.Load5 = ptrF(*in.Load5)
	}
	if in.Load15 != nil {
		out.Load15 = ptrF(*in.Load15)
	}
	return out
}

func cloneSandboxMetrics(in SandboxMetrics) SandboxMetrics {
	out := in
	if in.CPUPct != nil {
		out.CPUPct = ptrF(*in.CPUPct)
	}
	if in.MemBytes != nil {
		out.MemBytes = ptrI(*in.MemBytes)
	}
	if in.DiskBytes != nil {
		out.DiskBytes = ptrI(*in.DiskBytes)
	}
	return out
}

func cloneSample(in Sample) Sample {
	out := Sample{T: in.T, N: in.N, Host: cloneHostMetrics(in.Host)}
	if in.Sandboxes != nil {
		out.Sandboxes = make(map[string]SandboxMetrics, len(in.Sandboxes))
		for id, m := range in.Sandboxes {
			out.Sandboxes[id] = cloneSandboxMetrics(m)
		}
	}
	return out
}

func cloneSamples(in []Sample) []Sample {
	out := make([]Sample, 0, len(in))
	for _, s := range in {
		out = append(out, cloneSample(s))
	}
	return out
}
