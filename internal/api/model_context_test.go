package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// splitHostPort pulls the host and numeric port out of an httptest URL so a
// test can drive detectModelContext the same way the daemon does (host, port,
// key, model) rather than a full base URL.
func splitHostPort(t *testing.T, rawURL string) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(strings.TrimPrefix(rawURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

// jsonHandler answers a fixed body for any path; used for the "one shape,
// every endpoint" cases.
func jsonHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func TestDetectModelContext(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		model   string
		key     string
		wantOK  bool
		want    int
	}{
		{
			name: "vllm max_model_len in /v1/models",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"m1","max_model_len":512000}]}`,
			}),
			model: "m1", wantOK: true, want: 512000,
		},
		{
			name: "generic context_length",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"m1","context_length":200000}]}`,
			}),
			model: "m1", wantOK: true, want: 200000,
		},
		{
			name: "context_window key",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"m1","context_window":131072}]}`,
			}),
			model: "m1", wantOK: true, want: 131072,
		},
		{
			name: "llama.cpp meta.n_ctx in /v1/models",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"m1","meta":{"n_ctx":65536,"n_ctx_train":999999}}]}`,
			}),
			model: "m1", wantOK: true, want: 65536,
		},
		{
			name: "llama.cpp /props n_ctx when /v1/models is bare",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"m1"}]}`,
				"/props":     `{"default_generation_settings":{"n_ctx":32768}}`,
			}),
			model: "m1", wantOK: true, want: 32768,
		},
		{
			name: "absurd /v1/models value rejected, /props sane value used",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"m1","max_model_len":99999999999}]}`,
				"/props":     `{"default_generation_settings":{"n_ctx":16384}}`,
			}),
			model: "m1", wantOK: true, want: 16384,
		},
		{
			name: "only an absurd value anywhere is not a result",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"m1","max_model_len":99999999999}]}`,
			}),
			model: "m1", wantOK: false, want: 0,
		},
		{
			name: "unique-model fallback when the name does not match",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"qwen-3.5","context_length":262144}]}`,
			}),
			model: "code", wantOK: true, want: 262144,
		},
		{
			name: "no exact match among several models is not guessed",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[{"id":"a","context_length":1000},{"id":"b","context_length":2000}]}`,
			}),
			model: "code", wantOK: false, want: 0,
		},
		{
			name:    "server error is not a result",
			handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }),
			model:   "m1", wantOK: false, want: 0,
		},
		{
			name: "empty model list is not a result",
			handler: pathHandler(map[string]string{
				"/v1/models": `{"data":[]}`,
			}),
			model: "m1", wantOK: false, want: 0,
		},
		{
			name: "bearer key is sent and honoured",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer secret" {
					http.Error(w, "no auth", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"m1","max_model_len":512000}]}`))
			},
			model: "m1", key: "secret", wantOK: true, want: 512000,
		},
		{
			name: "wrong key gets 401 and is not a result",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer secret" {
					http.Error(w, "no auth", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"m1","max_model_len":512000}]}`))
			},
			model: "m1", key: "wrong", wantOK: false, want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			host, port := splitHostPort(t, srv.URL)
			got, ok := detectModelContext(context.Background(), host, port, tc.key, tc.model)
			if ok != tc.wantOK {
				t.Fatalf("detectModelContext ok = %v, want %v (got %d)", ok, tc.wantOK, got)
			}
			if tc.wantOK && got != tc.want {
				t.Fatalf("detectModelContext = %d, want %d", got, tc.want)
			}
			if !tc.wantOK && got != 0 {
				t.Fatalf("detectModelContext on failure = %d, want 0", got)
			}
		})
	}
}

func TestDetectModelContextUnreachable(t *testing.T) {
	// A closed port: connect is refused, the probe must report "no result"
	// promptly rather than hang or error the caller.
	port := findClosedPort(t)
	got, ok := detectModelContext(context.Background(), "127.0.0.1", port, "", "m1")
	if ok || got != 0 {
		t.Fatalf("detectModelContext on unreachable = (%d,%v), want (0,false)", got, ok)
	}
}

func TestDetectModelContextCancelled(t *testing.T) {
	srv := httptest.NewServer(jsonHandler(`{"data":[{"id":"m1","max_model_len":512000}]}`))
	defer srv.Close()
	host, port := splitHostPort(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, ok := detectModelContext(ctx, host, port, "", "m1")
	if ok || got != 0 {
		t.Fatalf("detectModelContext on cancelled ctx = (%d,%v), want (0,false)", got, ok)
	}
}

func TestCreateSandboxResolvesContext(t *testing.T) {
	srv := httptest.NewServer(pathHandler(map[string]string{
		"/v1/models": `{"data":[{"id":"m1","max_model_len":512000}]}`,
	}))
	defer srv.Close()
	host, port := splitHostPort(t, srv.URL)

	svc, h, _, _ := newTestService(t)
	// Aim the shared model config at the stub: createSandbox reads the handler's
	// cfg, which newTestService now shares with svc.cfg.
	svc.cfg.ModelHost = host
	svc.cfg.ModelPort = port

	create := func(name string, extra map[string]any) int {
		body := map[string]any{"name": name, "agent": "opencode", "model": "m1"}
		for k, v := range extra {
			body[k] = v
		}
		code, raw := doRequest(t, h, http.MethodPost, "/api/sandboxes", body)
		if code != http.StatusOK {
			t.Fatalf("create %s = %d: %s", name, code, raw)
		}
		var resp struct {
			Sandbox sandbox.Sandbox `json:"sandbox"`
			Job     jobs.Snapshot   `json:"job"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		waitRouteJob(t, svc, resp.Job.ID)
		return resp.Sandbox.Settings.ContextSize
	}

	// No context in the request → the endpoint's published window is detected.
	if got := create("detect-me", nil); got != 512000 {
		t.Fatalf("no context → context_size = %d, want detected 512000", got)
	}
	// An explicit context wins over detection.
	if got := create("manual-me", map[string]any{"context": 999999}); got != 999999 {
		t.Fatalf("manual context → context_size = %d, want 999999", got)
	}
}

