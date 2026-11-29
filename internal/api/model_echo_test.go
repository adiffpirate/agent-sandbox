package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
)

// TestModelEndpointEchoForPanel pins GET /api/server/model: the This-server
// "The model" card shows host:port and whether a key is set, so the Change
// dialog can prefill them — without ever reading the key itself.
func TestModelEndpointEchoForPanel(t *testing.T) {
	stateDir := t.TempDir()
	cfg := &config.ServerConfig{}
	h := NewHandler(Deps{Cfg: cfg, StateDir: stateDir})

	// Nothing configured yet: the card must be able to tell "no endpoint".
	rec := serverRequest(t, h, http.MethodGet, "/api/server/model", nil)
	responseCode(t, rec, http.StatusOK)
	var empty map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatal(err)
	}
	if empty["modelHost"] != "" || empty["modelPort"] != float64(0) || empty["keySet"] != false {
		t.Errorf("unset endpoint = %#v, want modelHost \"\", modelPort 0, keySet false", empty)
	}

	const secret = "hunter2-secret-key"
	rec = serverRequest(t, h, http.MethodPost, "/api/server/model",
		map[string]any{"host": "192.168.0.210", "port": 8080, "key": secret})
	responseCode(t, rec, http.StatusOK)

	rec = serverRequest(t, h, http.MethodGet, "/api/server/model", nil)
	responseCode(t, rec, http.StatusOK)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["modelHost"] != "192.168.0.210" || got["modelPort"] != float64(8080) || got["keySet"] != true {
		t.Errorf("endpoint echo = %#v, want 192.168.0.210:8080 with keySet true", got)
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Errorf("GET /api/server/model leaked the model key: %s", rec.Body.String())
	}
	// The key field itself must not be present under any spelling.
	for _, forbidden := range []string{`"key"`, `"modelKey"`, `"model_key"`} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Errorf("GET /api/server/model carries %s: %s", forbidden, rec.Body.String())
		}
	}

	// An empty key reads back as keySet:false.
	rec = serverRequest(t, h, http.MethodPost, "/api/server/model",
		map[string]any{"host": "model.local", "port": 1234, "key": ""})
	responseCode(t, rec, http.StatusOK)
	rec = serverRequest(t, h, http.MethodGet, "/api/server/model", nil)
	responseCode(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["keySet"] != false {
		t.Errorf("keySet after an empty-key save = %#v, want false", got["keySet"])
	}
}

// TestModelSaveEmptyKeyClears documents saveModel's keep-or-clear semantics,
// which the Change dialog's copy must state honestly: the POST replaces the
// key wholesale, so an empty key field CLEARS a key that is already set
// (that is how the first-run screen can store a key-less endpoint).
func TestModelSaveEmptyKeyClears(t *testing.T) {
	cfg := &config.ServerConfig{ModelHost: "model.local", ModelPort: 1234, ModelKey: "keep-me?"}
	h := NewHandler(Deps{Cfg: cfg, StateDir: t.TempDir()})

	rec := serverRequest(t, h, http.MethodPost, "/api/server/model",
		map[string]any{"host": "model.local", "port": 1234, "key": ""})
	responseCode(t, rec, http.StatusOK)
	if cfg.ModelKey != "" {
		t.Errorf("ModelKey after an empty-key save = %q, want it cleared", cfg.ModelKey)
	}
	rec = serverRequest(t, h, http.MethodGet, "/api/server/model", nil)
	responseCode(t, rec, http.StatusOK)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["keySet"] != false {
		t.Errorf("keySet = %#v, want false after clearing", got["keySet"])
	}
}
