package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
)

// defaultContextSize is the context window an OpenCode sandbox is given when
// the model server publishes nothing detectable and the operator set no manual
// value. 256000 (decimal, in the old 124000's style) sits just under 256 Ki
// (262144) so a failed probe never over-claims a window the model may not hold.
const defaultContextSize = 256000

// contextSanityCap bounds a detected window: a value above it is a server bug
// or a misparse, never a real model, and is rejected rather than written into a
// guest config where an over-claim surfaces as opaque overflow errors.
const contextSanityCap = 100_000_000

// contextProbeTimeout bounds ONE probe request (DNS, connect, headers, body).
// It is tighter than modelProbeTimeout because detection runs inside create:
// an endpoint that is half-up must not stall the job.
const contextProbeTimeout = 3 * time.Second

// contextSanityOK reports whether n is a plausible context window: positive and
// within the cap. Every detected value passes through it before use.
func contextSanityOK(n int) bool {
	return n > 0 && n <= contextSanityCap
}

// detectModelContext asks the OpenAI-compatible model server how large the
// given model's context window is, mirroring how hermes-agent discovers it. It
// tries, in order, and returns the first sane value:
//
//   - GET /v1/models — the model's entry under the keys common servers use
//     (vLLM's max_model_len, a generic context_length / context_window /
//     max_context_length, llama.cpp's meta.n_ctx). An exact id match wins; when
//     the list holds exactly one model its window is used even if the id
//     differs, because the operator may have typed an alias for their only
//     model. Several models and no exact match is NOT guessed.
//   - GET /props — llama.cpp's loaded window
//     (default_generation_settings.n_ctx), which is the value that actually
//     bounds generation.
//
// It is fail-safe by contract: an endpoint that cannot be asked, a non-2xx
// status, an empty list, a cancelled context, or a value outside
// (0, contextSanityCap] all simply mean "no result", reported as (0, false).
// It never panics and never returns an error, so a caller can never fail a
// create over detection. The API key travels only to the configured endpoint as
// a bearer and is never surfaced; host/port come from the operator's model
// config — the same trust boundary as probeModels — and this runs daemon-side,
// so the guest's air-gap is untouched.
func detectModelContext(ctx context.Context, host string, port int, key, model string) (int, bool) {
	if host == "" || port <= 0 {
		return 0, false
	}
	base := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	if n := probeModelsList(ctx, base, key, model); contextSanityOK(n) {
		return n, true
	}
	if n := probeLlamaProps(ctx, base, key); contextSanityOK(n) {
		return n, true
	}
	return 0, false
}

// resolveContextSize picks the context window a new sandbox is created with:
// an explicit manual value (>0) wins; else the model server's detected window;
// else defaultContextSize. It is the single place the hardcoded 124000 used to
// live, now dynamic.
//
// The endpoint is snapshotted under cfgMu and detection then runs UNLOCKED —
// detection does network I/O and must never hold the config leaf mutex across
// it. Fail-safe by contract: detectModelContext never errors, so this always
// returns a positive size and a create can never fail over detection. A nil
// cfg (first run, model server never armed) resolves to the default.
func resolveContextSize(ctx context.Context, cfg *config.ServerConfig, model string, manual int) int {
	if manual > 0 {
		return manual
	}
	if cfg == nil {
		return defaultContextSize
	}
	cfgMu.Lock()
	host, port, key := cfg.ModelHost, cfg.ModelPort, cfg.ModelKey
	cfgMu.Unlock()
	if n, ok := detectModelContext(ctx, host, port, key, model); ok {
		return n
	}
	return defaultContextSize
}

// probeModelsList reads the model's context window from an OpenAI-shaped
// /v1/models listing. It returns the raw value the server published (the caller
// applies the sanity guard) or 0 when the listing cannot be read or names no
// window for the model.
func probeModelsList(ctx context.Context, base, key, model string) int {
	body, ok := probeGet(ctx, base+"/v1/models", key)
	if !ok {
		return 0
	}
	var listing struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return 0
	}
	for _, entry := range listing.Data {
		if model != "" && entryID(entry) == model {
			return entryWindow(entry)
		}
	}
	// A single-model server is the common home case: use its window even when
	// the configured name is an alias for it.
	if len(listing.Data) == 1 {
		return entryWindow(listing.Data[0])
	}
	return 0
}

// probeLlamaProps reads llama.cpp's loaded context window from /props, the
// value the server was actually started with. 0 when it cannot be read.
func probeLlamaProps(ctx context.Context, base, key string) int {
	body, ok := probeGet(ctx, base+"/props", key)
	if !ok {
		return 0
	}
	var props struct {
		DefaultGenerationSettings struct {
			NCtx json.RawMessage `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := json.Unmarshal(body, &props); err != nil {
		return 0
	}
	return rawInt(props.DefaultGenerationSettings.NCtx)
}

// entryID returns a model entry's id ("" when absent).
func entryID(entry map[string]json.RawMessage) string {
	var id string
	if err := json.Unmarshal(entry["id"], &id); err != nil {
		return ""
	}
	return id
}

// entryWindow reads the first positive context-window key a model entry
// published. The order prefers the served/loaded window; llama.cpp's training
// ceiling (meta.n_ctx_train) is never read — a server runs with less, and an
// over-claim would hold OpenCode's compaction back past the point it refuses.
func entryWindow(entry map[string]json.RawMessage) int {
	for _, k := range []string{"max_model_len", "context_length", "context_window", "max_context_length", "n_ctx"} {
		if n := rawInt(entry[k]); n > 0 {
			return n
		}
	}
	var meta struct {
		NCtx json.RawMessage `json:"n_ctx"`
	}
	if err := json.Unmarshal(entry["meta"], &meta); err == nil {
		if n := rawInt(meta.NCtx); n > 0 {
			return n
		}
	}
	return 0
}

// rawInt decodes a JSON scalar as a positive integer. Servers publish these as
// numbers, and a few quote them, so a numeric string is accepted too. Anything
// else (absent, null, negative, unparseable) is 0.
func rawInt(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		if n > 0 {
			return int(n)
		}
		return 0
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && v > 0 {
			return v
		}
	}
	return 0
}

// probeGet fetches url with the optional bearer key, returning the body only on
// a 2xx within the probe budget. Any failure — network, status, oversized body,
// cancelled context — is "no body", never an error and never a leak: the key is
// sent only to the configured endpoint and is not echoed anywhere.
func probeGet(ctx context.Context, url, key string) ([]byte, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	// A /v1/models or /props endpoint has no business redirecting, so a redirect
	// is treated as "no result" (fail-safe) instead of being followed. This keeps
	// a compromised or misconfigured model server from turning the daemon into a
	// blind SSRF proxy into the host network — deliberately stricter than
	// probeModels, because detection is best-effort: a refused redirect only costs
	// the fallback (256000 or the operator's manual value), never a create.
	client := &http.Client{
		Timeout:       contextProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, false
	}
	return body, true
}
