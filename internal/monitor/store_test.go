package monitor

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHistoryAppendReloadAndPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "monitoring", "samples.jsonl")
	h := loadHistory(path, nil)
	if err := h.appendSample(Sample{T: 100, Host: HostMetrics{CPUPct: ptrF(10)}}); err != nil {
		t.Fatalf("append first: %v", err)
	}
	if err := h.appendSample(Sample{T: 110, Host: HostMetrics{CPUPct: ptrF(20)}}); err != nil {
		t.Fatalf("append second: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("file mode = %04o, want 0600", info.Mode().Perm())
	}
	dinfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dinfo.Mode().Perm() != 0700 {
		t.Errorf("dir mode = %04o, want 0700", dinfo.Mode().Perm())
	}
	reloaded := loadHistory(path, nil)
	if len(reloaded.samples) != 2 {
		t.Fatalf("reloaded %d samples, want 2", len(reloaded.samples))
	}
	if reloaded.samples[0].T != 100 || reloaded.samples[1].T != 110 {
		t.Errorf("reloaded times = %d,%d want 100,110", reloaded.samples[0].T, reloaded.samples[1].T)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	lines := 0
	for sc.Scan() {
		var s Sample
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Errorf("line %d is not a Sample: %v", lines, err)
		}
		lines++
	}
	if lines != 2 {
		t.Errorf("decoded %d lines, want 2", lines)
	}
}

func TestHistoryToleratesCorruptTrailingLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "monitoring", "samples.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Sample{T: 123, Host: HostMetrics{Load1: ptrF(0.1)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, []byte("\n{broken\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	h := loadHistory(path, nil)
	if len(h.samples) != 1 || h.samples[0].T != 123 {
		t.Fatalf("loaded %+v, want the one valid sample T=123", h.samples)
	}
}

