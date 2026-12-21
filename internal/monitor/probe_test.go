package monitor

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestParseCPUStat(t *testing.T) {
	data := []byte("cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 50 0 50 350 50 0 0 0 0 0\n")
	total, idle, ok := parseCPUStat(data)
	if !ok {
		t.Fatal("parseCPUStat returned ok=false")
	}
	if total != 1000 || idle != 800 {
		t.Errorf("total=%d idle=%d, want total=1000 idle=800", total, idle)
	}
	if _, _, ok := parseCPUStat([]byte("not a proc stat\n")); ok {
		t.Error("parseCPUStat accepted garbage")
	}
}

func TestParseProcCPUTicksHandlesSpacesAndParens(t *testing.T) {
	// pid 123, comm "qemu system (x)", utime=30 stime=20 (fields 14/15).
	line := "123 (qemu system (x)) S 1 2 3 4 5 6 7 8 0 0 30 20 0 0 0 0 0 0 0\n"
	ticks, ok := parseProcCPUTicks([]byte(line))
	if !ok {
		t.Fatal("parseProcCPUTicks returned ok=false")
	}
	if ticks != 50 {
		t.Errorf("ticks = %d, want 50", ticks)
	}
}

func TestParseMemInfoAndLoadAvg(t *testing.T) {
	mem := []byte("MemTotal:       16777216 kB\nMemAvailable:    8388608 kB\n")
	total, avail, ok := parseMemInfo(mem)
	if !ok {
		t.Fatal("parseMemInfo returned ok=false")
	}
	if total != 16*1024*1024*1024 || avail != 8*1024*1024*1024 {
		t.Errorf("total=%d avail=%d, want 16GiB/8GiB", total, avail)
	}
	if _, _, ok := parseMemInfo([]byte("MemFree: 1 kB\n")); ok {
		t.Error("parseMemInfo accepted file without MemTotal/MemAvailable")
	}

	l1, l5, l15, ok := parseLoadAvg([]byte("0.42 0.31 0.25 1/100 999\n"))
	if !ok {
		t.Fatal("parseLoadAvg returned ok=false")
	}
	if l1 != 0.42 || l5 != 0.31 || l15 != 0.25 {
		t.Errorf("load = %v/%v/%v, want 0.42/0.31/0.25", l1, l5, l15)
	}
	if _, _, _, ok := parseLoadAvg([]byte("x y z")); ok {
		t.Error("parseLoadAvg accepted garbage")
	}
}

func TestParseProcRSS(t *testing.T) {
	status := []byte("Name:\tqemu-system-x86_64\nVmRSS:\t    2048 kB\n")
	rss, ok := parseProcRSS(status)
	if !ok {
		t.Fatal("parseProcRSS returned ok=false")
	}
	if rss != 2048*1024 {
		t.Errorf("rss = %d, want 2097152", rss)
	}
	if _, ok := parseProcRSS([]byte("Name:\tqemu\n")); ok {
		t.Error("parseProcRSS accepted status without VmRSS")
	}
}

