package webservices

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// wantTorrc is the S0-proven torrc, pinned independently of the
// implementation from tests/fixtures/web-service-assets/torrc (the bare
// "SocksPort 9050" form binds loopback-only inside the container, so the
// 0.0.0.0 bind plus the 172.16.0.0/12 policy is mandatory).
const wantTorrc = "SocksPort 0.0.0.0:9050\n" +
	"SocksPolicy accept 172.16.0.0/12\n" +
	"SocksPolicy reject *\n" +
	"DataDirectory /var/lib/tor\n" +
	"SafeSocks 0\n"

// wantSettingsTmpl is the pinned settings.yml template, kept independently
// of the implementation so the test can fail if the shipped one drifts.
const wantSettingsTmpl = "use_default_settings: true\n" +
	"server:\n" +
	"  secret_key: %q\n" +
	"  limiter: false\n" +
	"search:\n" +
	"  formats:\n" +
	"    - html\n" +
	"    - json\n"

const inspectStatusArg = "{{.State.Status}}"

func fixtureAsset(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "tests", "fixtures", "web-service-assets", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

// fakeCLI records every docker argv and simulates the verbs the Manager
// issues: inspect, run, start, stop, images, build, ps.
type fakeCLI struct {
	calls  [][]string
	avail  error
	states map[string]string // container name -> status; absent name = missing
	images map[string]bool   // image tag -> built
	failOn func(args []string) (string, error)
}

func newFake() *fakeCLI {
	return &fakeCLI{states: map[string]string{}, images: map[string]bool{}}
}

func (f *fakeCLI) Available() error { return f.avail }

func (f *fakeCLI) Run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	if f.failOn != nil {
		if out, err := f.failOn(args); err != nil {
			return out, err
		}
	}
	switch args[0] {
	case "inspect":
		name := args[3]
		if st, ok := f.states[name]; ok {
			return st + "\n", nil
		}
		return "Error: No such object: " + name + "\n", errors.New("exit status 1")
	case "run":
		name := args[3] // run -d --name <name> ...
		f.states[name] = "running"
		return "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n", nil
	case "start":
		f.states[args[1]] = "running"
		return "", nil
	case "stop":
		if _, ok := f.states[args[1]]; !ok {
			return "Error: No such container: " + args[1] + "\n", errors.New("exit status 1")
		}
		f.states[args[1]] = "exited"
		return args[1] + "\n", nil
	case "images":
		if tag := args[3]; f.images[tag] {
			return tag + "\n", nil
		}
		return "", nil
	case "build":
		f.images[args[2]] = true
		return "Successfully tagged " + args[2] + "\n", nil
	case "ps":
		var b strings.Builder
		for _, name := range []string{SearxngName, TorName, ReaderName} {
			if st, ok := f.states[name]; ok {
				fmt.Fprintf(&b, "%s\t%s\t%s\n", name, st, imageForTest(name))
			}
		}
		return b.String(), nil
	}
	return "", fmt.Errorf("fakeCLI: unexpected docker argv %q", args)
}

func imageForTest(name string) string {
	switch name {
	case SearxngName:
		return SearxngImage
	case TorName:
		return "asb/tor:" + WebImageTag
	default:
		return "asb/reader:" + WebImageTag
	}
}

// callsWhere returns the recorded calls whose argv[0] matches verb.
func callsWhere(f *fakeCLI, verb string) [][]string {
	var got [][]string
	for _, c := range f.calls {
		if c[0] == verb {
			got = append(got, c)
		}
	}
	return got
}