func TestRollupTierBoundariesAndWeightedMerge(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	t.Run("raw under one hour", func(t *testing.T) {
		ts := now.Add(-30 * time.Minute).Unix()
		out := rollupSamples([]Sample{{T: ts, Host: HostMetrics{CPUPct: ptrF(12)}}}, now, 7, nil)
		if len(out) != 1 {
			t.Fatalf("len = %d, want 1", len(out))
		}
		if out[0].T != ts {
			t.Errorf("T = %d, want %d", out[0].T, ts)
		}
		if n := out[0].N; n != 0 && n != 1 {
			t.Errorf("N = %d, want omitted/1", n)
		}
	})
	t.Run("minute bucket weighted average", func(t *testing.T) {
		base := now.Add(-2 * time.Hour).Unix()
		base = base - base%60
		a := Sample{T: base + 5, N: 1, Host: HostMetrics{CPUPct: ptrF(10)}}
		b := Sample{T: base + 25, N: 1, Host: HostMetrics{CPUPct: ptrF(30)}}
		out := rollupSamples([]Sample{a, b}, now, 7, nil)
		if len(out) != 1 {
			t.Fatalf("len = %d, want 1 merged minute bucket: %+v", len(out), out)
		}
		if out[0].T != base || out[0].T%60 != 0 {
			t.Errorf("T = %d, want minute floor %d", out[0].T, base)
		}
		if out[0].N != 2 {
			t.Errorf("N = %d, want 2", out[0].N)
		}
		if out[0].Host.CPUPct == nil || math.Abs(*out[0].Host.CPUPct-20) > 0.001 {
			t.Errorf("CPUPct = %v, want 20", out[0].Host.CPUPct)
		}
	})
	t.Run("15 minute tier", func(t *testing.T) {
		ts := now.Add(-10 * 24 * time.Hour).Unix()
		out := rollupSamples([]Sample{{T: ts}}, now, 30, nil)
		if len(out) != 1 || out[0].T%900 != 0 {
			t.Errorf("out = %+v, want one 15m-floored point", out)
		}
	})
	t.Run("hourly tier", func(t *testing.T) {
		ts := now.Add(-40 * 24 * time.Hour).Unix()
		out := rollupSamples([]Sample{{T: ts}}, now, 365, nil)
		if len(out) != 1 || out[0].T%3600 != 0 {
			t.Errorf("out = %+v, want one 1h-floored point", out)
		}
	})
	t.Run("sandbox running OR and recorded zeros", func(t *testing.T) {
		base := now.Add(-2 * time.Hour).Unix()
		base = base - base%60
		a := Sample{T: base + 5, Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: true, CPUPct: ptrF(0)},
			"stale": {Running: true, CPUPct: ptrF(50)},
		}}
		b := Sample{T: base + 15, Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: false, CPUPct: ptrF(40)},
		}}
		out := rollupSamples([]Sample{a, b}, now, 7, map[string]bool{"alpha": true})
		if len(out) != 1 {
			t.Fatalf("len = %d, want 1", len(out))
		}
		alpha, ok := out[0].Sandboxes["alpha"]
		if !ok {
			t.Fatal("alpha sandbox missing from merged bucket")
		}
		if !alpha.Running {
			t.Error("merged Running = false, want OR true")
		}
		if alpha.CPUPct == nil || math.Abs(*alpha.CPUPct-20) > 0.001 {
			t.Errorf("merged CPUPct = %v, want 20", alpha.CPUPct)
		}
		if _, exists := out[0].Sandboxes["stale"]; exists {
			t.Error("deleted sandbox series survived keepIDs pruning")
		}
	})
	t.Run("missing fields preserved and weighted present only", func(t *testing.T) {
		base := now.Add(-2 * time.Hour).Unix()
		base = base - base%60
		a := Sample{T: base + 5, N: 1, Host: HostMetrics{CPUPct: ptrF(10)}, Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: true, CPUPct: ptrF(10)},
		}}
		b := Sample{T: base + 15, N: 3, Host: HostMetrics{CPUPct: ptrF(40), MemUsedBytes: ptrI(100)}, Sandboxes: map[string]SandboxMetrics{
			"alpha": {Running: true, CPUPct: ptrF(40), MemBytes: ptrI(100)},
		}}
		out := rollupSamples([]Sample{a, b}, now, 7, nil)
		if len(out) != 1 {
			t.Fatalf("len = %d, want 1", len(out))
		}
		if out[0].Host.CPUPct == nil || math.Abs(*out[0].Host.CPUPct-32.5) > 0.001 {
			t.Errorf("host CPUPct = %v, want 32.5", out[0].Host.CPUPct)
		}
		if out[0].Host.MemUsedBytes == nil || *out[0].Host.MemUsedBytes != 100 {
			t.Errorf("host MemUsedBytes = %v, want 100 (weight of present only)", out[0].Host.MemUsedBytes)
		}
		if out[0].Host.Load1 != nil {
			t.Errorf("host Load1 = %v, want nil (absent in all inputs)", out[0].Host.Load1)
		}
		alpha := out[0].Sandboxes["alpha"]
		if alpha.CPUPct == nil || math.Abs(*alpha.CPUPct-32.5) > 0.001 {
			t.Errorf("sandbox CPUPct = %v, want 32.5", alpha.CPUPct)
		}
		if alpha.MemBytes == nil || *alpha.MemBytes != 100 {
			t.Errorf("sandbox MemBytes = %v, want 100", alpha.MemBytes)
		}
		if _, exists := out[0].Sandboxes["beta"]; exists {
			t.Error("absent sandbox appeared in merged bucket")
		}
	})
}

func TestRollupDropsExpiredSamples(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	oldTS := now.Add(-7*24*time.Hour - time.Second).Unix()
	keepTS := now.Add(-6*24*time.Hour - 23*time.Hour).Unix()
	out := rollupSamples([]Sample{{T: oldTS}, {T: keepTS}}, now, 7, nil)
	if len(out) != 1 {
		t.Fatalf("len = %d, want 1 (expired dropped): %+v", len(out), out)
	}
}

