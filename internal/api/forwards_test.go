package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// detailForwards is the slice of the detail DTO the forwards work owns.
type detailForwards struct {
	ForwardPorts []sandbox.ForwardPort `json:"forwardPorts"`
	Settings     struct {
		Forwards    []int `json:"forwards"`
		ForwardsLAN bool  `json:"forwards_lan"`
	} `json:"settings"`
}

func getDetailForwards(t *testing.T, h http.Handler, id string) detailForwards {
	t.Helper()
	code, raw := doRequest(t, h, http.MethodGet, "/api/sandboxes/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("GET detail = %d: %s", code, raw)
	}
	var got detailForwards
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// TestPatchForwardsPersistsAndBounces: a CHANGED list on a live box rides the
// bounce ladder (the netdev forward table is boot-frozen) and persists; the
// detail DTO resolves the guest ports onto the slot's host family.
func TestPatchForwardsPersistsAndBounces(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("fwd box", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	url := "/api/sandboxes/" + sb.ID + "/settings"

	code, raw := doRequest(t, h, http.MethodPatch, url, map[string]any{"forwards": []int{3000, 5173}})
	if code != http.StatusOK {
		t.Fatalf("PATCH forwards = %d %s, want 200", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.Kind != "restart" || resp.Job.ID == "" {
		t.Fatalf("PATCH forwards response = %s, want restart:true with a restart job", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restart job = %#v", snap)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Settings.Forwards) != 2 || got.Settings.Forwards[0] != 3000 || got.Settings.Forwards[1] != 5173 {
		t.Fatalf("forwards after PATCH = %v, want [3000 5173]", got.Settings.Forwards)
	}
	if ops.stops != 1 || ops.runs != 1 {
		t.Errorf("bounce lifecycle: stops=%d runs=%d, want 1/1", ops.stops, ops.runs)
	}
	detail := getDetailForwards(t, h, sb.ID)
	want := []sandbox.ForwardPort{{Host: 20000, Guest: 3000}, {Host: 20001, Guest: 5173}}
	if len(detail.ForwardPorts) != len(want) {
		t.Fatalf("detail forwardPorts = %+v, want %+v", detail.ForwardPorts, want)
	}
	for i := range want {
		if detail.ForwardPorts[i] != want[i] {
			t.Fatalf("detail forwardPorts[%d] = %+v, want %+v", i, detail.ForwardPorts[i], want[i])
		}
	}
}

// TestPatchForwardsNoOpNoBounce: saving the IDENTICAL list on a live box must
// not restart it (the changed-only bounce; the web-row precedent).
func TestPatchForwardsNoOpNoBounce(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("fwd noop", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only", Forwards: []int{3000},
	})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true
	code, raw := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings",
		map[string]any{"forwards": []int{3000}})
	if code != http.StatusOK {
		t.Fatalf("PATCH identical forwards = %d %s, want 200", code, raw)
	}
	if !strings.Contains(string(raw), `"restart":false`) {
		t.Fatalf("PATCH identical forwards response = %s, want restart:false", raw)
	}
	if ops.stops != 0 || ops.runs != 0 {
		t.Fatalf("a no-op forwards save bounced the live box: stops=%d runs=%d", ops.stops, ops.runs)
	}
}

// TestPatchForwardsStoppedBox: a stopped box persists the list for the next
// start with no bounce.
func TestPatchForwardsStoppedBox(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("fwd stopped", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = dir
	code, raw := doRequest(t, h, http.MethodPatch, "/api/sandboxes/"+sb.ID+"/settings",
		map[string]any{"forwards": []int{3000}})
	if code != http.StatusOK {
		t.Fatalf("PATCH forwards (stopped) = %d %s, want 200", code, raw)
	}
	if !strings.Contains(string(raw), `"restart":false`) {
		t.Fatalf("stopped-box PATCH response = %s, want restart:false", raw)
	}
	if ops.stops != 0 || ops.runs != 0 {
		t.Fatalf("a stopped-box PATCH queued jobs: stops=%d runs=%d", ops.stops, ops.runs)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Settings.Forwards) != 1 || got.Settings.Forwards[0] != 3000 {
		t.Fatalf("forwards after stopped PATCH = %v, want [3000]", got.Settings.Forwards)
	}
}

// TestPatchForwardsRefusals: every validation edge answers 400
// invalid_forwards on a LIVE box and persists nothing (the refusal lands
// before the bounce ladder).
func TestPatchForwardsRefusals(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("fwd refuse", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true
	url := "/api/sandboxes/" + sb.ID + "/settings"

	nine := []int{3000, 3001, 3002, 3003, 3004, 3005, 3006, 3007, 3008}
	cases := []struct {
		name  string
		value any
	}{
		{"below floor", []int{1023}},
		{"above ceiling", []int{65536}},
		{"duplicate", []int{3000, 3000}},
		{"web pipe endpoint", []int{8444}},
		{"own agent port", []int{19090}}, // slot 0's AgentVM is 19090
		{"cap", nine},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, raw := doRequest(t, h, http.MethodPatch, url, map[string]any{"forwards": tc.value})
			if code != http.StatusBadRequest || !strings.Contains(string(raw), "invalid_forwards") {
				t.Fatalf("PATCH %v = %d %s, want 400 invalid_forwards", tc.value, code, raw)
			}
			got, err := svc.reg.Get(sb.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Settings.Forwards) != 0 {
				t.Fatalf("refused PATCH persisted %v, want nothing", got.Settings.Forwards)
			}
		})
	}
	if ops.stops != 0 || ops.runs != 0 {
		t.Fatalf("a refused PATCH queued jobs: stops=%d runs=%d", ops.stops, ops.runs)
	}
}

// TestPatchForwardsAgentPortIsSlotAware: the agent-port refusal is the box's
// OWN AgentVM (slot-dependent), not a literal 19090 — a slot-3 box refuses
// 19120 and accepts 19090 (another slot's agent port is not its service).
func TestPatchForwardsAgentPortIsSlotAware(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	var fourth *sandbox.Sandbox
	for i := 0; i < 4; i++ {
		sb, err := svc.reg.Create("slot box "+string(rune('A'+i)), "", sandbox.Settings{
			Agent: "opencode", Model: "code", ContextSize: 124000,
			Memory: "4G", NetworkMode: "model-only",
		})
		if err != nil {
			t.Fatal(err)
		}
		fourth = sb
	}
	if fourth.Ports.AgentVM != 19120 {
		t.Fatalf("fourth box AgentVM = %d, want 19120 (slot 3)", fourth.Ports.AgentVM)
	}
	url := "/api/sandboxes/" + fourth.ID + "/settings"

	code, raw := doRequest(t, h, http.MethodPatch, url, map[string]any{"forwards": []int{19120}})
	if code != http.StatusBadRequest || !strings.Contains(string(raw), "invalid_forwards") {
		t.Fatalf("slot-3 box PATCH 19120 = %d %s, want 400 invalid_forwards", code, raw)
	}
	code, raw = doRequest(t, h, http.MethodPatch, url, map[string]any{"forwards": []int{19090}})
	if code != http.StatusOK {
		t.Fatalf("slot-3 box PATCH 19090 = %d %s, want 200 (not this box's agent port)", code, raw)
	}
}

// TestDetailForwardsNil: a box with no forwards decodes cleanly and the
// detail DTO answers an empty forwardPorts array (never an error).
func TestDetailForwardsNil(t *testing.T) {
	svc, h, _, _ := newTestService(t)
	sb, err := svc.reg.Create("no forwards", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	detail := getDetailForwards(t, h, sb.ID)
	if len(detail.ForwardPorts) != 0 {
		t.Fatalf("forwardPorts = %+v, want empty", detail.ForwardPorts)
	}
	if len(detail.Settings.Forwards) != 0 {
		t.Fatalf("settings.forwards = %v, want empty/absent", detail.Settings.Forwards)
	}
}

// TestPatchForwardsLANBounce pins the LAN toggle: a flipped toggle on a live
// box rides the bounce ladder (the netdev bind is boot-frozen) and persists as
// forwards_lan; an identical save on the now-live box never bounces; the
// detail DTO exposes the toggle for the panel.
func TestPatchForwardsLANBounce(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("lan box", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only", Forwards: []int{3000},
	})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true
	url := "/api/sandboxes/" + sb.ID + "/settings"

	code, raw := doRequest(t, h, http.MethodPatch, url, map[string]any{"forwardsLAN": true})
	if code != http.StatusOK {
		t.Fatalf("PATCH forwardsLAN = %d %s, want 200", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.ID == "" {
		t.Fatalf("PATCH forwardsLAN response = %s, want restart:true with a job", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("bounce job = %#v", snap)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Settings.ForwardsLAN {
		t.Fatalf("forwards_lan after PATCH = false, want true")
	}

	before := ops.stops
	code, raw = doRequest(t, h, http.MethodPatch, url, map[string]any{"forwardsLAN": true})
	if code != http.StatusOK {
		t.Fatalf("PATCH identical forwardsLAN = %d %s, want 200", code, raw)
	}
	if !strings.Contains(string(raw), `"restart":false`) {
		t.Fatalf("PATCH identical forwardsLAN response = %s, want restart:false", raw)
	}
	if ops.stops != before {
		t.Fatalf("identical forwardsLAN save bounced the live box: stops %d -> %d", before, ops.stops)
	}
	if d := getDetailForwards(t, h, sb.ID); !d.Settings.ForwardsLAN {
		t.Fatalf("detail settings.forwards_lan = false, want true")
	}
}
