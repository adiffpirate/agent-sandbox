package monitor

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

type hostCounter struct {
	valid       bool
	total, idle uint64
}

type procCounter struct {
	pid   int
	ticks uint64
}

type folderEntry struct {
	at    time.Time
	bytes int64
	ok    bool
}

type sampler struct {
	readFile func(string) ([]byte, error)
	statFS   func(string, *syscall.Statfs_t) error
	running  func(string, string) bool
	hostPrev hostCounter
	procPrev map[string]procCounter
	folder   map[string]folderEntry
}

func newSampler() *sampler {
	return &sampler{
		readFile: os.ReadFile,
		statFS:   syscall.Statfs,
		running:  vm.Running,
		procPrev: make(map[string]procCounter),
		folder:   make(map[string]folderEntry),
	}
}

func parseCPUStat(data []byte) (total, idle uint64, ok bool) {
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return 0, 0, false
		}
		vals := make([]uint64, 0, len(fields)-1)
		for _, raw := range fields[1:] {
			v, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				return 0, 0, false
			}
			vals = append(vals, v)
		}
		for _, v := range vals {
			total += v
		}
		idle = vals[3]
		if len(vals) > 4 {
			idle += vals[4]
		}
		return total, idle, true
	}
	return 0, 0, false
}

func parseMemInfo(data []byte) (total, avail int64, ok bool) {
	var gotTotal, gotAvail bool
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb < 0 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total = kb * 1024
			gotTotal = true
		case "MemAvailable:":
			avail = kb * 1024
			gotAvail = true
		}
	}
	return total, avail, gotTotal && gotAvail
}

func parseLoadAvg(data []byte) (l1, l5, l15 float64, ok bool) {
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return 0, 0, 0, false
	}
	var err error
	if l1, err = strconv.ParseFloat(fields[0], 64); err != nil {
		return 0, 0, 0, false
	}
	if l5, err = strconv.ParseFloat(fields[1], 64); err != nil {
		return 0, 0, 0, false
	}
	if l15, err = strconv.ParseFloat(fields[2], 64); err != nil {
		return 0, 0, 0, false
	}
	return l1, l5, l15, true
}

func parseProcCPUTicks(data []byte) (ticks uint64, ok bool) {
	idx := bytes.LastIndex(data, []byte(")"))
	if idx < 0 {
		return 0, false
	}
	fields := strings.Fields(string(data[idx+1:]))
	// After comm: state(1), ppid..cmajflt(11 fields), then utime and stime.
	if len(fields) < 13 {
		return 0, false
	}
	utime, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return 0, false
	}
	stime, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return 0, false
	}
	return utime + stime, true
}

func parseProcRSS(data []byte) (bytes int64, ok bool) {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "VmRSS:" {
			continue
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb < 0 {
			return 0, false
		}
		return kb * 1024, true
	}
	return 0, false
}