func TestRollupBoundedAtMaxRetention(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	base := now.Unix()
	var samples []Sample
	for i := 0; i < 360; i++ {
		samples = append(samples, Sample{T: base - int64(i)*10})
	}
	for i := 1; i <= 10080; i++ {
		samples = append(samples, Sample{T: base - 3600 - int64(i)*60})
	}
	for i := 0; i < 2208; i++ {
		samples = append(samples, Sample{T: base - 7*86400 - int64(i)*900})
	}
	for i := 0; i < 8040; i++ {
		samples = append(samples, Sample{T: base - 30*86400 - int64(i)*3600})
	}
	out := rollupSamples(samples, now, 365, nil)
	if len(out) > 21000 {
		t.Errorf("rollup length = %d, want <= 21000", len(out))
	}
	for i := 1; i < len(out); i++ {
		if out[i].T <= out[i-1].T {
			t.Fatalf("timestamps not strictly ascending at %d: %d <= %d", i, out[i].T, out[i-1].T)
		}
	}
}

func TestThinSamplesCapsAndPreservesGaps(t *testing.T) {
	var samples []Sample
	for i := 0; i < 1000; i++ {
		s := Sample{T: 1000 + int64(i)*10}
		if i >= 100 { // first 100 samples all lack CPU (gap group)
			s.Host.CPUPct = ptrF(float64(i))
		}
		samples = append(samples, s)
	}
	out := thinSamples(samples, 300)
	if len(out) > 300 || len(out) == 0 {
		t.Fatalf("len = %d, want 1..300", len(out))
	}
	for i := 1; i < len(out); i++ {
		if out[i].T <= out[i-1].T {
			t.Fatalf("timestamps not ascending at %d", i)
		}
	}
	if out[0].Host.CPUPct != nil {
		t.Errorf("first group CPUPct = %v, want nil (all-nil gap preserved)", *out[0].Host.CPUPct)
	}
	for _, p := range out[1:] {
		if p.Host.CPUPct != nil && (*p.Host.CPUPct < 100 || *p.Host.CPUPct > 1099) {
			t.Errorf("averaged CPUPct out of range: %v", *p.Host.CPUPct)
		}
	}
}

func TestHistoryCompactAtomicNoTempLeftovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "monitoring", "samples.jsonl")
	h := loadHistory(path, nil)
	now := time.Unix(1_700_000_000, 0)
	if err := h.appendSample(Sample{T: now.Add(-40 * 24 * time.Hour).Unix(), Host: HostMetrics{CPUPct: ptrF(1)}}); err != nil {
		t.Fatal(err)
	}
	if err := h.appendSample(Sample{T: now.Add(-time.Hour).Unix(), Host: HostMetrics{CPUPct: ptrF(2)}}); err != nil {
		t.Fatal(err)
	}
	if err := h.compact(now, 30, nil); err != nil {
		t.Fatalf("compact: %v", err)
	}
	reloaded := loadHistory(path, nil)
	if len(reloaded.samples) != 1 {
		t.Fatalf("reloaded %d samples after compact, want 1", len(reloaded.samples))
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "samples.jsonl" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("dir entries = %v, want only samples.jsonl", names)
	}
}

func TestHistoryAppendFailureLogsAndReturnsError(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(parent, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "monitoring", "samples.jsonl")
	var logs []string
	h := loadHistory(path, nil)
	h.logf = func(s string) { logs = append(logs, s) }
	err := h.appendSample(Sample{T: 500, Host: HostMetrics{CPUPct: ptrF(3)}})
	if err == nil {
		t.Fatal("appendSample returned nil error for an unwritable path")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "monitoring") && !strings.Contains(logs[0], "samples") && !strings.Contains(logs[0], "not-a-dir") {
		t.Errorf("logs = %v, want one failure line naming the path", logs)
	}
	if len(h.samples) != 1 || h.samples[0].T != 500 {
		t.Errorf("in-memory samples = %+v, want the appended sample kept", h.samples)
	}
}
