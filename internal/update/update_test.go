package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The unit and binary names are a cross-task contract: install.sh (Task 9)
// installs ~/.local/bin/agentsandboxd and starts agentsandboxd.service, and
// the self-update engine below must swap and restart exactly those. The
// ledger ruling puts the constants in internal/update, so this test pins
// them here rather than trusting a string that could drift.
func TestNamingContract(t *testing.T) {
	if BinaryName != "agentsandboxd" {
		t.Errorf("BinaryName = %q, want agentsandboxd", BinaryName)
	}
	if UnitName != "agentsandboxd.service" {
		t.Errorf("UnitName = %q, want agentsandboxd.service", UnitName)
	}
	if AssetName != "agentsandboxd-linux-amd64" {
		t.Errorf("AssetName = %q, want agentsandboxd-linux-amd64", AssetName)
	}
	if SumsName != "SHA256SUMS.txt" {
		t.Errorf("SumsName = %q, want SHA256SUMS.txt", SumsName)
	}
	want := "https://api.github.com/repos/adiffpirate/agent-sandbox/releases/latest"
	if DefaultChannelURL != want {
		t.Errorf("DefaultChannelURL = %q, want %q", DefaultChannelURL, want)
	}
}

// channelOpts shapes a hermetic stand-in for GitHub's releases/latest API:
// the JSON lives at /latest and names asset and sums files hosted by the
// same server. A real GitHub call never happens in this suite.
type channelOpts struct {
	tag      string // "" omits tag_name from the JSON
	asset    []byte // nil omits the asset from the release
	assetURL string // overrides the asset's browser_download_url
	sums     string // "" omits SHA256SUMS.txt; otherwise served verbatim
	block    chan struct{}
}

type fakeChannel struct {
	srv  *httptest.Server
	hits *int
}

func newFakeChannel(t *testing.T, o channelOpts) *fakeChannel {
	t.Helper()
	hits := new(int)
	fc := &fakeChannel{}
	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		*hits++
		if o.block != nil {
			<-o.block
		}
		var b strings.Builder
		b.WriteString(`{"name":"release"`)
		if o.tag != "" {
			b.WriteString(`,"tag_name":"` + o.tag + `"`)
		}
		b.WriteString(`,"assets":[`)
		first := true
		if o.asset != nil || o.assetURL != "" {
			url := o.assetURL
			if url == "" {
				url = fc.srv.URL + "/dl/" + AssetName
			}
			b.WriteString(`{"name":"` + AssetName + `","browser_download_url":"` + url + `"}`)
			first = false
		}
		if o.sums != "" {
			if !first {
				b.WriteString(",")
			}
			b.WriteString(`{"name":"` + SumsName + `","browser_download_url":"` + fc.srv.URL + `/dl/` + SumsName + `"}`)
		}
		b.WriteString("]}")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, b.String())
	})
	mux.HandleFunc("/dl/"+AssetName, func(w http.ResponseWriter, _ *http.Request) {
		if o.asset == nil {
			http.NotFound(w, nil)
			return
		}
		_, _ = w.Write(o.asset)
	})
	mux.HandleFunc("/dl/"+SumsName, func(w http.ResponseWriter, _ *http.Request) {
		if o.sums == "" {
			http.NotFound(w, nil)
			return
		}
		fmt.Fprint(w, o.sums)
	})
	fc.srv = httptest.NewServer(mux)
	t.Cleanup(fc.srv.Close)
	fc.hits = hits
	return fc
}