func TestSamplerHostAndSandboxCPU(t *testing.T) {
	files := map[string][]byte{
		"/proc/stat":            []byte("cpu  100 0 100 700 100 0 0 0 0 0\n"),
		"/proc/meminfo":         []byte("MemTotal: 16777216 kB\nMemAvailable: 8388608 kB\n"),
		"/proc/loadavg":         []byte("0.42 0.31 0.25 1/100 999\n"),
		"/proc/4242/stat":       []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 30 20 0 0 0 0 0 0 0\n"),
		"/proc/4242/status":     []byte("Name:\tqemu\nVmRSS:\t    2048 kB\n"),
		"/instances/a/qemu.pid": []byte("4242\n"),
	}
	readFile := func(path string) ([]byte, error) {
		if data, ok := files[path]; ok {
			return data, nil
		}
		return nil, errors.New("missing " + path)
	}
	statFS := func(_ string, st *syscall.Statfs_t) error {
		st.Blocks, st.Bfree, st.Bavail, st.Bsize = 1000, 400, 300, 1024
		return nil
	}
	s := newSampler()
	s.readFile = readFile
	s.statFS = statFS
	s.running = func(name, pidFile string) bool { return name == "qemu" && pidFile == "/instances/a/qemu.pid" }

	dir := t.TempDir()
	image := filepath.Join(dir, "vm-session-disk.qcow2")
	if err := os.WriteFile(image, make([]byte, 64*1024), 0600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "project")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	sb := SandboxInfo{ID: "a", Folder: folder, SessionImage: image, QEMUPID: "/instances/a/qemu.pid"}
	t0 := time.Unix(1_700_000_000, 0)

	first := s.sample(t0, dir, []SandboxInfo{sb})
	if first.Host.CPUPct != nil {
		t.Errorf("baseline host CPUPct = %v, want nil", *first.Host.CPUPct)
	}
	if first.Host.MemUsedBytes == nil || *first.Host.MemUsedBytes != 8*1024*1024*1024 {
		t.Errorf("host MemUsedBytes = %v, want 8GiB", first.Host.MemUsedBytes)
	}
	if first.Host.DiskUsedBytes == nil || *first.Host.DiskUsedBytes != 600*1024 {
		t.Errorf("host DiskUsedBytes = %v, want 600*1024", first.Host.DiskUsedBytes)
	}
	if first.Host.DiskFreeBytes == nil || *first.Host.DiskFreeBytes != 300*1024 {
		t.Errorf("host DiskFreeBytes = %v, want 300*1024", first.Host.DiskFreeBytes)
	}
	if first.Host.DiskTotalBytes == nil || *first.Host.DiskTotalBytes != 1000*1024 {
		t.Errorf("host DiskTotalBytes = %v, want 1000*1024", first.Host.DiskTotalBytes)
	}
	if first.Host.Load1 == nil || *first.Host.Load1 != 0.42 {
		t.Errorf("host Load1 = %v, want 0.42", first.Host.Load1)
	}
	a := first.Sandboxes["a"]
	if !a.Running {
		t.Error("running sandbox reported Running=false")
	}
	if a.CPUPct != nil {
		t.Errorf("baseline sandbox CPUPct = %v, want nil", *a.CPUPct)
	}
	if a.MemBytes == nil || *a.MemBytes != 2048*1024 {
		t.Errorf("sandbox MemBytes = %v, want 2097152", a.MemBytes)
	}
	if a.DiskBytes == nil || *a.DiskBytes <= 0 {
		t.Errorf("sandbox DiskBytes = %v, want > 0", a.DiskBytes)
	}

	// Host delta total=400 idle=300 -> busy 100/400 = 25%. Proc delta 20 -> 20/400*100 = 5%.
	files["/proc/stat"] = []byte("cpu  150 0 150 1100 0 0 0 0 0 0\n")
	files["/proc/4242/stat"] = []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 45 25 0 0 0 0 0 0 0\n")
	second := s.sample(t0.Add(10*time.Second), dir, []SandboxInfo{sb})
	if second.T != t0.Add(10*time.Second).Unix() {
		t.Errorf("second.T = %d, want %d", second.T, t0.Add(10*time.Second).Unix())
	}
	if second.Host.CPUPct == nil || math.Abs(*second.Host.CPUPct-25) > 0.01 {
		t.Errorf("host CPUPct = %v, want 25", second.Host.CPUPct)
	}
	a2 := second.Sandboxes["a"]
	if a2.CPUPct == nil || math.Abs(*a2.CPUPct-5) > 0.01 {
		t.Errorf("sandbox CPUPct = %v, want 5", a2.CPUPct)
	}

	// PID change resets the baseline: the first sample for the new pid omits CPU.
	files["/instances/a/qemu.pid"] = []byte("5151\n")
	files["/proc/5151/stat"] = []byte("5151 (qemu) S 1 2 3 4 5 6 7 8 0 0 50 50 0 0 0 0 0 0 0\n")
	files["/proc/5151/status"] = []byte("Name:\tqemu\nVmRSS:\t    4096 kB\n")
	files["/proc/stat"] = []byte("cpu  190 0 190 1420 0 0 0 0 0 0\n")
	third := s.sample(t0.Add(20*time.Second), dir, []SandboxInfo{sb})
	a3 := third.Sandboxes["a"]
	if a3.Running != true || a3.CPUPct != nil {
		t.Errorf("after pid change: running=%v cpu=%v, want true/nil", a3.Running, a3.CPUPct)
	}
	if a3.MemBytes == nil || *a3.MemBytes != 4096*1024 {
		t.Errorf("new pid MemBytes = %v, want 4194304", a3.MemBytes)
	}
	files["/proc/5151/stat"] = []byte("5151 (qemu) S 1 2 3 4 5 6 7 8 0 0 55 55 0 0 0 0 0 0 0\n")
	files["/proc/stat"] = []byte("cpu  230 0 230 1740 0 0 0 0 0 0\n")
	fourth := s.sample(t0.Add(30*time.Second), dir, []SandboxInfo{sb})
	a4 := fourth.Sandboxes["a"]
	if a4.CPUPct == nil || math.Abs(*a4.CPUPct-2.5) > 0.01 {
		t.Errorf("new pid CPUPct = %v, want 2.5", a4.CPUPct)
	}
}

