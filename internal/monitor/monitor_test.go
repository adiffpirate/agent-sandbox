package monitor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func writeSamplesFile(t *testing.T, stateDir string, samples []Sample) {
	t.Helper()
	path := filepath.Join(stateDir, "monitoring", "samples.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var data []byte
	for _, s := range samples {
		line, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMonitorViewEmpty(t *testing.T) {
	m := New(Config{StateDir: t.TempDir()})
	snap := m.View(24 * time.Hour)
	if snap.Latest != nil {
		t.Errorf("Latest = %+v, want nil", snap.Latest)
	}
	if snap.Health.State != HealthUnknown {
		t.Errorf("Health.State = %q, want unknown", snap.Health.State)
	}
	if snap.RetentionDays != 7 {
		t.Errorf("RetentionDays = %d, want 7", snap.RetentionDays)
	}
	if snap.Host == nil || len(snap.Host) != 0 {
		t.Errorf("Host = %#v, want non-nil empty slice", snap.Host)
	}
	if snap.Sandboxes == nil || len(snap.Sandboxes) != 0 {
		t.Errorf("Sandboxes = %#v, want non-nil empty map", snap.Sandboxes)
	}
	_ = m.View(0) // must not panic
}

func TestMonitorStartBaselineThenFirstTick(t *testing.T) {
	dir := t.TempDir()
	files := map[string][]byte{
		"/proc/stat":    []byte("cpu  100 0 100 700 100 0 0 0 0 0\n"),
		"/proc/meminfo": []byte("MemTotal: 16777216 kB\nMemAvailable: 8388608 kB\n"),
		"/proc/loadavg": []byte("0.42 0.31 0.25 1/100 999\n"),
	}
	var nowVal time.Time
	m := New(Config{StateDir: dir})
	m.now = func() time.Time { return nowVal }
	m.readFile = func(path string) ([]byte, error) {
		if data, ok := files[path]; ok {
			return data, nil
		}
		return nil, errors.New("missing " + path)
	}
	m.statFS = func(_ string, st *syscall.Statfs_t) error {
		st.Blocks, st.Bfree, st.Bavail, st.Bsize = 1000, 400, 300, 1024
		return nil
	}
	m.running = func(string, string) bool { return false }
	ch := make(chan time.Time, 4)
	m.newTicker = func(time.Duration) (<-chan time.Time, func()) { return ch, func() {} }

	t0 := time.Unix(1_700_000_000, 0)
	nowVal = t0.Add(-10 * time.Second)
	m.Start()
	if snap := m.View(0); snap.Latest != nil {
		t.Errorf("after baseline Latest = %+v, want nil before first tick", snap.Latest)
	}

	files["/proc/stat"] = []byte("cpu  150 0 150 1100 0 0 0 0 0 0\n")
	nowVal = t0
	ch <- t0
	deadline := time.Now().Add(time.Second)
	for m.View(0).Latest == nil && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	snap := m.View(0)
	if snap.Latest == nil {
		t.Fatal("no sample after first tick")
	}
	if snap.Latest.T != t0.Unix() {
		t.Errorf("Latest.T = %d, want %d", snap.Latest.T, t0.Unix())
	}
	if snap.Latest.Host.CPUPct == nil {
		t.Error("first tick host CPUPct = nil, want delta from baseline")
	}
	if snap.Latest.Host.Load1 == nil || *snap.Latest.Host.Load1 != 0.42 {
		t.Errorf("first tick Load1 = %v, want 0.42", snap.Latest.Host.Load1)
	}

	files["/proc/stat"] = []byte("cpu  160 0 160 1180 0 0 0 0 0 0\n")
	nowVal = t0.Add(10 * time.Second)
	ch <- nowVal
	deadline = time.Now().Add(time.Second)
	for len(m.View(0).Host) < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if got := len(m.View(0).Host); got != 2 {
		t.Errorf("host points = %d, want 2 after second tick", got)
	}

	m.Stop()
	m.Stop() // idempotent, must not panic
}

func TestMonitorSetRetentionPrunesImmediatelyAndPersists(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	oldSample := Sample{
		T:    now.Add(-10 * 24 * time.Hour).Unix(),
		Host: HostMetrics{CPUPct: ptrF(1)},
		Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: true, CPUPct: ptrF(1), DiskBytes: ptrI(100)},
			"ghost": {Running: false, CPUPct: ptrF(0), MemBytes: ptrI(0), DiskBytes: ptrI(50)},
		},
	}
	recentSample := Sample{
		T:    now.Add(-24 * time.Hour).Unix(),
		Host: HostMetrics{CPUPct: ptrF(2)},
		Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: true, CPUPct: ptrF(2), DiskBytes: ptrI(100)},
			"ghost": {Running: false, CPUPct: ptrF(0), MemBytes: ptrI(0), DiskBytes: ptrI(50)},
		},
	}
	writeSamplesFile(t, dir, []Sample{oldSample, recentSample})
	ids := []string{"alpha", "ghost"}
	sandboxes := func() []SandboxInfo {
		out := make([]SandboxInfo, 0, len(ids))
		for _, id := range ids {
			out = append(out, SandboxInfo{ID: id})
		}
		return out
	}

	m := New(Config{StateDir: dir, RetentionDays: 30, Sandboxes: sandboxes})
	snap := m.View(0)
	if len(snap.Host) != 2 {
		t.Fatalf("initial host points = %d, want 2", len(snap.Host))
	}
	if len(snap.Sandboxes) != 2 {
		t.Fatalf("initial sandboxes = %v, want alpha+ghost", snap.Sandboxes)
	}

	ids = []string{"alpha"}
	m.SetRetention(7)
	snap = m.View(0)
	if snap.RetentionDays != 7 {
		t.Errorf("RetentionDays = %d, want 7", snap.RetentionDays)
	}
	if len(snap.Host) != 1 {
		t.Errorf("host points after SetRetention(7) = %d, want 1 (10d sample pruned)", len(snap.Host))
	}
	if _, ok := snap.Sandboxes["ghost"]; ok {
		t.Error("ghost sandbox series survived compaction keepIDs")
	}
	if _, ok := snap.Sandboxes["alpha"]; !ok {
		t.Error("alpha sandbox series dropped")
	}

	reloaded := New(Config{StateDir: dir, RetentionDays: 30, Sandboxes: sandboxes})
	rsnap := reloaded.View(0)
	if len(rsnap.Host) != 1 {
		t.Errorf("reloaded host points = %d, want 1", len(rsnap.Host))
	}
	if _, ok := rsnap.Sandboxes["ghost"]; ok {
		t.Error("ghost series survived in compacted file")
	}

	m.SetRetention(15)
	if len(m.View(0).Host) != 1 {
		t.Error("lengthening retention resurrected a pruned sample")
	}
	m.SetRetention(0)
	m.SetRetention(999)
	if got := m.View(0).RetentionDays; got != 15 {
		t.Errorf("invalid SetRetention changed retention to %d, want 15", got)
	}
}