// TestPatchContextUpdatesAndBounces pins the existing-sandbox PATCH path the
// Assistant modal's Context window field rides: a positive context on a LIVE
// box persists the new ContextSize and bounces (the restart job re-runs
// StartOpenCode, so the guest's opencode.json is rewritten with the new
// window at boot). A non-positive context is refused invalid_context with the
// stored value untouched — the modal's client-side guard keeps that off the
// wire, but the route must hold on its own.
func TestPatchContextUpdatesAndBounces(t *testing.T) {
	svc, h, ops, dir := newTestService(t)
	sb, err := svc.reg.Create("patch ctx", "", sandbox.Settings{
		Agent: "opencode", Model: "code", ContextSize: 124000,
		Memory: "4G", NetworkMode: "model-only",
	})
	if err != nil {
		t.Fatal(err)
	}
	ops.runningDirs[sandbox.PathsFor(dir, sb.ID).Dir] = true // live instance
	url := "/api/sandboxes/" + sb.ID + "/settings"

	// A positive context on a live box: persist + bounce.
	code, raw := doRequest(t, h, http.MethodPatch, url, map[string]any{"context": 512000})
	if code != http.StatusOK {
		t.Fatalf("PATCH context = %d %s, want 200", code, raw)
	}
	var resp struct {
		Restart bool          `json:"restart"`
		Job     jobs.Snapshot `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Restart || resp.Job.Kind != "restart" || resp.Job.ID == "" {
		t.Fatalf("PATCH context response = %s, want restart:true with a restart job", raw)
	}
	if snap := waitRouteJob(t, svc, resp.Job.ID); snap.Status != jobs.StatusDone {
		t.Fatalf("restart job = %#v", snap)
	}
	got, err := svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.ContextSize != 512000 {
		t.Fatalf("context_size after PATCH = %d, want 512000", got.Settings.ContextSize)
	}
	if ops.stops != 1 || ops.runs != 1 {
		t.Errorf("bounce lifecycle: stops=%d runs=%d, want 1/1", ops.stops, ops.runs)
	}

	// A non-positive context is refused and leaves the stored value alone.
	code, raw = doRequest(t, h, http.MethodPatch, url, map[string]any{"context": 0})
	if code != http.StatusBadRequest || !strings.Contains(string(raw), "invalid_context") {
		t.Fatalf("PATCH context 0 = %d %s, want 400 invalid_context", code, raw)
	}
	got, err = svc.reg.Get(sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings.ContextSize != 512000 {
		t.Fatalf("context_size after the refused PATCH = %d, want the untouched 512000", got.Settings.ContextSize)
	}
}

func TestDetectModelContextRefusesRedirect(t *testing.T) {
	// A redirecting endpoint is treated as "no result" (fail-safe), never
	// followed: a compromised or misconfigured model server must not be able to
	// turn the daemon into a blind SSRF proxy into the host network. The target
	// records whether it was ever reached.
	var targetHit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHit = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1","max_model_len":512000}]}`))
	}))
	defer target.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/models", http.StatusFound)
	}))
	defer srv.Close()

	host, port := splitHostPort(t, srv.URL)
	got, ok := detectModelContext(context.Background(), host, port, "", "m1")
	if ok || got != 0 {
		t.Fatalf("redirecting endpoint = (%d,%v), want (0,false)", got, ok)
	}
	if targetHit {
		t.Fatal("the probe followed the redirect to the target server (SSRF vector)")
	}
}