func TestSamplerProcStatFailureResetsSandboxBaseline(t *testing.T) {
	files := map[string][]byte{
		"/proc/stat":            []byte("cpu  100 0 100 700 100 0 0 0 0 0\n"),
		"/proc/4242/stat":       []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 30 20 0 0 0 0 0 0 0\n"),
		"/instances/a/qemu.pid": []byte("4242\n"),
	}
	readFile := func(path string) ([]byte, error) {
		if data, ok := files[path]; ok {
			return data, nil
		}
		return nil, errors.New("missing " + path)
	}
	s := newSampler()
	s.readFile = readFile
	s.statFS = func(_ string, st *syscall.Statfs_t) error { return nil }
	s.running = func(string, string) bool { return true }
	dir := t.TempDir()
	sb := SandboxInfo{ID: "a", Folder: dir, SessionImage: "", QEMUPID: "/instances/a/qemu.pid"}
	t0 := time.Unix(1_700_000_000, 0)

	_ = s.sample(t0, dir, []SandboxInfo{sb}) // baseline
	files["/proc/stat"] = []byte("cpu  150 0 150 1100 0 0 0 0 0 0\n")
	files["/proc/4242/stat"] = []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 45 25 0 0 0 0 0 0 0\n")
	good := s.sample(t0.Add(10*time.Second), dir, []SandboxInfo{sb})
	if good.Sandboxes["a"].CPUPct == nil {
		t.Fatal("good tick CPUPct = nil, want computed")
	}

	// Stat read fails for one tick: CPU must be omitted and the baseline reset.
	delete(files, "/proc/4242/stat")
	files["/proc/stat"] = []byte("cpu  200 0 200 1500 0 0 0 0 0 0\n")
	fail := s.sample(t0.Add(20*time.Second), dir, []SandboxInfo{sb})
	if fail.Sandboxes["a"].CPUPct != nil {
		t.Errorf("failed proc stat tick CPUPct = %v, want nil", *fail.Sandboxes["a"].CPUPct)
	}
	// Next successful read establishes a fresh baseline: CPU still omitted.
	files["/proc/4242/stat"] = []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 70 30 0 0 0 0 0 0 0\n")
	files["/proc/stat"] = []byte("cpu  250 0 250 1900 0 0 0 0 0 0\n")
	recover := s.sample(t0.Add(30*time.Second), dir, []SandboxInfo{sb})
	if recover.Sandboxes["a"].CPUPct != nil {
		t.Errorf("recovery tick CPUPct = %v, want nil while establishing new baseline", *recover.Sandboxes["a"].CPUPct)
	}
	// Following tick computes an honest delta (20 proc ticks / 400 host ticks = 5%).
	files["/proc/4242/stat"] = []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 80 40 0 0 0 0 0 0 0\n")
	files["/proc/stat"] = []byte("cpu  300 0 300 2200 0 0 0 0 0 0\n")
	next := s.sample(t0.Add(40*time.Second), dir, []SandboxInfo{sb})
	if next.Sandboxes["a"].CPUPct == nil || math.Abs(*next.Sandboxes["a"].CPUPct-5) > 0.01 {
		t.Errorf("next tick CPUPct = %v, want 5", next.Sandboxes["a"].CPUPct)
	}
}