// sumsLine renders one coreutils-style SHA256SUMS entry over the given name.
func sumsLine(name string, data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

// withSeams swaps the package seams for one test and restores them after.
// Every Install test that could touch a real binary or spawn a real restart
// goes through this.
func withSeams(t *testing.T, target string, asService bool, restart func() error) {
	t.Helper()
	oldPath, oldSvc, oldRestart := binaryPath, runningAsService, spawnRestart
	oldDelay := restartVerifyDelay
	restartVerifyDelay = time.Hour // silent unless a test shrinks it on purpose
	t.Cleanup(func() {
		binaryPath, runningAsService, spawnRestart = oldPath, oldSvc, oldRestart
		restartVerifyDelay = oldDelay
	})
	binaryPath = func() (string, error) { return target, nil }
	runningAsService = func() bool { return asService }
	spawnRestart = restart
}

func TestCheckHappy(t *testing.T) {
	asset := []byte("NEW-BINARY")
	fc := newFakeChannel(t, channelOpts{
		tag:   "v0.4.3",
		asset: asset,
		sums:  sumsLine(AssetName, asset),
	})
	latest, upToDate, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.2")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if upToDate {
		t.Errorf("upToDate = true, want false (v0.4.2 < v0.4.3)")
	}
	if latest.Version != "v0.4.3" {
		t.Errorf("Version = %q, want v0.4.3", latest.Version)
	}
	if want := fc.srv.URL + "/dl/" + AssetName; latest.AssetURL != want {
		t.Errorf("AssetURL = %q, want %q", latest.AssetURL, want)
	}
	if want := fc.srv.URL + "/dl/" + SumsName; latest.SumsURL != want {
		t.Errorf("SumsURL = %q, want %q", latest.SumsURL, want)
	}
}

func TestCheckEqualIsUpToDate(t *testing.T) {
	fc := newFakeChannel(t, channelOpts{tag: "v0.4.2", asset: []byte("x"), sums: "aa  SHA256SUMS.txt\n"})
	_, upToDate, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.2")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !upToDate {
		t.Errorf("upToDate = false, want true for equal versions")
	}
}

func TestCheckNeverDowngrades(t *testing.T) {
	fc := newFakeChannel(t, channelOpts{tag: "v0.3.9", asset: []byte("x"), sums: "aa  SHA256SUMS.txt\n"})
	_, upToDate, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.2")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !upToDate {
		t.Errorf("upToDate = false, want true: an older release is not an update")
	}
}

func TestCheckComparesNumerically(t *testing.T) {
	// Lexical order would call "v0.4.10" older than "v0.4.9".
	fc := newFakeChannel(t, channelOpts{tag: "v0.4.10", asset: []byte("x"), sums: "aa  SHA256SUMS.txt\n"})
	_, upToDate, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.9")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if upToDate {
		t.Errorf("upToDate = true, want false: 0.4.10 is newer than 0.4.9")
	}
}

func TestCheckDevRefusesWithoutFetching(t *testing.T) {
	fc := newFakeChannel(t, channelOpts{tag: "v9.9.9"})
	_, _, err := Check(context.Background(), fc.srv.URL+"/latest", "dev")
	if err == nil {
		t.Fatal("Check on a dev build returned no error")
	}
	if !strings.Contains(err.Error(), "Development build") {
		t.Errorf("error = %q, want the honest development-build sentence", err)
	}
	if *fc.hits != 0 {
		t.Errorf("channel fetched %d times for a dev build, want 0", *fc.hits)
	}
}

func TestCheckNamesMissingAssets(t *testing.T) {
	t.Run("no binary asset", func(t *testing.T) {
		fc := newFakeChannel(t, channelOpts{tag: "v0.4.3", sums: "deadbeef  " + SumsName + "\n"})
		_, _, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.2")
		if err == nil || !strings.Contains(err.Error(), AssetName) {
			t.Fatalf("error = %v, want one naming the missing %s", err, AssetName)
		}
	})
	t.Run("no sums asset", func(t *testing.T) {
		fc := newFakeChannel(t, channelOpts{tag: "v0.4.3", asset: []byte("x")})
		_, _, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.2")
		if err == nil || !strings.Contains(err.Error(), SumsName) {
			t.Fatalf("error = %v, want one naming the missing %s", err, SumsName)
		}
	})
	t.Run("no tag", func(t *testing.T) {
		fc := newFakeChannel(t, channelOpts{})
		_, _, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.2")
		if err == nil || !strings.Contains(err.Error(), "tag") {
			t.Fatalf("error = %v, want one about the missing version tag", err)
		}
	})
	t.Run("channel is not JSON", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "not json at all")
		}))
		t.Cleanup(srv.Close)
		_, _, err := Check(context.Background(), srv.URL, "v0.4.2")
		if err == nil {
			t.Fatal("Check on a broken channel returned no error")
		}
	})
	t.Run("tag is not a version", func(t *testing.T) {
		fc := newFakeChannel(t, channelOpts{tag: "banana"})
		_, _, err := Check(context.Background(), fc.srv.URL+"/latest", "v0.4.2")
		if err == nil || !strings.Contains(err.Error(), "banana") {
			t.Fatalf("error = %v, want one quoting the odd tag", err)
		}
	})
}

