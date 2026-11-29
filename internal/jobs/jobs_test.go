package jobs

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func waitJob(t *testing.T, m *Manager, id string) Snapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		j, ok := m.Get(id)
		if !ok {
			t.Fatalf("job %s vanished", id)
		}
		s := j.Snapshot()
		if s.Status != StatusRunning {
			return s
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return Snapshot{}
}

// TestManagerLocksEmptySandboxID pins the global lock used by server-wide
// jobs: sandboxID "" is a real lock key, not a "no lock" sentinel.
func TestManagerLocksEmptySandboxID(t *testing.T) {
	m := NewManager()
	started := make(chan struct{})
	release := make(chan struct{})
	first, err := m.Start("build", "", func(*Job) error {
		close(started)
		<-release
		return nil
	})
	if err != nil {
		t.Fatalf("Start build: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("build job did not start")
	}
	if _, err := m.Start("build", "", func(*Job) error { return nil }); !errors.Is(err, ErrJobRunning) {
		t.Fatalf("second build: err = %v, want ErrJobRunning", err)
	}
	close(release)
	if s := waitJob(t, m, first.ID); s.Status != StatusDone {
		t.Fatalf("build status = %s, want done", s.Status)
	}
	again, err := m.Start("build", "", func(*Job) error { return nil })
	if err != nil || waitJob(t, m, again.ID).Status != StatusDone {
		t.Fatalf("build after first finished: job=%v err=%v", again, err)
	}
	if n := m.Len(); n != 0 {
		t.Errorf("running jobs = %d, want 0", n)
	}
}

// TestManagerRefusesSameSandbox is Review Focus #3: a second mutation of the
// same sandbox must never be queued while the first job is still running.
func TestManagerRefusesSameSandbox(t *testing.T) {
	m := NewManager()
	started := make(chan struct{})
	release := make(chan struct{})
	first, err := m.Start("start", "s1", func(j *Job) error {
		close(started)
		<-release
		return nil
	})
	if err != nil {
		t.Fatalf("Start first: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first job did not start")
	}

	if _, err := m.Start("reset", "s1", func(*Job) error { return nil }); !errors.Is(err, ErrJobRunning) {
		t.Fatalf("second Start on s1: err = %v, want ErrJobRunning", err)
	}
	// Different sandboxes are independent.
	other, err := m.Start("start", "s2", func(*Job) error { return nil })
	if err != nil {
		t.Fatalf("Start on another sandbox: %v", err)
	}
	if s := waitJob(t, m, other.ID); s.Status != StatusDone {
		t.Fatalf("other job status = %s, want done", s.Status)
	}

	close(release)
	if s := waitJob(t, m, first.ID); s.Status != StatusDone {
		t.Fatalf("first job status = %s, want done", s.Status)
	}
	// The lock is released when the job finishes, even on error.
	again, err := m.Start("start", "s1", func(*Job) error { return nil })
	if err != nil {
		t.Fatalf("Start after first finished: %v", err)
	}
	if s := waitJob(t, m, again.ID); s.Status != StatusDone {
		t.Fatalf("third job status = %s, want done", s.Status)
	}
	if n := m.Len(); n != 0 {
		t.Errorf("running jobs = %d, want 0", n)
	}
}

// TestSSEEmitsSteps checks the stable snapshot shape subscribers receive.
func TestSSEEmitsSteps(t *testing.T) {
	m := NewManager()
	j, err := m.Start("create", "s1", func(j *Job) error {
		j.AppendStep("Preparing")
		j.Log("creating overlay")
		j.Progress(50)
		j.AppendStep("Installing")
		j.Log("agent ready")
		j.Progress(100)
		return nil
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ch, cancel := m.Subscribe(j.ID)
	defer cancel()

	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-ch:
			var snap Snapshot
			if err := json.Unmarshal([]byte(raw), &snap); err != nil {
				t.Fatalf("subscriber data is not JSON: %v; %q", err, raw)
			}
			for _, needle := range []string{`"id"`, `"kind"`, `"sandboxId"`, `"status"`, `"steps"`, `"step"`, `"percent"`, `"logs"`} {
				if !strings.Contains(raw, needle) {
					t.Errorf("snapshot %q missing %s", raw, needle)
				}
			}
			if snap.Status != StatusDone {
				continue
			}
			if snap.Percent != 100 || snap.Step != 2 {
				t.Errorf("final progress = %d/%d, want 100/2", snap.Percent, snap.Step)
			}
			if len(snap.Steps) != 2 || snap.Steps[0] != "Preparing" || snap.Steps[1] != "Installing" {
				t.Errorf("steps = %#v", snap.Steps)
			}
			if len(snap.Logs) != 2 {
				t.Errorf("logs = %#v, want two lines", snap.Logs)
			}
			return
		case <-deadline:
			t.Fatal("subscriber never saw a finished snapshot")
		}
	}
}

// A slow subscriber must never block the manager; it gets the latest snapshot.
func TestSubscribeSlowConsumerGetsLatest(t *testing.T) {
	m := NewManager()
	release := make(chan struct{})
	j, err := m.Start("start", "s1", func(*Job) error { <-release; return nil })
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ch, cancel := m.Subscribe(j.ID)
	defer cancel()
	capacity := cap(ch)
	if capacity < 16 {
		t.Fatalf("subscribe buffer = %d, want >= 16", capacity)
	}
	for i := 0; i < capacity+10; i++ {
		j.Progress(i % 101)
	}
	if len(ch) != capacity {
		t.Fatalf("channel holds %d messages, want %d (manager must not block)", len(ch), capacity)
	}
	var last Snapshot
	for len(ch) > 0 {
		_ = json.Unmarshal([]byte(<-ch), &last)
	}
	if last.Percent != (capacity+9)%101 {
		t.Errorf("latest buffered snapshot percent = %d, want %d", last.Percent, (capacity+9)%101)
	}
	close(release)
	if s := waitJob(t, m, j.ID); s.Status != StatusDone {
		t.Fatalf("status = %s, want done", s.Status)
	}
}

// TestManagerGlobalBarrier pins the manager-wide barrier: a running global job
// (the golden rebuild) blocks every other Start, and a running sandbox job
// blocks a global Start. Per-sandbox keys alone cannot provide that guarantee.
func TestManagerGlobalBarrier(t *testing.T) {
	m := NewManager()
	started := make(chan struct{})
	release := make(chan struct{})
	global, err := m.Start("build", "", func(*Job) error {
		close(started)
		<-release
		return nil
	})
	if err != nil {
		t.Fatalf("Start global: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("global job did not start")
	}

	// (a) while a global job runs, no sandbox job and no second global job
	// may start, regardless of their lock key.
	for _, tc := range []struct{ kind, id string }{
		{"start", "s1"}, {"create", "s2"}, {"build", ""},
	} {
		if _, err := m.Start(tc.kind, tc.id, func(*Job) error { return nil }); !errors.Is(err, ErrJobRunning) {
			t.Errorf("Start(%q, %q) during global job: err = %v, want ErrJobRunning", tc.kind, tc.id, err)
		}
	}
	close(release)
	if s := waitJob(t, m, global.ID); s.Status != StatusDone {
		t.Fatalf("global job status = %s, want done", s.Status)
	}

	// (b) while a sandbox job runs, a global Start is refused too.
	block := make(chan struct{})
	sandboxJob, err := m.Start("start", "s1", func(*Job) error { <-block; return nil })
	if err != nil {
		t.Fatalf("Start sandbox: %v", err)
	}
	if _, err := m.Start("build", "", func(*Job) error { return nil }); !errors.Is(err, ErrJobRunning) {
		t.Errorf("global Start during sandbox job: err = %v, want ErrJobRunning", err)
	}
	// Sandbox jobs on different keys remain independent of each other.
	other, err := m.Start("start", "s2", func(*Job) error { return nil })
	if err != nil {
		t.Fatalf("Start on another sandbox: %v", err)
	}
	if s := waitJob(t, m, other.ID); s.Status != StatusDone {
		t.Fatalf("other job status = %s, want done", s.Status)
	}
	close(block)
	if s := waitJob(t, m, sandboxJob.ID); s.Status != StatusDone {
		t.Fatalf("sandbox job status = %s, want done", s.Status)
	}
	if n := m.Len(); n != 0 {
		t.Errorf("running jobs = %d, want 0", n)
	}
}

func TestJobRedactsSecrets(t *testing.T) {
	secret := strings.Repeat("a1b2c3d4", 6) // 48 lowercase hex
	m := NewManager()
	j, err := m.Start("rotate-password", "s1", func(j *Job) error {
		j.Log("OPENCODE_PASSWORD=" + secret)
		return errors.New("failed with " + secret)
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	s := waitJob(t, m, j.ID)
	if s.Status != StatusError {
		t.Fatalf("status = %s, want error", s.Status)
	}
	joined := strings.Join(s.Logs, "\n") + s.Error
	if strings.Contains(joined, secret) {
		t.Errorf("job leaked secret: %q", joined)
	}
	if !strings.Contains(joined, "[REDACTED]") {
		t.Errorf("job did not redact secret: %q", joined)
	}
}

// TestManagerActiveSnapshots pins the list GET /api/state renders: only
// running jobs, sorted by id, and it empties as jobs finish.
func TestManagerActiveSnapshots(t *testing.T) {
	m := NewManager()
	if got := m.Active(); len(got) != 0 {
		t.Fatalf("Active on an idle manager = %v, want empty", got)
	}
	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	// Ids are "job-<seq>-<suffix>", so B (started first) holds the smaller
	// id; Active must sort by id rather than leak map iteration order.
	jb, err := m.Start("stop", "sb-b", func(*Job) error { <-releaseB; return nil })
	if err != nil {
		t.Fatalf("Start stop: %v", err)
	}
	ja, err := m.Start("start", "sb-a", func(*Job) error { <-releaseA; return nil })
	if err != nil {
		t.Fatalf("Start start: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(m.Active()) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("Active never reached 2 entries: %v", m.Active())
		}
		time.Sleep(2 * time.Millisecond)
	}
	got := m.Active()
	if len(got) != 2 {
		t.Fatalf("Active = %v, want 2 entries", got)
	}
	if got[0].ID != jb.ID || got[1].ID != ja.ID {
		t.Errorf("Active order = %v, %v, want %v, %v (sorted by id)", got[0].ID, got[1].ID, jb.ID, ja.ID)
	}
	if got[0].Kind != "stop" || got[0].SandboxID != "sb-b" || got[0].Status != StatusRunning {
		t.Errorf("Active[0] = %+v, want stop/sb-b/running", got[0])
	}

	close(releaseA)
	waitJob(t, m, ja.ID)
	deadline = time.Now().Add(2 * time.Second)
	for len(m.Active()) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("Active never dropped to 1: %v", m.Active())
		}
		time.Sleep(2 * time.Millisecond)
	}
	got = m.Active()
	if got[0].ID != jb.ID {
		t.Errorf("Active after A finished = %v, want only %v", got[0].ID, jb.ID)
	}
	close(releaseB)
	waitJob(t, m, jb.ID)
	if got := m.Active(); len(got) != 0 {
		t.Errorf("Active after all finished = %v, want empty", got)
	}
}
