package monitor

import (
	"fmt"
	"math"
	"strconv"
)

const (
	HealthOK       = "ok"
	HealthWarning  = "warning"
	HealthCritical = "critical"
	HealthUnknown  = "unknown"

	cpuWarnPct      = 85
	cpuCritPct      = 95
	memWarnPct      = 85
	memCritPct      = 95
	diskWarnFreePct = 15
	diskCritFreePct = 5
	giB             = int64(1024 * 1024 * 1024)
)

func evaluateHealth(samples []Sample) Health {
	h := Health{State: HealthUnknown, Reasons: []string{}}
	if len(samples) == 0 {
		return h
	}
	latest := samples[len(samples)-1]
	state := HealthOK
	evaluated := false
	worse := func(next string) {
		rank := map[string]int{HealthOK: 0, HealthWarning: 1, HealthCritical: 2}
		if rank[next] > rank[state] {
			state = next
		}
	}

	// CPU: average over the last 60s, only once six samples cover that window.
	windowCount := 0
	var cpuSum float64
	cpuN := 0
	for i := len(samples) - 1; i >= 0; i-- {
		if samples[i].T < latest.T-60 {
			break
		}
		windowCount++
		if p := samples[i].Host.CPUPct; p != nil {
			cpuSum += *p
			cpuN++
		}
	}
	if windowCount >= 6 && cpuN > 0 {
		evaluated = true
		avg := cpuSum / float64(cpuN)
		if avg >= cpuCritPct {
			worse(HealthCritical)
			h.Reasons = append(h.Reasons, fmt.Sprintf("CPU has been busy — %d%% over the last minute.", int(math.Round(avg))))
		} else if avg >= cpuWarnPct {
			worse(HealthWarning)
			h.Reasons = append(h.Reasons, fmt.Sprintf("CPU has been busy — %d%% over the last minute.", int(math.Round(avg))))
		}
	}

	// Memory from the latest sample.
	if latest.Host.MemTotalBytes != nil && latest.Host.MemUsedBytes != nil && *latest.Host.MemTotalBytes > 0 {
		evaluated = true
		total := *latest.Host.MemTotalBytes
		used := *latest.Host.MemUsedBytes
		free := total - used
		if free < 0 {
			free = 0
		}
		pct := math.Round(float64(used) / float64(total) * 100)
		if pct >= memCritPct {
			worse(HealthCritical)
			h.Reasons = append(h.Reasons, fmt.Sprintf("Memory is %d%% used — %s free of %s.", int(pct), humanBytes(free), humanBytes(total)))
		} else if pct >= memWarnPct {
			worse(HealthWarning)
			h.Reasons = append(h.Reasons, fmt.Sprintf("Memory is %d%% used — %s free of %s.", int(pct), humanBytes(free), humanBytes(total)))
		}
	}

	// Disk from the latest sample.
	if latest.Host.DiskTotalBytes != nil && latest.Host.DiskFreeBytes != nil && *latest.Host.DiskTotalBytes > 0 {
		evaluated = true
		total := *latest.Host.DiskTotalBytes
		free := *latest.Host.DiskFreeBytes
		if free < 0 {
			free = 0
		}
		freePct := float64(free) / float64(total) * 100
		usedPct := 100 - freePct
		if freePct < float64(diskCritFreePct) {
			worse(HealthCritical)
			h.Reasons = append(h.Reasons, fmt.Sprintf("Disk is %d%% full — %s free of %s.", int(math.Round(usedPct)), humanBytes(free), humanBytes(total)))
		} else if freePct < float64(diskWarnFreePct) {
			worse(HealthWarning)
			h.Reasons = append(h.Reasons, fmt.Sprintf("Disk is %d%% full — %s free of %s.", int(math.Round(usedPct)), humanBytes(free), humanBytes(total)))
		}
	}

	if !evaluated {
		return h
	}
	h.State = state
	return h
}

func humanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	if n >= giB {
		gb := float64(n) / float64(giB)
		if gb >= 10 {
			return strconv.FormatInt(int64(math.Round(gb)), 10) + " GB"
		}
		return fmt.Sprintf("%.1f GB", gb)
	}
	return strconv.FormatInt(int64(math.Round(float64(n)/(1024*1024))), 10) + " MB"
}
