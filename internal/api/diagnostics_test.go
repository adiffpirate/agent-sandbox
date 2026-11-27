package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/config"
)

func TestDiagnosticsAdvisoryDocker(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	sessions := NewSessions(stateDir)
	tokens := make([]string, 2)
	for i := range tokens {
		token, err := sessions.Issue()
		if err != nil {
			t.Fatal(err)
		}
		tokens[i] = token
	}
	if err := build.WriteStamp(stateDir, build.Stamp{Builder: "go", Hermes: "v1"}); err != nil {
		t.Fatal(err)
	}
	checks := []build.PrereqCheck{
		{Name: "curl", Help: "", OK: true},
		{Name: "docker", Help: "the Docker add-on needs this", OK: false, Advisory: true},
		{Name: "qemu-system-x86_64", Help: "Missing command", OK: false},
	}
	h := NewHandler(Deps{
		Cfg: cfg, StateDir: stateDir, Sessions: sessions,
		server: &serverService{
			cfg: cfg, stateDir: stateDir, sessions: sessions,
			checkPrereqs: func() []build.PrereqCheck { return checks },
			memAvailable: func() (int, error) { return 8192, nil },
		},
	})

	rec := serverRequest(t, h, http.MethodGet, "/api/server/diagnostics", nil)
	responseCode(t, rec, http.StatusOK)
	var got struct {
		Prereqs []struct {
			Name     string `json:"name"`
			OK       bool   `json:"ok"`
			Advisory bool   `json:"advisory"`
		} `json:"prereqs"`
		Golden struct {
			Present bool `json:"present"`
			Stamp   struct {
				Builder string `json:"builder"`
			} `json:"stamp"`
		} `json:"golden"`
		Sessions       int `json:"sessions"`
		DiskFreeMB     int `json:"diskFreeMB"`
		MemAvailableMB int `json:"memAvailableMB"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Prereqs) != 3 {
		t.Fatalf("prereqs = %+v, want 3 entries", got.Prereqs)
	}
	docker := got.Prereqs[1]
	if docker.Name != "docker" || docker.OK || !docker.Advisory {
		t.Errorf("docker entry = %+v, want advisory and not OK", docker)
	}
	if !got.Golden.Present || got.Golden.Stamp.Builder != "go" {
		t.Errorf("golden = %+v, want builder=go", got.Golden)
	}
	if got.Sessions != 2 {
		t.Errorf("sessions = %d, want 2 (tokens must not be exposed)", got.Sessions)
	}
	if got.DiskFreeMB <= 0 {
		t.Errorf("diskFreeMB = %d, want a positive number", got.DiskFreeMB)
	}
	if got.MemAvailableMB != 8192 {
		t.Errorf("memAvailableMB = %d, want 8192", got.MemAvailableMB)
	}
	body := rec.Body.String()
	for _, token := range tokens {
		if strings.Contains(body, token) {
			t.Errorf("diagnostics leaked session token %q: %s", token, body)
		}
	}
}

func TestDiagnosticsWithoutStampOrStateDir(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir})
	rec := serverRequest(t, h, http.MethodGet, "/api/server/diagnostics", nil)
	responseCode(t, rec, http.StatusOK)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	golden := got["golden"].(map[string]any)
	if golden["present"] != false {
		t.Errorf("golden = %+v, want absent stamp", golden)
	}
	if _, ok := got["diskFreeMB"]; !ok {
		t.Errorf("no diskFreeMB in %s", rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(stateDir, "config.json")); err == nil {
		t.Errorf("diagnostics unexpectedly wrote config")
	}
}