func TestSamplerHostStatFailureDoesNotSkewSandboxCPU(t *testing.T) {
	files := map[string][]byte{
		"/proc/stat":            []byte("cpu  100 0 100 700 100 0 0 0 0 0\n"),
		"/proc/4242/stat":       []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 30 20 0 0 0 0 0 0 0\n"),
		"/instances/a/qemu.pid": []byte("4242\n"),
	}
	readFile := func(path string) ([]byte, error) {
		if data, ok := files[path]; ok {
			return data, nil
		}
		return nil, errors.New("missing " + path)
	}
	s := newSampler()
	s.readFile = readFile
	s.statFS = func(_ string, st *syscall.Statfs_t) error { return nil }
	s.running = func(string, string) bool { return true }
	dir := t.TempDir()
	sb := SandboxInfo{ID: "a", Folder: dir, SessionImage: "", QEMUPID: "/instances/a/qemu.pid"}
	t0 := time.Unix(1_700_000_000, 0)

	_ = s.sample(t0, dir, []SandboxInfo{sb}) // baseline
	files["/proc/stat"] = []byte("cpu  150 0 150 1100 0 0 0 0 0 0\n")
	files["/proc/4242/stat"] = []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 45 25 0 0 0 0 0 0 0\n")
	good := s.sample(t0.Add(10*time.Second), dir, []SandboxInfo{sb})
	if good.Sandboxes["a"].CPUPct == nil || math.Abs(*good.Sandboxes["a"].CPUPct-5) > 0.01 {
		t.Fatalf("good tick CPUPct = %v, want 5", good.Sandboxes["a"].CPUPct)
	}
	// Host stat read fails on tick 2 while the sandbox's proc ticks advance.
	delete(files, "/proc/stat")
	files["/proc/4242/stat"] = []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 55 35 0 0 0 0 0 0 0\n")
	skip := s.sample(t0.Add(20*time.Second), dir, []SandboxInfo{sb})
	if skip.Sandboxes["a"].CPUPct != nil {
		t.Errorf("host-failure tick CPUPct = %v, want nil", *skip.Sandboxes["a"].CPUPct)
	}
	// Host returns on tick 3: host delta covers 2 intervals (800 ticks), proc
	// delta must also cover 2 intervals (40 ticks) -> 5%, not 2.5%.
	files["/proc/stat"] = []byte("cpu  230 0 230 1740 0 0 0 0 0 0\n")
	files["/proc/4242/stat"] = []byte("4242 (qemu) S 1 2 3 4 5 6 7 8 0 0 75 35 0 0 0 0 0 0 0\n")
	back := s.sample(t0.Add(30*time.Second), dir, []SandboxInfo{sb})
	if back.Sandboxes["a"].CPUPct == nil || math.Abs(*back.Sandboxes["a"].CPUPct-5) > 0.01 {
		t.Errorf("after host failure CPUPct = %v, want 5 (no skew)", back.Sandboxes["a"].CPUPct)
	}
}