// newFakeBinary plants an old binary in a fresh directory and returns
// (path, dir, oldBytes).
func newFakeBinary(t *testing.T) (string, string, []byte) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, BinaryName)
	old := []byte("OLD-BINARY-BYTES")
	if err := os.WriteFile(target, old, 0755); err != nil {
		t.Fatal(err)
	}
	return target, dir, old
}

func TestInstallHappySwapsAndRestarts(t *testing.T) {
	asset := []byte("NEW-BINARY-BYTES")
	fc := newFakeChannel(t, channelOpts{
		tag:   "v0.4.3",
		asset: asset,
		sums:  sumsLine(AssetName, asset),
	})
	target, dir, _ := newFakeBinary(t)
	restarts := 0
	withSeams(t, target, true, func() error { restarts++; return nil })

	var logs []string
	err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(s string) { logs = append(logs, s) })
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatalf("read swapped binary: %v", readErr)
	}
	if string(got) != string(asset) {
		t.Errorf("binary bytes = %q, want the downloaded asset", got)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0755 {
		t.Errorf("binary mode = %04o, want 0755", mode)
	}
	if restarts != 1 {
		t.Errorf("spawnRestart called %d times, want 1", restarts)
	}
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"Downloading", "Verifying checksum", "Installed v0.4.3. Restarting"} {
		if !strings.Contains(joined, want) {
			t.Errorf("logs = %q, want a line containing %q", joined, want)
		}
	}
	// The temp file lived in the target's directory (same-fs rename) and is
	// gone after the swap.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != BinaryName {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("directory after install = %v, want only %s", names, BinaryName)
	}
}

func TestInstallShaMismatchKeepsOldBinaryByteIdentical(t *testing.T) {
	asset := []byte("SUBTLY-WRONG-BINARY")
	fc := newFakeChannel(t, channelOpts{
		tag:   "v0.4.3",
		asset: asset,
		// The sums file carries the sha of some other content.
		sums: sumsLine(AssetName, []byte("something-else")),
	})
	target, dir, old := newFakeBinary(t)
	restarts := 0
	withSeams(t, target, true, func() error { restarts++; return nil })

	err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {})
	if err == nil {
		t.Fatal("Install accepted a checksum mismatch")
	}
	// I-1: jobs.Redact rewrites any 48-hex run inside a line, so a full
	// 64-hex digest arrives at the operator as "[REDACTED]…". The evidence
	// must therefore be printed as short digests (first 12 hex, the release
	// tool convention) — and the full digests must never reach the message.
	msg := err.Error()
	if !strings.Contains(msg, "checksum") {
		t.Errorf("error = %q, want one naming the checksum failure", msg)
	}
	gotFull := sha256.Sum256(asset)
	wantFull := sha256.Sum256([]byte("something-else"))
	gotShort := hex.EncodeToString(gotFull[:])[:12]
	wantShort := hex.EncodeToString(wantFull[:])[:12]
	for _, short := range []string{gotShort, wantShort} {
		if !strings.Contains(msg, short) {
			t.Errorf("error = %q, want the short digest %s", msg, short)
		}
	}
	for _, full := range []string{hex.EncodeToString(gotFull[:]), hex.EncodeToString(wantFull[:])} {
		if strings.Contains(msg, full) {
			t.Errorf("error carries the full digest %s — jobs.Redact would shred it", full)
		}
	}
	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatalf("read old binary: %v", readErr)
	}
	if string(got) != string(old) {
		t.Errorf("old binary changed: got %q, want %q (byte-identical)", got, old)
	}
	if restarts != 0 {
		t.Errorf("spawnRestart called %d times after a mismatch, want 0", restarts)
	}
	// The rejected download is cleaned up.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != BinaryName {
		t.Errorf("temp download left behind in %s: %+v", dir, entries)
	}
}