func TestContextSanityOK(t *testing.T) {
	if !contextSanityOK(512000) {
		t.Error("512000 should be sane")
	}
	if contextSanityOK(0) || contextSanityOK(-1) {
		t.Error("zero/negative must not be sane")
	}
	if contextSanityOK(100_000_001) {
		t.Error("above the cap must not be sane")
	}
	if !contextSanityOK(100_000_000) {
		t.Error("the cap itself should be sane")
	}
}

func TestResolveContextSize(t *testing.T) {
	srv := httptest.NewServer(pathHandler(map[string]string{
		"/v1/models": `{"data":[{"id":"m1","max_model_len":512000}]}`,
	}))
	defer srv.Close()
	host, port := splitHostPort(t, srv.URL)
	live := &config.ServerConfig{ModelHost: host, ModelPort: port}

	// A manual value wins over everything — detection is not even consulted.
	if got := resolveContextSize(context.Background(), live, "m1", 999999); got != 999999 {
		t.Fatalf("manual = %d, want 999999", got)
	}
	// No manual value + a server that publishes one → the detected window.
	if got := resolveContextSize(context.Background(), live, "m1", 0); got != 512000 {
		t.Fatalf("detected = %d, want 512000", got)
	}
	// No manual value + an endpoint that cannot be reached → the default, and
	// crucially the create still gets a positive size (validation would refuse 0).
	dead := &config.ServerConfig{ModelHost: "127.0.0.1", ModelPort: findClosedPort(t)}
	if got := resolveContextSize(context.Background(), dead, "m1", 0); got != defaultContextSize {
		t.Fatalf("unreachable fallback = %d, want %d", got, defaultContextSize)
	}
	// No config at all (first-run, model server never armed) → the default.
	if got := resolveContextSize(context.Background(), nil, "m1", 0); got != defaultContextSize {
		t.Fatalf("nil cfg = %d, want %d", got, defaultContextSize)
	}
	// A non-positive manual value is not honoured as one.
	if got := resolveContextSize(context.Background(), live, "m1", -5); got != 512000 {
		t.Fatalf("negative manual = %d, want detected 512000", got)
	}
}

// pathHandler answers each path with its own canned body and 404s the rest, so
// a case can pin exactly which endpoint supplied the answer.
func pathHandler(bodies map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if body, ok := bodies[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}
}
