package monitor

import (
	"reflect"
	"strings"
	"testing"
)

func healthyHost() HostMetrics {
	return HostMetrics{
		CPUPct:            ptrF(10),
		MemTotalBytes:     ptrI(1000),
		MemUsedBytes:      ptrI(400),
		MemAvailableBytes: ptrI(600),
		DiskTotalBytes:    ptrI(1000),
		DiskUsedBytes:     ptrI(500),
		DiskFreeBytes:     ptrI(500),
	}
}

func TestEvaluateHealthUnknown(t *testing.T) {
	h := evaluateHealth(nil)
	if h.State != HealthUnknown {
		t.Errorf("empty state = %q, want unknown", h.State)
	}
	if h.Reasons == nil || len(h.Reasons) != 0 {
		t.Errorf("empty reasons = %#v, want non-nil empty slice", h.Reasons)
	}
	onlyLoad := evaluateHealth([]Sample{{T: 100, Host: HostMetrics{Load1: ptrF(0.5)}}})
	if onlyLoad.State != HealthUnknown {
		t.Errorf("only-load state = %q, want unknown", onlyLoad.State)
	}
}

func TestEvaluateHealthOKAndCPUWindow(t *testing.T) {
	var samples []Sample
	for i := 0; i < 6; i++ {
		m := healthyHost()
		m.CPUPct = ptrF(float64(10 + i))
		samples = append(samples, Sample{T: 100 + int64(i)*10, Host: m})
	}
	h := evaluateHealth(samples)
	if h.State != HealthOK {
		t.Errorf("state = %q, want ok (reasons %v)", h.State, h.Reasons)
	}
	if len(h.Reasons) != 0 {
		t.Errorf("ok reasons = %v, want none", h.Reasons)
	}

	// Five samples with CPU 99: CPU check needs 6 samples covering the 60s window.
	var five []Sample
	for i := 0; i < 5; i++ {
		m := healthyHost()
		m.CPUPct = ptrF(99)
		five = append(five, Sample{T: 100 + int64(i)*10, Host: m})
	}
	if h := evaluateHealth(five); h.State != HealthOK {
		t.Errorf("five-sample CPU state = %q, want ok (CPU skipped)", h.State)
	}
}