func sessionImageBytes(path string) (int64, bool) {
	if path == "" {
		return 0, true
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, true
	}
	if err != nil {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Blocks * 512, true
}

func folderBytes(root string) (int64, bool) {
	if root == "" {
		return 0, true
	}
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return 0, true
	} else if err != nil {
		return 0, false
	}
	var total int64
	walkErr := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil // symlinks and special files are never followed/counted
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			total += st.Blocks * 512
		}
		return nil
	})
	if walkErr != nil {
		return 0, false
	}
	return total, true
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func (s *sampler) readPID(pidFile string) int {
	data, err := s.readFile(pidFile)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func (s *sampler) folderSize(id, root string, now time.Time) (int64, bool) {
	if entry, ok := s.folder[id]; ok && now.Sub(entry.at) < 60*time.Second {
		return entry.bytes, entry.ok
	}
	b, ok := folderBytes(root)
	s.folder[id] = folderEntry{at: now, bytes: b, ok: ok}
	return b, ok
}

func (s *sampler) sample(now time.Time, stateDir string, sandboxes []SandboxInfo) Sample {
	out := Sample{
		T:         now.Unix(),
		Host:      HostMetrics{},
		Sandboxes: make(map[string]SandboxMetrics, len(sandboxes)),
	}
	var hostDeltaTotal uint64
	hostOK := false

	if data, err := s.readFile("/proc/stat"); err == nil {
		if total, idle, ok := parseCPUStat(data); ok {
			hostOK = true
			if s.hostPrev.valid && total > s.hostPrev.total && idle >= s.hostPrev.idle {
				deltaTotal := total - s.hostPrev.total
				hostDeltaTotal = deltaTotal
				deltaIdle := idle - s.hostPrev.idle
				if deltaIdle > deltaTotal {
					deltaIdle = deltaTotal
				}
				pct := (1 - float64(deltaIdle)/float64(deltaTotal)) * 100
				out.Host.CPUPct = ptrF(clampPct(pct))
			}
			s.hostPrev = hostCounter{valid: true, total: total, idle: idle}
		}
	}

	if data, err := s.readFile("/proc/meminfo"); err == nil {
		if total, avail, ok := parseMemInfo(data); ok {
			used := total - avail
			if used < 0 {
				used = 0
			}
			out.Host.MemTotalBytes = ptrI(total)
			out.Host.MemAvailableBytes = ptrI(avail)
			out.Host.MemUsedBytes = ptrI(used)
		}
	}

	var st syscall.Statfs_t
	if err := s.statFS(stateDir, &st); err == nil && st.Bsize > 0 {
		bsize := int64(st.Bsize)
		total := int64(st.Blocks) * bsize
		used := int64(st.Blocks-st.Bfree) * bsize
		free := int64(st.Bavail) * bsize
		out.Host.DiskTotalBytes = ptrI(total)
		out.Host.DiskUsedBytes = ptrI(used)
		out.Host.DiskFreeBytes = ptrI(free)
	}

	if data, err := s.readFile("/proc/loadavg"); err == nil {
		if l1, l5, l15, ok := parseLoadAvg(data); ok {
			out.Host.Load1 = ptrF(l1)
			out.Host.Load5 = ptrF(l5)
			out.Host.Load15 = ptrF(l15)
		}
	}

	for _, sb := range sandboxes {
		m := SandboxMetrics{}
		if s.running("qemu", sb.QEMUPID) {
			m.Running = true
			pid := s.readPID(sb.QEMUPID)
			if pid > 0 {
				cpuOK := false
				if data, err := s.readFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
					if ticks, ok := parseProcCPUTicks(data); ok {
						cpuOK = true
						if hostOK {
							if prev, exists := s.procPrev[sb.ID]; exists && prev.pid == pid && hostDeltaTotal > 0 && ticks >= prev.ticks {
								pct := float64(ticks-prev.ticks) / float64(hostDeltaTotal) * 100
								m.CPUPct = ptrF(clampPct(pct))
							}
							// Advance the baseline only when the host baseline also
							// advanced; a transient host read failure must leave both
							// spanning the same interval on recovery.
							s.procPrev[sb.ID] = procCounter{pid: pid, ticks: ticks}
						}
					}
				}
				if !cpuOK {
					// A missing/unparseable proc stat resets the baseline so the
					// next tick omits CPU instead of fabricating a double-interval
					// delta.
					delete(s.procPrev, sb.ID)
				}
				if data, err := s.readFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
					if rss, ok := parseProcRSS(data); ok {
						m.MemBytes = ptrI(rss)
					}
				}
			} else {
				delete(s.procPrev, sb.ID)
			}
		} else {
			m.Running = false
			m.CPUPct = ptrF(0)
			m.MemBytes = ptrI(0)
			delete(s.procPrev, sb.ID)
		}
		img, imgOK := sessionImageBytes(sb.SessionImage)
		folder, folderOK := s.folderSize(sb.ID, sb.Folder, now)
		if imgOK && folderOK {
			m.DiskBytes = ptrI(img + folder)
		}
		out.Sandboxes[sb.ID] = m
	}
	return out
}