// TestEnsureCreatesMissingContainers pins the FULL argv of a cold Ensure, in
// order: every hardening flag, the 127.0.0.1-only publish, the named tor
// volume, the digest-pinned searxng image, and both mini-image builds.
func TestEnsureCreatesMissingContainers(t *testing.T) {
	dir := t.TempDir()
	fake := newFake()
	m := New(dir, Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
	m.cli = fake

	if err := m.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	ws := filepath.Join(dir, "web-service")
	want := [][]string{
		{"inspect", "--format", inspectStatusArg, SearxngName},
		{"run", "-d", "--name", SearxngName,
			"--restart", "unless-stopped",
			"--memory", "512m",
			"--cap-drop", "ALL",
			"--security-opt", "no-new-privileges",
			"--read-only",
			"--tmpfs", "/tmp", "--tmpfs", "/var/cache/searxng", "--tmpfs", "/run",
			"-v", ws + "/settings.yml:/etc/searxng/settings.yml:ro",
			"-p", "127.0.0.1:8888:8080",
			SearxngImage},
		{"images", "--format", "{{.Repository}}:{{.Tag}}", "asb/tor:" + WebImageTag},
		{"build", "-t", "asb/tor:" + WebImageTag, ws + "/build/tor"},
		{"inspect", "--format", inspectStatusArg, TorName},
		{"run", "-d", "--name", TorName,
			"--restart", "unless-stopped",
			"--memory", "256m",
			"--cap-drop", "ALL",
			"--security-opt", "no-new-privileges",
			"--read-only",
			"--tmpfs", "/tmp", "--tmpfs", "/run",
			"-v", ws + "/torrc:/etc/tor/torrc:ro",
			"-v", "asb-tor-data:/var/lib/tor",
			"-p", "127.0.0.1:9050:9050",
			"asb/tor:" + WebImageTag},
		{"images", "--format", "{{.Repository}}:{{.Tag}}", "asb/reader:" + WebImageTag},
		{"build", "-t", "asb/reader:" + WebImageTag, ws + "/build/reader"},
		{"inspect", "--format", inspectStatusArg, ReaderName},
		{"run", "-d", "--name", ReaderName,
			"--restart", "unless-stopped",
			"--memory", "384m",
			"--cap-drop", "ALL",
			"--security-opt", "no-new-privileges",
			"--read-only",
			"--tmpfs", "/tmp", "--tmpfs", "/run",
			"-p", "127.0.0.1:8081:8081",
			"asb/reader:" + WebImageTag},
	}
	if !reflect.DeepEqual(fake.calls, want) {
		t.Fatalf("Ensure docker argv mismatch:\n got (%d calls): %v\nwant (%d calls): %v",
			len(fake.calls), fake.calls, len(want), want)
	}

	// The written files must carry the pinned content.
	settings, err := os.ReadFile(filepath.Join(ws, "settings.yml"))
	if err != nil {
		t.Fatalf("read settings.yml: %v", err)
	}
	secret, err := os.ReadFile(filepath.Join(ws, "secret"))
	if err != nil {
		t.Fatalf("read secret: %v", err)
	}
	if wantSettings := fmt.Sprintf(wantSettingsTmpl, strings.TrimSpace(string(secret))); string(settings) != wantSettings {
		t.Errorf("settings.yml =\n%q\nwant\n%q", settings, wantSettings)
	}
	if gotTorrc, err := os.ReadFile(filepath.Join(ws, "torrc")); err != nil {
		t.Fatalf("read torrc: %v", err)
	} else if string(gotTorrc) != wantTorrc {
		t.Errorf("torrc = %q, want the pinned %q", gotTorrc, wantTorrc)
	}

	pinBuildContext(t, ws)
}

// pinBuildContext asserts the materialized build contexts are byte-equal to
// the proven-probe fixtures.
func pinBuildContext(t *testing.T, ws string) {
	t.Helper()
	for _, tc := range []struct {
		materialized string
		fixture      string
	}{
		{"build/tor/Dockerfile", "Dockerfile.tor"},
		{"build/reader/Dockerfile", "Dockerfile.trafl"},
		{"build/reader/server.py", "server.py"},
	} {
		got, err := os.ReadFile(filepath.Join(ws, tc.materialized))
		if err != nil {
			t.Fatalf("read %s: %v", tc.materialized, err)
		}
		if want := fixtureAsset(t, tc.fixture); !bytes.Equal(got, want) {
			t.Errorf("%s is not byte-equal to fixture %s:\n got %q\nwant %q", tc.materialized, tc.fixture, got, want)
		}
	}
}

// TestEnsureIdempotentStates covers the three convergence cases: a running
// container is untouched, an exited one is started, and a second Ensure over
// a converged pipe issues no run/start/build calls at all.
func TestEnsureIdempotentStates(t *testing.T) {
	inspect := func(name string) []string { return []string{"inspect", "--format", inspectStatusArg, name} }
	start := func(name string) []string { return []string{"start", name} }
	images := func(tag string) []string { return []string{"images", "--format", "{{.Repository}}:{{.Tag}}", tag} }

	t.Run("running", func(t *testing.T) {
		fake := newFake()
		for _, n := range []string{SearxngName, TorName, ReaderName} {
			fake.states[n] = "running"
		}
		fake.images["asb/tor:"+WebImageTag] = true
		fake.images["asb/reader:"+WebImageTag] = true
		m := New(t.TempDir(), Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
		m.cli = fake
		if err := m.Ensure(context.Background()); err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		want := [][]string{
			inspect(SearxngName),
			images("asb/tor:" + WebImageTag),
			inspect(TorName),
			images("asb/reader:" + WebImageTag),
			inspect(ReaderName),
		}
		if !reflect.DeepEqual(fake.calls, want) {
			t.Errorf("running containers: calls = %v, want only %v", fake.calls, want)
		}
	})

	t.Run("exited", func(t *testing.T) {
		fake := newFake()
		for _, n := range []string{SearxngName, TorName, ReaderName} {
			fake.states[n] = "exited"
		}
		fake.images["asb/tor:"+WebImageTag] = true
		fake.images["asb/reader:"+WebImageTag] = true
		m := New(t.TempDir(), Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
		m.cli = fake
		if err := m.Ensure(context.Background()); err != nil {
			t.Fatalf("Ensure: %v", err)
		}
		want := [][]string{
			inspect(SearxngName), start(SearxngName),
			images("asb/tor:" + WebImageTag),
			inspect(TorName), start(TorName),
			images("asb/reader:" + WebImageTag),
			inspect(ReaderName), start(ReaderName),
		}
		if !reflect.DeepEqual(fake.calls, want) {
			t.Errorf("exited containers: calls = %v, want %v", fake.calls, want)
		}
	})

	t.Run("second Ensure after cold start", func(t *testing.T) {
		fake := newFake()
		m := New(t.TempDir(), Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
		m.cli = fake
		ctx := context.Background()
		if err := m.Ensure(ctx); err != nil {
			t.Fatalf("first Ensure: %v", err)
		}
		fake.calls = nil
		if err := m.Ensure(ctx); err != nil {
			t.Fatalf("second Ensure: %v", err)
		}
		if n := len(callsWhere(fake, "run")); n != 0 {
			t.Errorf("second Ensure created %d containers, want 0", n)
		}
		if n := len(callsWhere(fake, "start")); n != 0 {
			t.Errorf("second Ensure started %d containers, want 0", n)
		}
		if n := len(callsWhere(fake, "build")); n != 0 {
			t.Errorf("second Ensure built %d images, want 0", n)
		}
	})
}

// TestEnsureFailsClosedWhenDockerAbsent: Available's honest daemon sentence
// must come back wrapped but verbatim, and Ensure must not touch the
// filesystem or issue any docker call afterwards.
func TestEnsureFailsClosedWhenDockerAbsent(t *testing.T) {
	daemonGone := errors.New("the local docker daemon is not reachable: Cannot connect to the Docker daemon at unix:///run/user/1000/docker.sock. Is the docker daemon running? (exit status 1)")
	fake := newFake()
	fake.avail = daemonGone
	dir := t.TempDir()
	m := New(dir, Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
	m.cli = fake

	err := m.Ensure(context.Background())
	if err == nil {
		t.Fatal("Ensure with no daemon = nil, want the wrapped Available error")
	}
	if !errors.Is(err, daemonGone) {
		t.Errorf("Ensure error %v does not wrap the Available error", err)
	}
	if !strings.Contains(err.Error(), daemonGone.Error()) {
		t.Errorf("Ensure error %q lost the Available message", err.Error())
	}
	if len(fake.calls) != 0 {
		t.Errorf("Ensure ran docker commands after Available failed: %v", fake.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "web-service", "settings.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Ensure wrote service files despite the daemon being absent (stat: %v)", err)
	}
}

// TestSettingsYAMLPersistsSecret: the secret_key is generated once, persisted
// at web-service/secret as 0600, and reused by every later call — including
// a fresh Manager over the same state dir.
func TestSettingsYAMLPersistsSecret(t *testing.T) {
	dir := t.TempDir()
	ports := Ports{Searxng: 8888, Tor: 9050, Reader: 8081}
	m := New(dir, ports)
	m.cli = newFake()

	first, err := m.SettingsYAML()
	if err != nil {
		t.Fatalf("SettingsYAML: %v", err)
	}
	second, err := m.SettingsYAML()
	if err != nil {
		t.Fatalf("SettingsYAML (second call): %v", err)
	}
	if first != second {
		t.Errorf("SettingsYAML is not stable across calls:\n first %q\nsecond %q", first, second)
	}
	fresh, err := New(dir, ports).SettingsYAML()
	if err != nil {
		t.Fatalf("SettingsYAML (fresh Manager): %v", err)
	}
	if fresh != first {
		t.Errorf("fresh Manager regenerated the secret:\n have %q\n want %q", fresh, first)
	}

	secretPath := filepath.Join(dir, "web-service", "secret")
	info, err := os.Stat(secretPath)
	if err != nil {
		t.Fatalf("stat secret: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("secret mode = %04o, want 0600", mode)
	}
	data, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatalf("read secret: %v", err)
	}
	key := strings.TrimSpace(string(data))
	if raw, err := hex.DecodeString(key); err != nil || len(raw) != 32 {
		t.Errorf("secret %q is not 32 random bytes of hex (%d decoded bytes, err %v)", key, len(raw), err)
	}
	if want := fmt.Sprintf(wantSettingsTmpl, key); first != want {
		t.Errorf("SettingsYAML =\n%q\nwant\n%q", first, want)
	}
}

// TestStopSkipsNotRunning: Stop probes each service and issues docker stop
// only for running ones; exited and missing containers are left alone.
func TestStopSkipsNotRunning(t *testing.T) {
	fake := newFake()
	fake.states[SearxngName] = "running"
	fake.states[TorName] = "exited"
	// asb-reader absent on purpose
	m := New(t.TempDir(), Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
	m.cli = fake

	if err := m.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	want := [][]string{
		{"inspect", "--format", inspectStatusArg, SearxngName},
		{"stop", SearxngName},
		{"inspect", "--format", inspectStatusArg, TorName},
		{"inspect", "--format", inspectStatusArg, ReaderName},
	}
	if !reflect.DeepEqual(fake.calls, want) {
		t.Errorf("Stop calls = %v, want %v", fake.calls, want)
	}
}

// TestMiniImageBuiltWhenAbsent pins the build argv for both mini-images, the
// byte-equality of the go:embed assets against the proven fixtures, and that
// an already-built image skips the build.
func TestMiniImageBuiltWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	fake := newFake()
	m := New(dir, Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
	m.cli = fake

	if err := m.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	ws := filepath.Join(dir, "web-service")
	wantBuilds := [][]string{
		{"build", "-t", "asb/tor:" + WebImageTag, ws + "/build/tor"},
		{"build", "-t", "asb/reader:" + WebImageTag, ws + "/build/reader"},
	}
	if got := callsWhere(fake, "build"); !reflect.DeepEqual(got, wantBuilds) {
		t.Errorf("build calls = %v, want %v", got, wantBuilds)
	}
	// Each build must be preceded by the absent-image probe.
	if got := callsWhere(fake, "images"); len(got) != 2 ||
		!reflect.DeepEqual(got[0], []string{"images", "--format", "{{.Repository}}:{{.Tag}}", "asb/tor:" + WebImageTag}) ||
		!reflect.DeepEqual(got[1], []string{"images", "--format", "{{.Repository}}:{{.Tag}}", "asb/reader:" + WebImageTag}) {
		t.Errorf("image probes = %v, want one absent check per mini-image", callsWhere(fake, "images"))
	}
	pinBuildContext(t, ws)

	// Warm start: images already exist, so no builds on the next Ensure.
	fake.calls = nil
	if err := m.Ensure(context.Background()); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if n := len(callsWhere(fake, "build")); n != 0 {
		t.Errorf("second Ensure rebuilt %d mini-images, want 0", n)
	}
}

// TestStatusReportsAllThreeServices pins the single ps probe and the honest
// "absent" row for a service with no container.
func TestStatusReportsAllThreeServices(t *testing.T) {
	fake := newFake()
	fake.states[TorName] = "running"
	fake.states[ReaderName] = "exited"
	m := New(t.TempDir(), Ports{Searxng: 8888, Tor: 9050, Reader: 8081})
	m.cli = fake

	got, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	want := []Service{
		{Name: SearxngName, State: StateAbsent},
		{Name: TorName, State: "running", Image: "asb/tor:" + WebImageTag},
		{Name: ReaderName, State: "exited", Image: "asb/reader:" + WebImageTag},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Status = %+v, want %+v", got, want)
	}
	wantCall := []string{"ps", "-a",
		"--filter", "name=" + SearxngName,
		"--filter", "name=" + TorName,
		"--filter", "name=" + ReaderName,
		"--format", "{{.Names}}\\t{{.State}}\\t{{.Image}}"}
	if len(fake.calls) != 1 || !reflect.DeepEqual(fake.calls[0], wantCall) {
		t.Errorf("Status calls = %v, want exactly [%v]", fake.calls, wantCall)
	}

	// With no daemon, ps itself fails: the error must wrap it for the API
	// layer, and no rows are invented.
	fake2 := newFake()
	psGone := errors.New("run: docker ps: Cannot connect to the Docker daemon (exit status 1)")
	fake2.failOn = func(args []string) (string, error) {
		if args[0] == "ps" {
			return "Cannot connect to the Docker daemon", psGone
		}
		return "", nil
	}
	m.cli = fake2
	if rows, err := m.Status(context.Background()); err == nil || !errors.Is(err, psGone) || rows != nil {
		t.Errorf("Status with a dead daemon = (%v, %v), want nil and the wrapped ps error", rows, err)
	}
}