func TestMonitorNewCompactsExpiredAndDeletedOnLoad(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeSamplesFile(t, dir, []Sample{
		{
			T:    now.Add(-10 * 24 * time.Hour).Unix(),
			Host: HostMetrics{CPUPct: ptrF(1)},
			Sandboxes: map[string]SandboxMetrics{
				"alpha": {Running: true, CPUPct: ptrF(1)},
				"ghost": {Running: false, CPUPct: ptrF(0)},
			},
		},
		{
			T:    now.Add(-time.Hour).Unix(),
			Host: HostMetrics{CPUPct: ptrF(2)},
			Sandboxes: map[string]SandboxMetrics{
				"alpha": {Running: true, CPUPct: ptrF(2)},
				"ghost": {Running: false, CPUPct: ptrF(0)},
			},
		},
	})
	provider := func() []SandboxInfo { return []SandboxInfo{{ID: "alpha"}} }
	m := New(Config{StateDir: dir, RetentionDays: 7, Sandboxes: provider})
	snap := m.View(0)
	if len(snap.Host) != 1 {
		t.Fatalf("View(0) host points after load = %d, want 1 (expired dropped at load)", len(snap.Host))
	}
	if _, ok := snap.Sandboxes["ghost"]; ok {
		t.Error("deleted ghost series survived load-time compaction")
	}
	reloaded := New(Config{StateDir: dir, RetentionDays: 7, Sandboxes: provider})
	if got := len(reloaded.View(0).Host); got != 1 {
		t.Errorf("reloaded host points = %d, want 1 (file compacted at load)", got)
	}
	if _, ok := reloaded.View(0).Sandboxes["ghost"]; ok {
		t.Error("reloaded file still contains ghost series")
	}
}

func TestMonitorStartUsesConfiguredInterval(t *testing.T) {
	m := New(Config{StateDir: t.TempDir(), Interval: 3 * time.Second})
	var got time.Duration
	ch := make(chan time.Time)
	m.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	m.newTicker = func(d time.Duration) (<-chan time.Time, func()) {
		got = d
		return ch, func() {}
	}
	m.Start()
	m.Stop()
	if got != 3*time.Second {
		t.Errorf("ticker interval = %s, want configured 3s", got)
	}
}

