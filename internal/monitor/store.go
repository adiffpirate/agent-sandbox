package monitor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
)

type history struct {
	path    string
	samples []Sample
	logf    func(string)
}

func loadHistory(path string, logf func(string)) *history {
	h := &history{path: path, logf: logf}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return h
	}
	if err != nil {
		h.logErr("open history: " + err.Error())
		return h
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var s Sample
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			continue // tolerate corrupt/truncated trailing line
		}
		h.samples = append(h.samples, s)
	}
	if err := sc.Err(); err != nil {
		h.logErr("read history: " + err.Error())
	}
	return h
}

func (h *history) logErr(msg string) {
	if h.logf != nil {
		h.logf("monitor: " + msg)
	}
}

func (h *history) appendSample(s Sample) error {
	h.samples = append(h.samples, s)
	dir := filepath.Dir(h.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		h.logErr("append " + h.path + ": " + err.Error())
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		h.logErr("encode sample: " + err.Error())
		return err
	}
	data = append(data, '\n')
	f, err := os.OpenFile(h.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		h.logErr("append " + h.path + ": " + err.Error())
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		h.logErr("append " + h.path + ": " + err.Error())
		return err
	}
	if err := f.Close(); err != nil {
		h.logErr("append " + h.path + ": " + err.Error())
		return err
	}
	return nil
}