func TestInstallRefusesOutsideServiceBeforeAnythingElse(t *testing.T) {
	fc := newFakeChannel(t, channelOpts{
		tag:   "v0.4.3",
		asset: []byte("NEW"),
		sums:  sumsLine(AssetName, []byte("NEW")),
	})
	target, _, old := newFakeBinary(t)
	restarts := 0
	withSeams(t, target, false, func() error { restarts++; return nil })

	err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {})
	if err == nil {
		t.Fatal("Install ran outside a systemd service")
	}
	want := "Not running as a service — update disabled. Start the daemon with: systemctl --user start agentsandboxd"
	if err.Error() != want {
		t.Errorf("error = %q, want the exact refusal %q", err, want)
	}
	got, _ := os.ReadFile(target)
	if string(got) != string(old) {
		t.Errorf("binary changed by a refused install: %q", got)
	}
	if restarts != 0 {
		t.Errorf("spawnRestart called %d times, want 0", restarts)
	}
	if *fc.hits != 0 {
		t.Errorf("refused install contacted the channel %d times, want 0", *fc.hits)
	}
}

func TestInstallUpToDateRefuses(t *testing.T) {
	fc := newFakeChannel(t, channelOpts{tag: "v0.4.2", asset: []byte("x"), sums: "aa  SHA256SUMS.txt\n"})
	target, _, old := newFakeBinary(t)
	withSeams(t, target, true, func() error { return nil })
	err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {})
	if err == nil {
		t.Fatal("Install proceeded when already on the latest version")
	}
	got, _ := os.ReadFile(target)
	if string(got) != string(old) {
		t.Errorf("binary changed by an up-to-date install: %q", got)
	}
}

func TestInstallSumsWithoutAssetLine(t *testing.T) {
	asset := []byte("NEW-BINARY")
	fc := newFakeChannel(t, channelOpts{
		tag:   "v0.4.3",
		asset: asset,
		sums:  sumsLine("some-other-file.tar.gz", asset),
	})
	target, _, old := newFakeBinary(t)
	withSeams(t, target, true, func() error { return nil })
	err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {})
	if err == nil || !strings.Contains(err.Error(), AssetName) {
		t.Fatalf("error = %v, want one naming the missing checksum line for %s", err, AssetName)
	}
	got, _ := os.ReadFile(target)
	if string(got) != string(old) {
		t.Errorf("old binary changed: %q", got)
	}
}

// sha256sum files tolerate: a leading ./ path, the binary-mode "*" marker,
// and single spaces between name and hash. The parse must survive all of
// them (and pick the right line among several).
func TestInstallSumsFormatTolerances(t *testing.T) {
	asset := []byte("TOLERANT-BINARY")
	sha := sha256.Sum256(asset)
	variants := []string{
		hex.EncodeToString(sha[:]) + "  ./" + AssetName + "\n",
		hex.EncodeToString(sha[:]) + " *" + AssetName + "\n",
		hex.EncodeToString(sha[:]) + " " + AssetName + "\n",
		"0000000000000000000000000000000000000000000000000000000000000000  other.txt\n" +
			hex.EncodeToString(sha[:]) + "  " + AssetName + "\n",
	}
	for i, sums := range variants {
		t.Run(fmt.Sprintf("variant-%d", i), func(t *testing.T) {
			fc := newFakeChannel(t, channelOpts{tag: "v0.4.3", asset: asset, sums: sums})
			target, _, _ := newFakeBinary(t)
			withSeams(t, target, true, func() error { return nil })
			if err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {}); err != nil {
				t.Fatalf("Install with sums %q: %v", sums, err)
			}
			got, _ := os.ReadFile(target)
			if string(got) != string(asset) {
				t.Errorf("binary = %q, want the asset", got)
			}
		})
	}
}