func TestMonitorViewClipsBeforeCloning(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	var samples []Sample
	for i := 0; i < 3000; i++ {
		age := time.Duration(2999-i) * 10 * time.Second
		samples = append(samples, Sample{
			T: now.Add(-age).Unix(),
			Host: HostMetrics{
				CPUPct:         ptrF(float64(i % 100)),
				MemUsedBytes:   ptrI(1),
				MemTotalBytes:  ptrI(2),
				DiskUsedBytes:  ptrI(1),
				DiskTotalBytes: ptrI(2),
			},
			Sandboxes: map[string]SandboxMetrics{
				"alpha": {Running: true, CPUPct: ptrF(float64(i % 50)), DiskBytes: ptrI(1000)},
			},
		})
	}
	writeSamplesFile(t, dir, samples)
	m := New(Config{StateDir: dir, RetentionDays: 7})
	allocs := testing.AllocsPerRun(1, func() {
		snap := m.View(30 * time.Second)
		if len(snap.Host) == 0 {
			t.Fatal("clipped view has no host points")
		}
	})
	if allocs > 4000 {
		t.Errorf("View(30s) allocated %.0f objects on a 3000-sample history; want <= 4000 (clip before cloning)", allocs)
	}
}

func TestMonitorViewWindowClipAndThin(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	var samples []Sample
	for i := 0; i < 900; i++ {
		age := time.Duration(899-i) * 8 * time.Second
		samples = append(samples, Sample{
			T:    now.Add(-age).Unix(),
			Host: HostMetrics{CPUPct: ptrF(float64(i % 100))},
			Sandboxes: map[string]SandboxMetrics{
				"alpha": {Running: true, CPUPct: ptrF(float64(i % 50)), DiskBytes: ptrI(1000)},
			},
		})
	}
	writeSamplesFile(t, dir, samples)
	m := New(Config{StateDir: dir, RetentionDays: 7})

	hour := m.View(time.Hour)
	if len(hour.Host) == 0 || len(hour.Host) > MaxSeriesPoints {
		t.Errorf("hour host len = %d, want 1..%d", len(hour.Host), MaxSeriesPoints)
	}
	cutoff := hour.Now - 3600
	for _, p := range hour.Host {
		if p.T < cutoff {
			t.Errorf("host point T=%d older than window cutoff %d", p.T, cutoff)
		}
	}
	all := m.View(0)
	if len(all.Host) > MaxSeriesPoints {
		t.Errorf("all host len = %d, want <= %d", len(all.Host), MaxSeriesPoints)
	}
	if series := all.Sandboxes["alpha"]; len(series) == 0 || len(series) > MaxSeriesPoints {
		t.Errorf("sandbox series len = %d, want 1..%d", len(series), MaxSeriesPoints)
	}
}

func TestMonitorViewClonesSamples(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeSamplesFile(t, dir, []Sample{
		{T: now.Add(-20 * time.Second).Unix(), Host: HostMetrics{CPUPct: ptrF(10)}, Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: true, CPUPct: ptrF(10), DiskBytes: ptrI(100)},
		}},
		{T: now.Add(-10 * time.Second).Unix(), Host: HostMetrics{CPUPct: ptrF(20)}, Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: true, CPUPct: ptrF(20), DiskBytes: ptrI(200)},
		}},
	})
	m := New(Config{StateDir: dir, RetentionDays: 7})

	snap := m.View(0)
	if snap.Latest == nil || snap.Latest.Sandboxes == nil {
		t.Fatal("missing latest sample/map")
	}
	*snap.Host[0].CPUPct = 999
	*snap.Latest.Host.CPUPct = 888
	*snap.Sandboxes["alpha"][0].CPUPct = 777
	snap.Latest.Sandboxes["alpha"] = SandboxMetrics{Running: false}
	snap.Latest.Sandboxes["injected"] = SandboxMetrics{Running: true}

	again := m.View(0)
	if *again.Host[0].CPUPct != 10 {
		t.Errorf("host CPUPct mutated through returned snapshot: %v", *again.Host[0].CPUPct)
	}
	if *again.Latest.Host.CPUPct != 20 {
		t.Errorf("latest CPUPct mutated through returned snapshot: %v", *again.Latest.Host.CPUPct)
	}
	if *again.Sandboxes["alpha"][0].CPUPct != 10 {
		t.Errorf("sandbox series CPUPct mutated through returned snapshot: %v", *again.Sandboxes["alpha"][0].CPUPct)
	}
	if !again.Latest.Sandboxes["alpha"].Running {
		t.Error("latest sandbox map mutated through returned snapshot")
	}
	if _, ok := again.Latest.Sandboxes["injected"]; ok {
		t.Error("latest sandbox map add leaked into stored sample")
	}
}
