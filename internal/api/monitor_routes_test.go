package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/monitor"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

func fptr(v float64) *float64 { return &v }
func iptr(v int64) *int64     { return &v }

type monitorHarness struct {
	h        http.Handler
	stateDir string
	cfg      *config.ServerConfig
	mon      *monitor.Monitor
	alphaID  string
	betaID   string
}

func writeMonitorSamples(t *testing.T, stateDir string, samples []monitor.Sample) {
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

func newMonitorHarnessWithSamples(t *testing.T, retention int, samples []monitor.Sample) *monitorHarness {
	t.Helper()
	stateDir := t.TempDir()
	reg, err := sandbox.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	alpha, err := reg.Create("Alpha", filepath.Join(stateDir, "projects", "alpha"), sandbox.Settings{Agent: "opencode", Memory: "4G"})
	if err != nil {
		t.Fatal(err)
	}
	beta, err := reg.Create("Beta", filepath.Join(stateDir, "projects", "beta"), sandbox.Settings{Agent: "opencode", Memory: "8G"})
	if err != nil {
		t.Fatal(err)
	}
	if samples == nil {
		now := time.Now()
		mk := func(ts int64, cpu float64, alphaCPU float64) monitor.Sample {
			return monitor.Sample{
				T: ts,
				Host: monitor.HostMetrics{
					CPUPct:            fptr(cpu),
					MemTotalBytes:     iptr(16 * 1024 * 1024 * 1024),
					MemUsedBytes:      iptr(4 * 1024 * 1024 * 1024),
					MemAvailableBytes: iptr(12 * 1024 * 1024 * 1024),
					DiskTotalBytes:    iptr(100 * 1024 * 1024 * 1024),
					DiskUsedBytes:     iptr(40 * 1024 * 1024 * 1024),
					DiskFreeBytes:     iptr(60 * 1024 * 1024 * 1024),
					Load1:             fptr(0.4),
				},
				Sandboxes: map[string]monitor.SandboxMetrics{
					alpha.ID: {Running: true, CPUPct: fptr(alphaCPU), MemBytes: iptr(2 * 1024 * 1024 * 1024), DiskBytes: iptr(3 * 1024 * 1024 * 1024)},
					beta.ID:  {Running: false, CPUPct: fptr(0), MemBytes: iptr(0), DiskBytes: iptr(1024 * 1024 * 1024)},
					"ghost":  {Running: true, CPUPct: fptr(50), DiskBytes: iptr(999)},
				},
			}
		}
		samples = []monitor.Sample{
			mk(now.Add(-20*time.Second).Unix(), 18, 10),
			mk(now.Add(-10*time.Second).Unix(), 20, 12),
		}
	}
	writeMonitorSamples(t, stateDir, samples)
	cfg := &config.ServerConfig{MonitoringRetentionDays: retention}
	mon := monitor.New(monitor.Config{
		StateDir:      stateDir,
		RetentionDays: retention,
		Sandboxes: func() []monitor.SandboxInfo {
			list := reg.List()
			out := make([]monitor.SandboxInfo, 0, len(list))
			for _, sb := range list {
				out = append(out, monitor.SandboxInfo{ID: sb.ID})
			}
			return out
		},
	})
	h := NewHandler(Deps{Cfg: cfg, Reg: reg, StateDir: stateDir, Monitor: mon})
	return &monitorHarness{h: h, stateDir: stateDir, cfg: cfg, mon: mon, alphaID: alpha.ID, betaID: beta.ID}
}

func newMonitorHarness(t *testing.T, retention int) *monitorHarness {
	return newMonitorHarnessWithSamples(t, retention, nil)
}

func TestMonitorViewShape(t *testing.T) {
	mh := newMonitorHarness(t, 7)
	rec := serverRequest(t, mh.h, http.MethodGet, "/api/monitor?window=24h", nil)
	responseCode(t, rec, http.StatusOK)
	var got struct {
		RetentionDays int    `json:"retentionDays"`
		Window        string `json:"window"`
		Now           int64  `json:"now"`
		Health        struct {
			State   string   `json:"state"`
			Reasons []string `json:"reasons"`
		} `json:"health"`
		Latest    *monitor.Sample  `json:"latest"`
		Host      []map[string]any `json:"host"`
		Sandboxes []struct {
			ID      string                 `json:"id"`
			Name    string                 `json:"name"`
			Running bool                   `json:"running"`
			Memory  string                 `json:"memory"`
			Latest  *monitor.SandboxPoint  `json:"latest"`
			Series  []monitor.SandboxPoint `json:"series"`
		} `json:"sandboxes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if got.RetentionDays != 7 || got.Window != "24h" || got.Now <= 0 {
		t.Errorf("envelope = %+v", got)
	}
	switch got.Health.State {
	case "ok", "warning", "critical", "unknown":
	default:
		t.Errorf("health.state = %q", got.Health.State)
	}
	if got.Health.Reasons == nil {
		t.Error("health.reasons is null, want array")
	}
	if got.Latest == nil {
		t.Error("latest is nil")
	}
	if len(got.Host) == 0 {
		t.Error("host series is empty")
	}
	for i, p := range got.Host {
		if _, ok := p["t"].(float64); !ok {
			t.Errorf("host[%d] missing numeric t: %+v", i, p)
		}
	}
	if len(got.Sandboxes) != 2 {
		t.Fatalf("sandboxes = %+v, want 2 registry rows", got.Sandboxes)
	}
	if got.Sandboxes[0].ID != mh.alphaID || got.Sandboxes[0].Name != "Alpha" || got.Sandboxes[0].Memory != "4G" || !got.Sandboxes[0].Running {
		t.Errorf("sandboxes[0] = %+v, want Alpha/4G/running", got.Sandboxes[0])
	}
	if got.Sandboxes[1].ID != mh.betaID || got.Sandboxes[1].Name != "Beta" || got.Sandboxes[1].Memory != "8G" || got.Sandboxes[1].Running {
		t.Errorf("sandboxes[1] = %+v, want Beta/8G/stopped", got.Sandboxes[1])
	}
	for i, row := range got.Sandboxes {
		if row.Series == nil || len(row.Series) == 0 || row.Latest == nil {
			t.Errorf("sandboxes[%d] series/latest missing: %+v", i, row)
		}
		if row.ID == "ghost" {
			t.Error("ghost sandbox leaked into response")
		}
	}
	if strings.Contains(rec.Body.String(), `"ghost"`) {
		t.Error("ghost id present in response body")
	}
}

func TestMonitorViewWindow(t *testing.T) {
	mh := newMonitorHarness(t, 7)
	for _, win := range []string{"1h", "24h", "7d", "30d", "all"} {
		rec := serverRequest(t, mh.h, http.MethodGet, "/api/monitor?window="+win, nil)
		responseCode(t, rec, http.StatusOK)
		var got struct {
			Window string `json:"window"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Window != win {
			t.Errorf("window = %q, want %q", got.Window, win)
		}
	}
	rec := serverRequest(t, mh.h, http.MethodGet, "/api/monitor", nil)
	responseCode(t, rec, http.StatusOK)
	var def struct {
		Window string `json:"window"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &def); err != nil || def.Window != "24h" {
		t.Errorf("default window = %q err=%v, want 24h", def.Window, err)
	}
	bad := serverRequest(t, mh.h, http.MethodGet, "/api/monitor?window=2h", nil)
	responseCode(t, bad, http.StatusBadRequest)
	apiErr := responseError(t, bad)
	if apiErr.Code != "invalid_window" {
		t.Errorf("code = %q, want invalid_window", apiErr.Code)
	}
	wantMsg := "Window must be one of 1h, 24h, 7d, 30d or all."
	if apiErr.Message != wantMsg {
		t.Errorf("message = %q, want %q", apiErr.Message, wantMsg)
	}
}

func TestMonitorViewThins(t *testing.T) {
	now := time.Now()
	var samples []monitor.Sample
	for i := 0; i < 900; i++ {
		age := time.Duration(899-i) * 95 * time.Second
		samples = append(samples, monitor.Sample{
			T:    now.Add(-age).Unix(),
			Host: monitor.HostMetrics{CPUPct: fptr(float64(i % 100))},
			Sandboxes: map[string]monitor.SandboxMetrics{
				"alpha": {Running: true, CPUPct: fptr(float64(i % 50))},
			},
		})
	}
	stateDir := t.TempDir()
	reg, _ := sandbox.Open(stateDir)
	alpha, _ := reg.Create("Alpha", filepath.Join(stateDir, "projects", "alpha"), sandbox.Settings{Agent: "opencode", Memory: "4G"})
	for i := range samples {
		samples[i].Sandboxes = map[string]monitor.SandboxMetrics{
			alpha.ID: {Running: true, CPUPct: fptr(float64(i % 50))},
		}
	}
	writeMonitorSamples(t, stateDir, samples)
	cfg := &config.ServerConfig{MonitoringRetentionDays: 7}
	mon := monitor.New(monitor.Config{StateDir: stateDir, RetentionDays: 7})
	h := NewHandler(Deps{Cfg: cfg, Reg: reg, StateDir: stateDir, Monitor: mon})
	rec := serverRequest(t, h, http.MethodGet, "/api/monitor?window=24h", nil)
	responseCode(t, rec, http.StatusOK)
	var got struct {
		Host      []monitor.HostPoint `json:"host"`
		Sandboxes []struct {
			Series []monitor.SandboxPoint `json:"series"`
		} `json:"sandboxes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Host) == 0 || len(got.Host) > 300 {
		t.Errorf("host len = %d, want 1..300", len(got.Host))
	}
	if len(got.Sandboxes) != 1 || len(got.Sandboxes[0].Series) == 0 || len(got.Sandboxes[0].Series) > 300 {
		t.Errorf("sandbox series len = %+v, want 1..300", got.Sandboxes)
	}
}

func TestMonitoringSettingsGetAndPost(t *testing.T) {
	mh := newMonitorHarness(t, 7)
	rec := serverRequest(t, mh.h, http.MethodGet, "/api/server/monitoring", nil)
	responseCode(t, rec, http.StatusOK)
	var dto struct {
		RetentionDays int   `json:"retentionDays"`
		Presets       []int `json:"presets"`
		MinDays       int   `json:"minDays"`
		MaxDays       int   `json:"maxDays"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.RetentionDays != 7 || dto.MinDays != 1 || dto.MaxDays != 365 {
		t.Errorf("settings DTO = %+v", dto)
	}
	if fmt.Sprint(dto.Presets) != "[7 15 30 90]" {
		t.Errorf("presets = %v, want [7 15 30 90]", dto.Presets)
	}

	post := serverRequest(t, mh.h, http.MethodPost, "/api/server/monitoring", map[string]any{"retentionDays": 30})
	responseCode(t, post, http.StatusOK)
	var posted struct {
		RetentionDays int `json:"retentionDays"`
	}
	if err := json.Unmarshal(post.Body.Bytes(), &posted); err != nil || posted.RetentionDays != 30 {
		t.Errorf("POST DTO = %+v err=%v, want 30", posted, err)
	}
	reloaded, err := config.Load(filepath.Join(mh.stateDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.MonitoringRetentionDays != 30 {
		t.Errorf("persisted retention = %d, want 30", reloaded.MonitoringRetentionDays)
	}
	view := serverRequest(t, mh.h, http.MethodGet, "/api/monitor", nil)
	responseCode(t, view, http.StatusOK)
	var vr struct {
		RetentionDays int `json:"retentionDays"`
	}
	if err := json.Unmarshal(view.Body.Bytes(), &vr); err != nil || vr.RetentionDays != 30 {
		t.Errorf("monitor retention = %+v err=%v, want 30", vr, err)
	}
	for _, days := range []int{365, 1} {
		r := serverRequest(t, mh.h, http.MethodPost, "/api/server/monitoring", map[string]any{"retentionDays": days})
		responseCode(t, r, http.StatusOK)
		if got := mh.mon.View(0).RetentionDays; got != days {
			t.Errorf("monitor retention after posting %d = %d", days, got)
		}
	}
}

func TestMonitoringSettingsRefusals(t *testing.T) {
	mh := newMonitorHarness(t, 7)
	bodies := []any{
		map[string]any{},
		map[string]any{"retentionDays": 0},
		map[string]any{"retentionDays": -1},
		map[string]any{"retentionDays": 366},
		map[string]any{"retentionDays": 7.5},
		map[string]any{"retentionDays": "7"},
	}
	wantMsg := "Keep history must be a whole number of days between 1 and 365."
	for _, body := range bodies {
		rec := serverRequest(t, mh.h, http.MethodPost, "/api/server/monitoring", body)
		responseCode(t, rec, http.StatusBadRequest)
		apiErr := responseError(t, rec)
		if apiErr.Code != "invalid_retention" || apiErr.Message != wantMsg {
			t.Errorf("body %v -> %+v, want invalid_retention %q", body, apiErr, wantMsg)
		}
	}
	if mh.cfg.MonitoringRetentionDays != 7 {
		t.Errorf("cfg retention = %d, want unchanged 7", mh.cfg.MonitoringRetentionDays)
	}
	if got := mh.mon.View(0).RetentionDays; got != 7 {
		t.Errorf("monitor retention = %d, want unchanged 7", got)
	}
}

func TestMonitoringSettingsSaveFailureRollsBack(t *testing.T) {
	mh := newMonitorHarness(t, 7)
	if err := os.MkdirAll(filepath.Join(mh.stateDir, "config.json"), 0700); err != nil {
		t.Fatal(err)
	}
	rec := serverRequest(t, mh.h, http.MethodPost, "/api/server/monitoring", map[string]any{"retentionDays": 30})
	responseCode(t, rec, http.StatusInternalServerError)
	if mh.cfg.MonitoringRetentionDays != 7 {
		t.Errorf("cfg retention after failed save = %d, want rolled back 7", mh.cfg.MonitoringRetentionDays)
	}
	if got := mh.mon.View(0).RetentionDays; got != 7 {
		t.Errorf("monitor retention after failed save = %d, want 7", got)
	}
}

func TestMonitorRoutesAuthAndCSRF(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{MonitoringRetentionDays: 7}
	sessions := NewSessions(stateDir)
	if err := SetPassphrase(cfg, stateDir, "pass"); err != nil {
		t.Fatal(err)
	}
	mon := monitor.New(monitor.Config{StateDir: stateDir, RetentionDays: 7})
	h := NewHandler(Deps{
		Cfg: cfg, StateDir: stateDir, Sessions: sessions, Auth: NewAuth(sessions, cfg), Monitor: mon,
	})

	for _, path := range []string{"/api/monitor", "/api/server/monitoring"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		responseCode(t, rec, http.StatusUnauthorized)
	}

	cookie := sessionCookie(t, loginRequest(t, h, "pass", true))
	for _, path := range []string{"/api/monitor", "/api/server/monitoring"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		responseCode(t, rec, http.StatusOK)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/server/monitoring", strings.NewReader(`{"retentionDays":15}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusForbidden)
	if apiErr := responseError(t, rec); apiErr.Code != "bad_request_origin" {
		t.Errorf("missing CSRF code = %q, want bad_request_origin", apiErr.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/server/monitoring", strings.NewReader(`{"retentionDays":15}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "fetch")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	responseCode(t, rec, http.StatusOK)
}

func TestMonitorRoutesNilMonitor(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{MonitoringRetentionDays: 15}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir})

	rec := serverRequest(t, h, http.MethodGet, "/api/monitor", nil)
	responseCode(t, rec, http.StatusOK)
	var got struct {
		RetentionDays int                 `json:"retentionDays"`
		Health        monitor.Health      `json:"health"`
		Latest        *monitor.Sample     `json:"latest"`
		Host          []monitor.HostPoint `json:"host"`
		Sandboxes     []map[string]any    `json:"sandboxes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if got.RetentionDays != 15 {
		t.Errorf("retentionDays = %d, want 15", got.RetentionDays)
	}
	if got.Health.State != monitor.HealthUnknown || got.Health.Reasons == nil {
		t.Errorf("health = %+v, want unknown with non-nil reasons", got.Health)
	}
	if got.Latest != nil {
		t.Errorf("latest = %+v, want nil", got.Latest)
	}
	if got.Host == nil || len(got.Host) != 0 {
		t.Errorf("host = %#v, want non-nil empty", got.Host)
	}
	if got.Sandboxes == nil || len(got.Sandboxes) != 0 {
		t.Errorf("sandboxes = %#v, want non-nil empty", got.Sandboxes)
	}
	if !strings.Contains(rec.Body.String(), `"latest":null`) {
		t.Errorf("body does not carry latest:null: %s", rec.Body.String())
	}

	get := serverRequest(t, h, http.MethodGet, "/api/server/monitoring", nil)
	responseCode(t, get, http.StatusOK)
	post := serverRequest(t, h, http.MethodPost, "/api/server/monitoring", map[string]any{"retentionDays": 30})
	responseCode(t, post, http.StatusOK)
	if cfg.MonitoringRetentionDays != 30 {
		t.Errorf("cfg retention = %d, want 30", cfg.MonitoringRetentionDays)
	}
	reloaded, err := config.Load(filepath.Join(stateDir, "config.json"))
	if err != nil || reloaded.MonitoringRetentionDays != 30 {
		t.Errorf("persisted retention = %+v err=%v, want 30", reloaded, err)
	}
}