func TestEvaluateHealthThresholds(t *testing.T) {
	cpuSamples := func(cpu float64, base HostMetrics) []Sample {
		var out []Sample
		for i := 0; i < 6; i++ {
			m := base
			m.CPUPct = ptrF(cpu)
			out = append(out, Sample{T: 100 + int64(i)*10, Host: m})
		}
		return out
	}
	base := healthyHost()

	t.Run("cpu warning exact 85", func(t *testing.T) {
		h := evaluateHealth(cpuSamples(85, base))
		if h.State != HealthWarning {
			t.Fatalf("state = %q, want warning", h.State)
		}
		want := "CPU has been busy — 85% over the last minute."
		if len(h.Reasons) != 1 || h.Reasons[0] != want {
			t.Errorf("reasons = %v, want [%q]", h.Reasons, want)
		}
	})
	t.Run("cpu critical 95", func(t *testing.T) {
		h := evaluateHealth(cpuSamples(95, base))
		if h.State != HealthCritical {
			t.Fatalf("state = %q, want critical", h.State)
		}
		if len(h.Reasons) != 1 || !strings.Contains(h.Reasons[0], "95%") {
			t.Errorf("reasons = %v, want 95%% message", h.Reasons)
		}
	})
	t.Run("memory warning 85 percent", func(t *testing.T) {
		m := healthyHost()
		total := int64(16) * giB
		used := int64(float64(total) * 0.85)
		m.MemTotalBytes = ptrI(total)
		m.MemUsedBytes = ptrI(used)
		m.MemAvailableBytes = ptrI(total - used)
		samples := []Sample{{T: 100, Host: m}}
		h := evaluateHealth(samples)
		if h.State != HealthWarning {
			t.Fatalf("state = %q, want warning (reasons %v)", h.State, h.Reasons)
		}
		want := "Memory is 85% used — 2.4 GB free of 16 GB."
		if len(h.Reasons) != 1 || h.Reasons[0] != want {
			t.Errorf("reasons = %v, want [%q]", h.Reasons, want)
		}
	})
	t.Run("memory critical 95 percent", func(t *testing.T) {
		m := healthyHost()
		total := int64(16) * giB
		used := int64(float64(total) * 0.95)
		m.MemTotalBytes = ptrI(total)
		m.MemUsedBytes = ptrI(used)
		h := evaluateHealth([]Sample{{T: 100, Host: m}})
		if h.State != HealthCritical {
			t.Errorf("state = %q, want critical", h.State)
		}
	})
	t.Run("disk warning 14 percent free", func(t *testing.T) {
		m := healthyHost()
		m.DiskTotalBytes = ptrI(100 * giB)
		m.DiskUsedBytes = ptrI(86 * giB)
		m.DiskFreeBytes = ptrI(14 * giB)
		h := evaluateHealth([]Sample{{T: 100, Host: m}})
		if h.State != HealthWarning {
			t.Fatalf("state = %q, want warning", h.State)
		}
		want := "Disk is 86% full — 14 GB free of 100 GB."
		if len(h.Reasons) != 1 || h.Reasons[0] != want {
			t.Errorf("reasons = %v, want [%q]", h.Reasons, want)
		}
	})
	t.Run("disk critical 4 percent free", func(t *testing.T) {
		m := healthyHost()
		m.DiskTotalBytes = ptrI(100 * giB)
		m.DiskUsedBytes = ptrI(96 * giB)
		m.DiskFreeBytes = ptrI(4 * giB)
		h := evaluateHealth([]Sample{{T: 100, Host: m}})
		if h.State != HealthCritical {
			t.Fatalf("state = %q, want critical", h.State)
		}
		if len(h.Reasons) != 1 || !strings.Contains(h.Reasons[0], "Disk is 96% full") {
			t.Errorf("reasons = %v, want disk 96%% full", h.Reasons)
		}
	})
	t.Run("multiple warnings ordered and critical overrides", func(t *testing.T) {
		m := healthyHost()
		total := int64(100) * giB
		m.MemTotalBytes = ptrI(total)
		m.MemUsedBytes = ptrI(85 * giB)
		m.DiskTotalBytes = ptrI(100 * giB)
		m.DiskUsedBytes = ptrI(86 * giB)
		m.DiskFreeBytes = ptrI(14 * giB)
		h := evaluateHealth(cpuSamples(85, m))
		if h.State != HealthWarning {
			t.Fatalf("state = %q, want warning", h.State)
		}
		if len(h.Reasons) != 3 {
			t.Fatalf("reasons = %v, want 3 ordered reasons", h.Reasons)
		}
		if !strings.HasPrefix(h.Reasons[0], "CPU ") || !strings.HasPrefix(h.Reasons[1], "Memory ") || !strings.HasPrefix(h.Reasons[2], "Disk ") {
			t.Errorf("reasons not ordered CPU, memory, disk: %v", h.Reasons)
		}
		// Raise CPU to critical: overall becomes critical, warning reasons remain.
		h2 := evaluateHealth(cpuSamples(95, m))
		if h2.State != HealthCritical {
			t.Errorf("state = %q, want critical overriding warnings", h2.State)
		}
	})
}

func TestEvaluateHealthSkipsMissingFields(t *testing.T) {
	// Latest has no memory or disk fields and only one sample: no check can run.
	m := HostMetrics{Load1: ptrF(0.1)}
	if h := evaluateHealth([]Sample{{T: 100, Host: m}}); h.State != HealthUnknown {
		t.Errorf("no-checkable state = %q, want unknown", h.State)
	}
	// Six samples with CPU but no memory/disk: CPU check alone decides ok.
	var samples []Sample
	for i := 0; i < 6; i++ {
		var hm HostMetrics
		hm.CPUPct = ptrF(10)
		samples = append(samples, Sample{T: 100 + int64(i)*10, Host: hm})
	}
	if h := evaluateHealth(samples); h.State != HealthOK {
		t.Errorf("cpu-only state = %q, want ok", h.State)
	}
	// Disk total zero must not divide by zero; with memory missing and no CPU
	// window, no check is evaluable -> unknown.
	m2 := healthyHost()
	m2.DiskTotalBytes = ptrI(0)
	m2.MemUsedBytes = nil
	if h := evaluateHealth([]Sample{{T: 100, Host: m2}}); h.State != HealthUnknown {
		t.Errorf("zero-total disk state = %q, want unknown (no evaluable check)", h.State)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{1500 * 1024 * 1024, "1.5 GB"},
		{16 * giB, "16 GB"},
		{512 * 1024 * 1024, "512 MB"},
	}
	for _, c := range cases {
		if got := humanBytes(c.in); got != c.want {
			t.Errorf("humanBytes(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestHealthStateConstants(t *testing.T) {
	if HealthOK != "ok" || HealthWarning != "warning" || HealthCritical != "critical" || HealthUnknown != "unknown" {
		t.Errorf("health constants drifted: %q %q %q %q", HealthOK, HealthWarning, HealthCritical, HealthUnknown)
	}
	// Reasons is always a non-nil slice even for ok.
	if got := evaluateHealth(nil); reflect.DeepEqual(got.Reasons, []string(nil)) && got.Reasons == nil {
		t.Error("Reasons is nil")
	}
}