func TestInstallSpawnFailureKeepsSwappedBinaryAndSaysSo(t *testing.T) {
	asset := []byte("SWAPPED-BINARY")
	fc := newFakeChannel(t, channelOpts{
		tag:   "v0.4.3",
		asset: asset,
		sums:  sumsLine(AssetName, asset),
	})
	target, _, _ := newFakeBinary(t)
	withSeams(t, target, true, func() error { return errors.New("systemd-run: command not found") })

	err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {})
	if err == nil {
		t.Fatal("Install reported success although the restart spawn failed")
	}
	msg := err.Error()
	for _, want := range []string{"Updated, but the restart failed", "systemctl --user restart agentsandboxd.service"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error = %q, want it to contain %q", msg, want)
		}
	}
	got, _ := os.ReadFile(target)
	if string(got) != string(asset) {
		t.Errorf("binary = %q, want the already-swapped new asset (honest: it IS installed)", got)
	}
}

func TestCheckNetworkFailureIsHonest(t *testing.T) {
	_, _, err := Check(context.Background(), "http://127.0.0.1:1/latest", "v0.4.2")
	if err == nil {
		t.Fatal("Check against a closed port returned no error")
	}
}

// I-2: the restart helper must be resolved with LookPath, so a missing
// systemd-run fails Install honestly (with /usr/bin/env as the argv[0],
// Start() succeeds and the real failure evaporates in the child).
func TestDefaultSpawnRestartNeedsSystemdRun(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := defaultSpawnRestart()
	if err == nil {
		t.Fatal("defaultSpawnRestart reported success with no systemd-run on PATH")
	}
	if !strings.Contains(err.Error(), "systemd-run") {
		t.Errorf("error = %q, want it to name systemd-run", err)
	}
}

