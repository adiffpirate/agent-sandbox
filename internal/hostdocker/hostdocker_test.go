package hostdocker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDocker installs a shell script named "docker" in a fresh dir and puts
// that dir first in PATH, the fake-binary pattern used across internal/.
func fakeDocker(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// fakeArgv points ARGV_FILE at a fresh path for the next fake docker to
// append one space-joined line per call to, and returns that path.
func fakeArgv(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("ARGV_FILE", path)
	return path
}

func readArgv(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	return string(data)
}

func TestCatalogSkipsRegistryAndNoneRows(t *testing.T) {
	fakeDocker(t, `
if [ "$1" = images ] && [ "$2" = --format ] && [ "$3" = '{{.Repository}}:{{.Tag}}\t{{.Size}}' ]; then
  printf 'ubuntu:22.04\t77.9MB\nalpine:3.20\t7.8MB\n127.0.0.1:5010/alpine:3.20\t7.8MB\n<none>:<none>\t1.21GB\n127.0.0.1:5000/lib/old\t5MB\n127.0.0.1/plain\t1MB\nalpine:3.19\t7.7MB\n'
  exit 0
fi
printf 'unexpected argv: %s\n' "$*" >&2
exit 9
`)
	got, err := Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	want := []Image{
		{Name: "alpine:3.19", Size: "7.7MB"},
		{Name: "alpine:3.20", Size: "7.8MB"},
		{Name: "ubuntu:22.04", Size: "77.9MB"},
	}
	if len(got) != len(want) {
		t.Fatalf("Catalog returned %d images (%v), want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("image %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCatalogFailsWhenDockerFails(t *testing.T) {
	fakeDocker(t, `printf 'Cannot connect to the Docker daemon\n' >&2; exit 1`)
	imgs, err := Catalog()
	if err == nil {
		t.Fatalf("Catalog with a failing daemon = (%v, nil), want an error", imgs)
	}
	if imgs != nil {
		t.Errorf("Catalog returned %v alongside an error", imgs)
	}
	if !strings.Contains(err.Error(), "Cannot connect to the Docker daemon") {
		t.Errorf("error %q lost the docker daemon's message", err)
	}
}

func TestAvailable(t *testing.T) {
	argv := fakeArgv(t)
	fakeDocker(t, `printf '%s\n' "$*" >> "$ARGV_FILE"; printf '{"ID":"deadbeef","ServerVersion":"29.9.3"}\n'; exit ${FAKE_RC:-0}`)

	if err := Available(); err != nil {
		t.Errorf("Available with a reachable daemon = %v, want nil", err)
	}
	// The liveness probe is `docker info -f json` — a daemon question, never
	// an image-store question: a running daemon with zero images pulled is
	// AVAILABLE. The argv pin also proves Available never calls `images`.
	if got, want := readArgv(t, argv), "info -f json\n"; got != want {
		t.Errorf("Available ran docker %q, want %q", got, want)
	}

	t.Setenv("FAKE_RC", "1")
	if err := Available(); err == nil {
		t.Error("Available with a failing daemon = nil, want an error")
	}
}

func TestAvailableParsesTheInfoAnswer(t *testing.T) {
	// The quirk, proved live on CLI 29.x: `docker info -f json` prints a
	// full JSON document even when the daemon is DOWN — a skeleton with
	// empty ID/ServerVersion goes to stdout. An exit-code-only check on a
	// CLI (or --format mode) that exits 0 would call that available.
	// Parsing must never.
	for _, tc := range []struct{ name, body string }{
		{"empty skeleton on stdout", `printf '{"ID":"","ServerVersion":"","Containers":0}\n'`},
		{"missing server fields", `printf '{"Containers":3}\n'`},
		{"errors inside the document", `printf '{"ID":"x","ServerVersion":"29.9.3","Errors":["failed to connect to the docker API"]}\n'`},
		{"not json at all", `printf 'Cannot connect to the Docker daemon\n'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeDocker(t, tc.body+"; exit 0")
			if err := Available(); err == nil {
				t.Error("Available = nil on an info answer without a daemon, want an error")
			}
		})
	}
}

func TestCatalogEmptyStoreIsNotAnOutage(t *testing.T) {
	// The mirror of TestAvailable's ruling: Catalog on a live daemon with
	// an empty image store is a healthy empty answer, not an error.
	fakeDocker(t, "exit 0")
	imgs, err := Catalog()
	if err != nil {
		t.Fatalf("Catalog on an empty image store = %v, want nil", err)
	}
	if len(imgs) != 0 {
		t.Errorf("Catalog on an empty store returned %v, want no rows", imgs)
	}
}

func TestAvailableWithoutDockerCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := Available(); err == nil {
		t.Error("Available without a docker CLI = nil, want an error")
	}
}

func TestSyncToRegistryExactArgvAndLogf(t *testing.T) {
	argv := fakeArgv(t)
	fakeDocker(t, `printf '%s\n' "$*" >> "$ARGV_FILE"; printf 'ok %s\n' "$1"`)
	var lines []string
	err := SyncToRegistry(context.Background(), "alpine:3.20", 5010, func(s string) {
		lines = append(lines, s)
	})
	if err != nil {
		t.Fatalf("SyncToRegistry: %v", err)
	}
	wantArgv := "tag alpine:3.20 127.0.0.1:5010/alpine:3.20\npush 127.0.0.1:5010/alpine:3.20\n"
	if got := readArgv(t, argv); got != wantArgv {
		t.Errorf("docker calls =\n%q\nwant\n%q", got, wantArgv)
	}
	wantLines := []string{"ok tag", "ok push"}
	if strings.Join(lines, "|") != strings.Join(wantLines, "|") {
		t.Errorf("logf lines = %v, want %v", lines, wantLines)
	}
}

func TestSyncToRegistryTagFailureSkipsPush(t *testing.T) {
	argv := fakeArgv(t)
	fakeDocker(t, `printf '%s\n' "$*" >> "$ARGV_FILE"; [ "$1" = tag ] && exit 1`)
	err := SyncToRegistry(context.Background(), "alpine:3.20", 5010, nil)
	if err == nil {
		t.Fatal("SyncToRegistry with a failing tag = nil, want an error")
	}
	wantArgv := "tag alpine:3.20 127.0.0.1:5010/alpine:3.20\n"
	if got := readArgv(t, argv); got != wantArgv {
		t.Errorf("docker calls =\n%q\nwant only\n%q", got, wantArgv)
	}
}

func TestSyncToRegistryPushFailureFeedsLogf(t *testing.T) {
	fakeDocker(t, `if [ "$1" = push ]; then printf 'error: denied\n' >&2; exit 1; fi`)
	var lines []string
	err := SyncToRegistry(context.Background(), "alpine:3.20", 5010, func(s string) {
		lines = append(lines, s)
	})
	if err == nil {
		t.Fatal("SyncToRegistry with a failing push = nil, want an error")
	}
	if !strings.Contains(err.Error(), "denied") {
		t.Errorf("error %q lost the push failure", err)
	}
	if len(lines) != 1 || lines[0] != "error: denied" {
		t.Errorf("logf lines = %v, want [error: denied]", lines)
	}
}

// TestPullForwardsCLIOutputToLogf: the fake writes only to stderr; delivery
// happens after the process exits (CombinedOutput), not as lines appear.
func TestPullForwardsCLIOutputToLogf(t *testing.T) {
	argv := fakeArgv(t)
	fakeDocker(t, `
[ "$1" = pull ] && [ "$2" = alpine:3.20 ] || { printf 'unexpected argv: %s\n' "$*" >&2; exit 9; }
printf '%s\n' "$*" >> "$ARGV_FILE"
printf 'Pulling from library/alpine\n' >&2
printf 'Digest: sha256:abc\n' >&2
printf 'Status: Downloaded newer image\n' >&2
`)
	var lines []string
	err := Pull(context.Background(), "alpine:3.20", func(s string) { lines = append(lines, s) })
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if got, want := readArgv(t, argv), "pull alpine:3.20\n"; got != want {
		t.Errorf("docker calls = %q, want %q", got, want)
	}
	wantLines := []string{"Pulling from library/alpine", "Digest: sha256:abc", "Status: Downloaded newer image"}
	if strings.Join(lines, "|") != strings.Join(wantLines, "|") {
		t.Errorf("logf lines = %v, want %v", lines, wantLines)
	}
}

func TestPullFailureWrapsErrorAndStillFeedsLogf(t *testing.T) {
	fakeDocker(t, `printf 'Error response from daemon: pull access denied\n' >&2; exit 1`)
	var lines []string
	err := Pull(context.Background(), "alpine:3.20", func(s string) { lines = append(lines, s) })
	if err == nil {
		t.Fatal("Pull with a failing daemon = nil, want an error")
	}
	if len(lines) != 1 || lines[0] != "Error response from daemon: pull access denied" {
		t.Errorf("logf lines = %v, want the daemon's error line", lines)
	}
}

func TestPullRespectsContext(t *testing.T) {
	fakeDocker(t, `exec sleep 5`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := Pull(ctx, "alpine:3.20", nil); err == nil {
		t.Error("Pull completed after the context deadline, want an error")
	}
}

func TestPullAndSyncRejectInvalidNames(t *testing.T) {
	argv := fakeArgv(t)
	fakeDocker(t, `printf '%s\n' "$*" >> "$ARGV_FILE"`)
	for _, bad := range []string{"a/../b", "-x", "x:bad tag"} {
		if err := Pull(context.Background(), bad, nil); err == nil {
			t.Errorf("Pull(%q) = nil, want an error", bad)
		}
		if err := SyncToRegistry(context.Background(), bad, 5010, nil); err == nil {
			t.Errorf("SyncToRegistry(%q) = nil, want an error", bad)
		}
	}
	if got := readArgv(t, argv); got != "" {
		t.Errorf("invalid names reached the docker CLI: %q", got)
	}
}

func TestValidImageName(t *testing.T) {
	for _, s := range []string{"alpine:3.20", "registry.example.com/x/y:v1", "lib/alpine", "a.b-c_d"} {
		if err := ValidImageName(s); err != nil {
			t.Errorf("ValidImageName(%q) = %v, want nil", s, err)
		}
	}
	for _, s := range []string{"../x", "a b", "-x", "x/../y", "", "a/../b", "x:bad tag", ".", "..", "x/", "/x"} {
		if err := ValidImageName(s); err == nil {
			t.Errorf("ValidImageName(%q) = nil, want an error", s)
		}
	}
}

// TestHostdockerRunWrapsCLIFailure pins Run's contract for webservices:
// it execs docker with the given argv, hands back the combined output even
// when the call failed, and the error carries the cliError shape
// "run: docker <args>: <cli message> (<err>)" with the original failure —
// docker-absent included — still visible to errors.Is underneath.
func TestHostdockerRunWrapsCLIFailure(t *testing.T) {
	old := cliRun
	t.Cleanup(func() { cliRun = old })
	daemonGone := errors.New("Cannot connect to the Docker daemon at unix:///run/user/1000/docker.sock. Is the docker daemon running?: exit status 1")
	cliRun = func(_ context.Context, name string, args ...string) (string, error) {
		if name != "docker" || len(args) != 2 || args[0] != "ps" || args[1] != "-q" {
			t.Errorf("Run execed %s %v, want docker ps -q", name, args)
		}
		return "Usage: docker ps [OPTIONS]\n" + daemonGone.Error() + "\n", daemonGone
	}

	out, err := Run(context.Background(), "ps", "-q")
	if !strings.Contains(out, "Usage: docker ps") {
		t.Errorf("Run returned output %q, want the CLI's combined output even on failure", out)
	}
	if err == nil {
		t.Fatal("Run with a failing docker call = nil error, want a cliError wrap")
	}
	if !strings.HasPrefix(err.Error(), "run: docker ps -q: ") {
		t.Errorf("error %q lacks the run: docker <args> prefix", err.Error())
	}
	if !strings.HasSuffix(err.Error(), "("+daemonGone.Error()+")") {
		t.Errorf("error %q must end with the wrapped CLI failure in parentheses", err.Error())
	}
	if !errors.Is(err, daemonGone) {
		t.Errorf("error %q does not wrap the docker-absent failure for errors.Is", err)
	}
}