func (h *history) compact(now time.Time, retentionDays int, keepIDs map[string]bool) error {
	out := rollupSamples(h.samples, now, retentionDays, keepIDs)
	var buf bytes.Buffer
	for _, s := range out {
		line, err := json.Marshal(s)
		if err != nil {
			h.logErr("encode sample: " + err.Error())
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	dir := filepath.Dir(h.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		h.logErr("compact " + h.path + ": " + err.Error())
		h.samples = out
		return err
	}
	if err := fsutil.WriteFileAtomic(h.path, buf.Bytes(), 0600); err != nil {
		h.logErr("compact " + h.path + ": " + err.Error())
		h.samples = out
		return err
	}
	h.samples = out
	return nil
}

type numAcc struct {
	sum, weight float64
}

func (a *numAcc) add(v, w float64) {
	a.sum += v * w
	a.weight += w
}

func (a *numAcc) f() *float64 {
	if a.weight == 0 {
		return nil
	}
	return ptrF(a.sum / a.weight)
}

func (a *numAcc) i() *int64 {
	if a.weight == 0 {
		return nil
	}
	return ptrI(int64(math.Round(a.sum / a.weight)))
}

type sbAcc struct {
	running        bool
	cpu, mem, disk numAcc
}

// mergeSamples merges samples into one weighted-average sample. Weight is
// Sample.N (default 1). Missing fields are averaged over present weights only
// and stay absent when no sample has them; sandbox Running is OR across the
// bucket.
func mergeSamples(samples []Sample) Sample {
	var cpu, memUsed, memTotal, memAvail, diskUsed, diskTotal, diskFree, load1, load5, load15 numAcc
	var tSum, wSum float64
	sbMap := make(map[string]*sbAcc)
	for _, s := range samples {
		w := float64(s.N)
		if w <= 0 {
			w = 1
		}
		tSum += float64(s.T) * w
		wSum += w
		if p := s.Host.CPUPct; p != nil {
			cpu.add(*p, w)
		}
		if p := s.Host.MemUsedBytes; p != nil {
			memUsed.add(float64(*p), w)
		}
		if p := s.Host.MemTotalBytes; p != nil {
			memTotal.add(float64(*p), w)
		}
		if p := s.Host.MemAvailableBytes; p != nil {
			memAvail.add(float64(*p), w)
		}
		if p := s.Host.DiskUsedBytes; p != nil {
			diskUsed.add(float64(*p), w)
		}
		if p := s.Host.DiskTotalBytes; p != nil {
			diskTotal.add(float64(*p), w)
		}
		if p := s.Host.DiskFreeBytes; p != nil {
			diskFree.add(float64(*p), w)
		}
		if p := s.Host.Load1; p != nil {
			load1.add(*p, w)
		}
		if p := s.Host.Load5; p != nil {
			load5.add(*p, w)
		}
		if p := s.Host.Load15; p != nil {
			load15.add(*p, w)
		}
		for id, m := range s.Sandboxes {
			a := sbMap[id]
			if a == nil {
				a = &sbAcc{}
				sbMap[id] = a
			}
			if m.Running {
				a.running = true
			}
			if p := m.CPUPct; p != nil {
				a.cpu.add(*p, w)
			}
			if p := m.MemBytes; p != nil {
				a.mem.add(float64(*p), w)
			}
			if p := m.DiskBytes; p != nil {
				a.disk.add(float64(*p), w)
			}
		}
	}
	out := Sample{
		Host: HostMetrics{
			CPUPct:            cpu.f(),
			MemUsedBytes:      memUsed.i(),
			MemTotalBytes:     memTotal.i(),
			MemAvailableBytes: memAvail.i(),
			DiskUsedBytes:     diskUsed.i(),
			DiskTotalBytes:    diskTotal.i(),
			DiskFreeBytes:     diskFree.i(),
			Load1:             load1.f(),
			Load5:             load5.f(),
			Load15:            load15.f(),
		},
	}
	if wSum > 0 {
		out.T = int64(math.Round(tSum / wSum))
		n := int(math.Round(wSum))
		if n > 1 {
			out.N = n
		}
	}
	if len(sbMap) > 0 {
		out.Sandboxes = make(map[string]SandboxMetrics, len(sbMap))
		for id, a := range sbMap {
			out.Sandboxes[id] = SandboxMetrics{
				Running:   a.running,
				CPUPct:    a.cpu.f(),
				MemBytes:  a.mem.i(),
				DiskBytes: a.disk.i(),
			}
		}
	}
	return out
}

type bucketKey struct {
	width int64
	start int64
}

func rollupSamples(samples []Sample, now time.Time, retentionDays int, keepIDs map[string]bool) []Sample {
	if retentionDays < MinRetentionDays {
		retentionDays = DefaultRetentionDays
	}
	nowUnix := now.Unix()
	cutoff := nowUnix - int64(retentionDays)*86400
	groups := make(map[bucketKey][]Sample)
	for _, s := range samples {
		if s.T < cutoff {
			continue
		}
		if keepIDs != nil {
			filtered := make(map[string]SandboxMetrics, len(s.Sandboxes))
			for id, m := range s.Sandboxes {
				if keepIDs[id] {
					filtered[id] = m
				}
			}
			s.Sandboxes = filtered
		}
		age := nowUnix - s.T
		var width int64
		switch {
		case age <= 3600:
			width = 10
		case age <= 7*86400:
			width = 60
		case age <= 30*86400:
			width = 900
		default:
			width = 3600
		}
		start := s.T
		if start >= 0 {
			start -= start % width
		} else {
			start -= ((start % width) + width) % width
		}
		key := bucketKey{width: width, start: start}
		groups[key] = append(groups[key], s)
	}
	keys := make([]bucketKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].start != keys[j].start {
			return keys[i].start < keys[j].start
		}
		return keys[i].width < keys[j].width
	})
	out := make([]Sample, 0, len(keys))
	for _, k := range keys {
		m := mergeSamples(groups[k])
		m.T = k.start
		if len(out) > 0 && out[len(out)-1].T == m.T {
			merged := mergeSamples([]Sample{out[len(out)-1], m})
			merged.T = m.T
			out[len(out)-1] = merged
			continue
		}
		out = append(out, m)
	}
	return out
}

func thinSamples(samples []Sample, max int) []Sample {
	if max <= 0 || len(samples) <= max {
		out := make([]Sample, len(samples))
		copy(out, samples)
		return out
	}
	n := len(samples)
	out := make([]Sample, 0, max)
	for i := 0; i < max; i++ {
		start := i * n / max
		end := (i + 1) * n / max
		if end <= start {
			continue
		}
		out = append(out, mergeSamples(samples[start:end]))
	}
	return out
}