// I-2: a systemd-run that starts but never restarts us must become an
// honest line, not silence. The wait seam shrinks so the test stays fast.
func TestInstallLogsHonestLineWhenRestartNeverArrives(t *testing.T) {
	asset := []byte("HONEST-RESTART")
	fc := newFakeChannel(t, channelOpts{tag: "v0.4.3", asset: asset, sums: sumsLine(AssetName, asset)})
	target, _, _ := newFakeBinary(t)
	withSeams(t, target, true, func() error { return nil }) // spawn "succeeds", restart never comes
	oldDelay := restartVerifyDelay
	restartVerifyDelay = 10 * time.Millisecond
	t.Cleanup(func() { restartVerifyDelay = oldDelay })

	var mu sync.Mutex
	var logs []string
	logf := func(s string) {
		mu.Lock()
		logs = append(logs, s)
		mu.Unlock()
	}
	if err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", logf); err != nil {
		t.Fatalf("Install: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		joined := strings.Join(logs, "\n")
		mu.Unlock()
		if strings.Contains(joined, "The restart has not happened") {
			if !strings.Contains(joined, "systemctl --user restart "+UnitName) {
				t.Errorf("logs = %q, want the honest line to name the manual restart command", joined)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no honest restart line within 2s; logs = %q", joined)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// M1: the sums name match is exact by base name — a suffixed or prefixed
// look-alike is not our asset — and two different digests for the same
// asset name are an ambiguous file, not a coin flip.
func TestInstallSumsAmbiguityAndExactBaseName(t *testing.T) {
	asset := []byte("STRICT-SUMS")
	sha := sha256.Sum256(asset)
	t.Run("two digests for the same name refuse", func(t *testing.T) {
		fc := newFakeChannel(t, channelOpts{tag: "v0.4.3", asset: asset, sums: hex.EncodeToString(sha[:]) + "  " + AssetName + "\n" +
			"0000000000000000000000000000000000000000000000000000000000000000  " + AssetName + "\n"})
		target, _, old := newFakeBinary(t)
		withSeams(t, target, true, func() error { return nil })
		err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {})
		if err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("error = %v, want an ambiguous-checksum refusal", err)
		}
		got, _ := os.ReadFile(target)
		if string(got) != string(old) {
			t.Errorf("old binary changed by an ambiguous sums file: %q", got)
		}
	})
	t.Run("duplicate identical lines are fine", func(t *testing.T) {
		line := hex.EncodeToString(sha[:]) + "  " + AssetName + "\n"
		fc := newFakeChannel(t, channelOpts{tag: "v0.4.3", asset: asset, sums: line + line})
		target, _, _ := newFakeBinary(t)
		withSeams(t, target, true, func() error { return nil })
		if err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {}); err != nil {
			t.Fatalf("Install with duplicated identical sums lines: %v", err)
		}
	})
	t.Run("look-alike names do not match", func(t *testing.T) {
		fc := newFakeChannel(t, channelOpts{tag: "v0.4.3", asset: asset, sums: hex.EncodeToString(sha[:]) + "  xx" + AssetName + "\n" +
			hex.EncodeToString(sha[:]) + "  " + AssetName + ".bak\n"})
		target, _, old := newFakeBinary(t)
		withSeams(t, target, true, func() error { return nil })
		err := Install(context.Background(), fc.srv.URL+"/latest", "v0.4.2", func(string) {})
		if err == nil || !strings.Contains(err.Error(), "no checksum line") {
			t.Fatalf("error = %v, want a no-line-for-the-asset refusal", err)
		}
		got, _ := os.ReadFile(target)
		if string(got) != string(old) {
			t.Errorf("old binary changed: %q", got)
		}
	})
}

// The malformed-line error echoes a line straight out of the fetched sums
// file, so the echo is clamped (%.80q): a hostile channel must not be able
// to stuff an unbounded line into every log line the refusal produces. Both
// malformed branches (wrong length, undecodable hex) clamp alike.
func TestShaForAssetClampsMalformedLineEcho(t *testing.T) {
	tail := strings.Repeat("L", 160) // a needle longer than the clamp
	for _, tc := range []struct {
		sums, front string
	}{
		{"zz" + tail + " " + AssetName, `"zz`},                                                  // len(digest) != 64 branch
		{strings.Repeat("q", 64) + " " + tail + " " + AssetName, `"` + strings.Repeat("q", 30)}, // hex.DecodeString branch
	} {
		_, err := shaForAsset(tc.sums, AssetName)
		if err == nil || !strings.Contains(err.Error(), "malformed checksum line") {
			t.Fatalf("shaForAsset(%q) = %v, want a malformed-line refusal", tc.sums, err)
		}
		if strings.Contains(err.Error(), tail) {
			t.Errorf("error echoed the whole sums line (unbounded echo): %v", err)
		}
		if !strings.Contains(err.Error(), tc.front) {
			t.Errorf("error lost the front of the offending line: %v", err)
		}
	}
}

func TestParseVersionAndCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v0.4.2", "v0.4.2", 0},
		{"v0.4.10", "v0.4.9", 1},
		{"v1.0.0", "v0.99.99", 1},
		{"0.4.2", "v0.4.3", -1},
		{"v1", "v1.0.0", 0},
	}
	for _, c := range cases {
		va, err := parseVersion(c.a)
		if err != nil {
			t.Errorf("parseVersion(%q): %v", c.a, err)
			continue
		}
		vb, err := parseVersion(c.b)
		if err != nil {
			t.Errorf("parseVersion(%q): %v", c.b, err)
			continue
		}
		if got := compareVersions(va, vb); got != c.want {
			t.Errorf("compare(%q,%q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	for _, bad := range []string{"", "banana", "v1.x.3", "v0.4.2.1"} {
		if _, err := parseVersion(bad); err == nil {
			t.Errorf("parseVersion(%q) returned no error", bad)
		}
	}
}