func TestSamplerStoppedSandboxRecordsZerosAndDisk(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "vm-session-disk.qcow2")
	if err := os.WriteFile(image, make([]byte, 4096), 0600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "project")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	s := newSampler()
	s.readFile = func(path string) ([]byte, error) {
		if path == "/proc/meminfo" {
			return nil, errors.New("meminfo unavailable")
		}
		if path == "/proc/stat" {
			return []byte("cpu  1 0 1 8 0 0 0 0 0 0\n"), nil
		}
		return nil, errors.New("missing " + path)
	}
	s.statFS = func(_ string, st *syscall.Statfs_t) error {
		st.Blocks, st.Bfree, st.Bavail, st.Bsize = 100, 50, 50, 1024
		return nil
	}
	s.running = func(string, string) bool { return false }
	sb := SandboxInfo{ID: "a", Folder: folder, SessionImage: image, QEMUPID: "/unused.pid"}
	sample := s.sample(time.Unix(1_700_000_000, 0), dir, []SandboxInfo{sb})
	if sample.Host.MemUsedBytes != nil || sample.Host.MemTotalBytes != nil {
		t.Errorf("host memory fields = %v/%v, want nil after meminfo error", sample.Host.MemTotalBytes, sample.Host.MemUsedBytes)
	}
	if sample.Host.DiskUsedBytes == nil {
		t.Error("host disk omitted despite working statfs")
	}
	a := sample.Sandboxes["a"]
	if a.Running {
		t.Error("stopped sandbox reported Running=true")
	}
	if a.CPUPct == nil || *a.CPUPct != 0 {
		t.Errorf("stopped sandbox CPUPct = %v, want recorded zero pointer", a.CPUPct)
	}
	if a.MemBytes == nil || *a.MemBytes != 0 {
		t.Errorf("stopped sandbox MemBytes = %v, want recorded zero pointer", a.MemBytes)
	}
	if a.DiskBytes == nil || *a.DiskBytes < 4096 {
		t.Errorf("stopped sandbox DiskBytes = %v, want >= 4096", a.DiskBytes)
	}
}

func TestSamplerFolderWalkThrottleAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "project")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "small.txt"), make([]byte, 4096), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "outside.bin")
	if err := os.WriteFile(outside, make([]byte, 4*1024*1024), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "link.bin")); err != nil {
		t.Fatal(err)
	}
	s := newSampler()
	s.readFile = func(string) ([]byte, error) { return nil, errors.New("no proc in this test") }
	s.statFS = func(_ string, st *syscall.Statfs_t) error {
		st.Blocks, st.Bfree, st.Bavail, st.Bsize = 100, 50, 50, 1024
		return nil
	}
	s.running = func(string, string) bool { return false }
	sb := SandboxInfo{
		ID:           "a",
		Folder:       folder,
		SessionImage: filepath.Join(dir, "missing.qcow2"), // not-exist -> contributes 0
		QEMUPID:      "/unused.pid",
	}
	t0 := time.Unix(1_700_000_000, 0)
	first := s.sample(t0, dir, []SandboxInfo{sb})
	d1 := first.Sandboxes["a"].DiskBytes
	if d1 == nil || *d1 <= 0 {
		t.Fatalf("first DiskBytes = %v, want > 0 from folder", d1)
	}
	if *d1 >= 2*1024*1024 {
		t.Errorf("first DiskBytes = %d — symlinked outside file appears counted", *d1)
	}
	// Add a 1 MiB file inside; within the 60s throttle the cached folder size holds.
	if err := os.WriteFile(filepath.Join(folder, "big.bin"), make([]byte, 1024*1024), 0600); err != nil {
		t.Fatal(err)
	}
	second := s.sample(t0.Add(10*time.Second), dir, []SandboxInfo{sb})
	if second.Sandboxes["a"].DiskBytes == nil || *second.Sandboxes["a"].DiskBytes != *d1 {
		t.Errorf("within throttle DiskBytes = %v, want unchanged %d", second.Sandboxes["a"].DiskBytes, *d1)
	}
	third := s.sample(t0.Add(61*time.Second), dir, []SandboxInfo{sb})
	if third.Sandboxes["a"].DiskBytes == nil || *third.Sandboxes["a"].DiskBytes <= *d1 {
		t.Errorf("after throttle DiskBytes = %v, want > %d", third.Sandboxes["a"].DiskBytes, *d1)
	}
}
