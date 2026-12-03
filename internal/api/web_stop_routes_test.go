package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// fakeWebManager is the docker-free stand-in for the daemon-wide
// webservices.Manager threaded through Deps (ruling R8: the daemon
// constructs exactly one; unit tests never exec docker).
type fakeWebManager struct {
	ensures, stops int
	ensureErr      error
	stopErr        error
}

func (f *fakeWebManager) Ensure(context.Context) error { f.ensures++; return f.ensureErr }

func (f *fakeWebManager) Stop(context.Context) error {
	f.stops++
	return f.stopErr
}

func (f *fakeWebManager) Ports() webservices.Ports {
	return webservices.Ports{Searxng: 8888, Tor: 9050, Reader: 8081}
}

func createWebBox(t *testing.T, svc *sandboxService, name string, webOn bool) *sandbox.Sandbox {
	t.Helper()
	settings := sandbox.Settings{Agent: "opencode", Memory: "4G", NetworkMode: "all"}
	if webOn {
		settings.Addons = map[string]sandbox.Addon{"web": {Enabled: true, Provider: "tavily"}}
	}
	sb, err := svc.reg.Create(name, "", settings)
	if err != nil {
		t.Fatal(err)
	}
	return sb
}

// startViaRoute queues a start job and returns its finished snapshot.
func startViaRoute(t *testing.T, svc *sandboxService, h http.Handler, sb *sandbox.Sandbox) jobs.Snapshot {
	t.Helper()
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/start", nil)
	if code != http.StatusOK {
		t.Fatalf("start = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	return waitRouteJob(t, svc, resp.Job.ID)
}

// stopViaRoute runs the stop job and fails on a job error.
func stopViaRoute(t *testing.T, svc *sandboxService, h http.Handler, sb *sandbox.Sandbox) jobs.Snapshot {
	t.Helper()
	code, body := doRequest(t, h, http.MethodPost, "/api/sandboxes/"+sb.ID+"/stop", nil)
	if code != http.StatusOK {
		t.Fatalf("stop = %d %s", code, body)
	}
	var resp struct {
		Job jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	snap := waitRouteJob(t, svc, resp.Job.ID)
	if snap.Status != jobs.StatusDone {
		t.Fatalf("stop job = %#v", snap)
	}
	return snap
}

// TestStopWebServicesLastWebBox pins the container stop policy through the
// stop route's hook: stopping the last RUNNING web-enabled sandbox reaps the
// host web containers (best-effort); a second running web box holds them up.
func TestStopWebServicesLastWebBox(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	web := &fakeWebManager{}
	svc.web = web
	// Mirror the real Stop: the qemu pidfile is gone once the stop lands, so
	// the last-web-box check sees an honest running set.
	svc.stop = func(_ *sandbox.Sandbox, p sandbox.Paths, _ func(string)) error {
		ops.stops++
		delete(ops.runningDirs, p.Dir)
		return nil
	}

	first := createWebBox(t, svc, "Web One", true)
	second := createWebBox(t, svc, "Web Two", true)
	ops.runningDirs[sandbox.PathsFor(dir, first.ID).Dir] = true
	ops.runningDirs[sandbox.PathsFor(dir, second.ID).Dir] = true

	// Stopping one of two running web boxes: the other still needs the pipe.
	stopViaRoute(t, svc, h, first)
	if web.stops != 0 {
		t.Errorf("web containers stopped %d times while Web Two was running", web.stops)
	}

	// Web Two is the last web box; its stop reaps the containers.
	ops.runningDirs[sandbox.PathsFor(dir, second.ID).Dir] = true
	snap := stopViaRoute(t, svc, h, second)
	if web.stops != 1 {
		t.Errorf("web container stops = %d, want 1 after the last web box stopped", web.stops)
	}
	if !strings.Contains(strings.Join(snap.Logs, "\n"), "Stopping web services...") {
		t.Errorf("the reap was not logged on the job: %q", snap.Logs)
	}

	// A failed Manager.Stop is best-effort: the stop job still lands and the
	// failure is only logged.
	third := createWebBox(t, svc, "Web Three", true)
	ops.runningDirs[sandbox.PathsFor(dir, third.ID).Dir] = true
	web.stopErr = errors.New("stop asb-searxng: docker daemon vanished")
	snap = stopViaRoute(t, svc, h, third)
	if web.stops != 2 {
		t.Errorf("web container stops = %d, want 2 (best effort)", web.stops)
	}
	if !strings.Contains(strings.Join(snap.Logs, "\n"), "docker daemon vanished") {
		t.Errorf("the failed reap was not logged on the job: %q", snap.Logs)
	}
}

// TestStopWebReapSkippedWhileWebBootInFlight pins the reap-vs-boot race
// guard: a web-enabled boot that has Ensured but not yet produced a qemu
// pidfile looks like "no running web box" to the stop-triggered probe. The
// orchestrator's in-flight web-boot counter must make stopWebIfIdle SKIP the
// reap and log the honest skip line; once the counter is back to zero, the
// next stop's reap proceeds.
func TestStopWebReapSkippedWhileWebBootInFlight(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	web := &fakeWebManager{}
	svc.web = web
	inFlight := false
	svc.webBootInFlight = func() bool { return inFlight }
	svc.stop = func(_ *sandbox.Sandbox, p sandbox.Paths, _ func(string)) error {
		ops.stops++
		delete(ops.runningDirs, p.Dir)
		return nil
	}

	box := createWebBox(t, svc, "Racing Box", true)
	ops.runningDirs[sandbox.PathsFor(dir, box.ID).Dir] = true

	// Mid-race: the boot's Ensure already landed, the pidfile has not.
	inFlight = true
	snap := stopViaRoute(t, svc, h, box)
	if web.stops != 0 {
		t.Fatalf("reap ran %d times while a web boot was in flight", web.stops)
	}
	if !strings.Contains(strings.Join(snap.Logs, "\n"), "web reap skipped — web boot in flight") {
		t.Errorf("skip line missing from the job log: %q", snap.Logs)
	}

	// Counter back to zero (the boot failed or finished): the next stop's
	// reap proceeds normally.
	next := createWebBox(t, svc, "Next Box", true)
	ops.runningDirs[sandbox.PathsFor(dir, next.ID).Dir] = true
	inFlight = false
	snap = stopViaRoute(t, svc, h, next)
	if web.stops != 1 {
		t.Errorf("web container stops = %d, want 1 once no web boot is in flight", web.stops)
	}
	if !strings.Contains(strings.Join(snap.Logs, "\n"), "Stopping web services...") {
		t.Errorf("the deferred reap was not logged: %q", snap.Logs)
	}
}

// TestStartMemoryWebReserve: the boot memory budget pays for the web pipe's
// containers (512+256+384=1152 MB) when the starting sandbox OR any RUNNING
// sandbox has the web add-on on — and only then.
func TestStartMemoryWebReserve(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	webBox := createWebBox(t, svc, "Web Box", true)
	plainBox := createWebBox(t, svc, "Plain Box", false)

	// Starting web-on 4G box alone: 4096+1152 does not fit in 6000*0.85=5100.
	ops.memMB = 6000
	snap := startViaRoute(t, svc, h, webBox)
	if snap.Status != jobs.StatusError || !strings.Contains(snap.Error, "not enough free memory") {
		t.Fatalf("web-reserve refusal job = %#v", snap)
	}
	if ops.runs != 0 {
		t.Errorf("refused boot ran the VM %d times", ops.runs)
	}

	// (4096+1152)/0.85 = 6174.12, so 6175 MB is the first host that fits it.
	ops.memMB = 6175
	if snap = startViaRoute(t, svc, h, webBox); snap.Status != jobs.StatusDone {
		t.Fatalf("web boot job = %#v", snap)
	}

	// A running web box reserves the containers for everyone else's boot:
	// 4G+4G fit in 10576*0.85 without the reserve, but not with it.
	ops.memMB = 10576
	ops.runningDirs[sandbox.PathsFor(dir, webBox.ID).Dir] = true
	snap = startViaRoute(t, svc, h, plainBox)
	if snap.Status != jobs.StatusError || !strings.Contains(snap.Error, "not enough free memory") {
		t.Fatalf("running-web-box refusal job = %#v", snap)
	}

	// Neither sandbox is web-on, so the same host sizes the plain pair.
	wb, err := svc.reg.Get(webBox.ID)
	if err != nil {
		t.Fatal(err)
	}
	wb.Settings.Addons = nil
	if err := svc.reg.Update(wb); err != nil {
		t.Fatal(err)
	}
	if snap = startViaRoute(t, svc, h, plainBox); snap.Status != jobs.StatusDone {
		t.Fatalf("web-off pair boot job = %#v", snap)
	}
}
