// Package update fetches a verified release of the daemon binary from a
// release channel and swaps it in without root.
//
// The channel is GitHub's releases/latest API shape (tag_name plus an
// assets list with name/browser_download_url). The release must carry the
// binary asset agentsandboxd-linux-amd64 and a SHA256SUMS.txt; the download
// is only installed when its sha256 matches that file.
//
// BinaryName, UnitName, AssetName and SumsName are the cross-task contract:
// install.sh (Plan C Task 9) drops ~/.local/bin/<BinaryName> and starts
// <UnitName>, and the self-update engine here swaps and restarts exactly
// those. Both sides must reference these constants.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// BinaryName is the daemon's file name under ~/.local/bin.
	BinaryName = "agentsandboxd"
	// UnitName is the systemd user unit that runs the daemon.
	UnitName = "agentsandboxd.service"
	// AssetName and SumsName are the required release-asset file names.
	AssetName = "agentsandboxd-linux-amd64"
	SumsName  = "SHA256SUMS.txt"
	// DefaultChannelURL is this repo's GitHub releases/latest endpoint;
	// the config field update_channel_url overrides it (tests and live
	// rehearsals point it at a local static server).
	DefaultChannelURL = "https://api.github.com/repos/adiffpirate/agent-sandbox/releases/latest"
)

// Latest is the release-channel verdict: the newest published version and
// where its two required assets live.
type Latest struct {
	Version  string
	AssetURL string
	SumsURL  string
}

// Seams, replaced wholesale by tests: the swap target, the detached restart,
// and the "am I under the user unit?" probe (systemd sets INVOCATION_ID in
// every service's environment and nowhere else).
var (
	binaryPath       = defaultBinaryPath
	spawnRestart     = defaultSpawnRestart
	runningAsService = func() bool { return os.Getenv("INVOCATION_ID") != "" }
	httpClient       = &http.Client{Timeout: 3 * time.Minute}
	// restartVerifyDelay bounds the post-spawn self-verify: a daemon still
	// alive this long after the restart was requested never got restarted,
	// and says so. Tests shrink it.
	restartVerifyDelay = 10 * time.Second
)

func defaultBinaryPath() (string, error) {
	if exe, err := os.Executable(); err == nil {
		return exe, nil
	}
	// os.Executable is the honest target — it replaces the binary actually
	// running. The home-dir path is the fallback install.sh uses.
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate the running binary: os.Executable failed and no home directory is available: %w", err)
	}
	return filepath.Join(home, ".local", "bin", BinaryName), nil
}

// defaultSpawnRestart asks systemd to restart this unit through a transient
// helper, so the restart survives the very stop it triggers. Start without
// Wait: the child runs detached in its own scope and this process is about
// to be stopped anyway. systemd-run is resolved with LookPath first and
// exec'd directly: with /usr/bin/env as argv[0] a missing systemd-run would
// only fail inside the short-lived child and Start() would report success,
// leaving a broken restart invisible. LookPath's error is recorded by Go
// and returned by Start() instead.
func defaultSpawnRestart() error {
	path, err := exec.LookPath("systemd-run")
	if err != nil {
		return fmt.Errorf("start the restart helper: %w", err)
	}
	cmd := exec.Command(path, "--user", "--collect",
		"-p", "Restart=no", "/bin/systemctl", "--user", "restart", UnitName)
	return cmd.Start()
}

// Check fetches the channel and compares its newest release against
// current (a build stamp like "v0.4.2"). upToDate is true when current is
// at or ahead of the newest release: an older release is never an update.
// A dev build has no comparable version and is refused without contacting
// the channel.
func Check(ctx context.Context, channelURL, current string) (*Latest, bool, error) {
	if current == "dev" {
		return nil, false, errors.New("Development build — update unavailable.")
	}
	cur, err := parseVersion(current)
	if err != nil {
		return nil, false, fmt.Errorf("this server reports version %q, which cannot be compared against a release — update unavailable", current)
	}
	release, err := fetchRelease(ctx, channelURL)
	if err != nil {
		return nil, false, err
	}
	latestVersion, err := parseVersion(release.TagName)
	if err != nil {
		return nil, false, fmt.Errorf("the newest release is tagged %q, which is not a version this update check can compare", release.TagName)
	}
	var assetURL, sumsURL string
	for _, asset := range release.Assets {
		switch asset.Name {
		case AssetName:
			assetURL = asset.BrowserDownloadURL
		case SumsName:
			sumsURL = asset.BrowserDownloadURL
		}
	}
	if assetURL == "" {
		return nil, false, fmt.Errorf("the newest release (%s) has no %s asset", release.TagName, AssetName)
	}
	if sumsURL == "" {
		return nil, false, fmt.Errorf("the newest release (%s) has no %s asset", release.TagName, SumsName)
	}
	latest := &Latest{Version: release.TagName, AssetURL: assetURL, SumsURL: sumsURL}
	return latest, compareVersions(latestVersion, cur) <= 0, nil
}

// Install checks, downloads, verifies and swaps the binary, then asks
// systemd to restart this service. It refuses when not running under the
// user unit, before touching anything. logf narrates honestly ("Downloading…",
// "Verifying checksum…", "Installed <version>. Restarting…"). After a
// successful spawn this process is stopped by the restart itself; on a
// spawn failure the already-swapped binary stays and the error says so.
func Install(ctx context.Context, channelURL, current string, logf func(string)) error {
	if logf == nil {
		logf = func(string) {}
	}
	if !runningAsService() {
		return errors.New("Not running as a service — update disabled. Start the daemon with: systemctl --user start agentsandboxd")
	}
	latest, upToDate, err := Check(ctx, channelURL, current)
	if err != nil {
		return err
	}
	if upToDate {
		return fmt.Errorf("this server already runs the newest release (%s)", latest.Version)
	}
	target, err := binaryPath()
	if err != nil {
		return err
	}

	logf("Downloading…")
	tmp, err := os.CreateTemp(filepath.Dir(target), BinaryName+".update-")
	if err != nil {
		return fmt.Errorf("create a download file beside %s: %w", target, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // a no-op once the rename succeeded
	hasher := sha256.New()
	if err := streamTo(ctx, latest.AssetURL, io.MultiWriter(tmp, hasher)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download %s: %w", AssetName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", tmpName, err)
	}

	logf("Verifying checksum…")
	sums, err := fetchText(ctx, latest.SumsURL)
	if err != nil {
		return fmt.Errorf("download %s: %w", SumsName, err)
	}
	want, err := shaForAsset(sums, AssetName)
	if err != nil {
		return err
	}
	got := hex.EncodeToString(hasher.Sum(nil))
	if got != want {
		// Short digests (first 12 hex, the release-tool convention): jobs'
		// Redact rewrites any 48-hex run, so a full 64-hex digest would
		// arrive at the operator shredded. The short forms survive intact.
		return fmt.Errorf("checksum mismatch: the downloaded %s hashes to %s, %s says %s — the download was rejected and nothing was changed",
			AssetName, short(got), SumsName, short(want))
	}

	if err := os.Chmod(tmpName, 0755); err != nil {
		return fmt.Errorf("make %s executable: %w", tmpName, err)
	}
	// The temp file lives in the target's directory, so the rename is
	// same-filesystem and atomic: a crash mid-update leaves either the old
	// binary or the new one, never a half-written file.
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("swap %s into place over %s: %w (the running binary is untouched)", tmpName, target, err)
	}

	logf("Installed " + latest.Version + ". Restarting…")
	if err := spawnRestart(); err != nil {
		return fmt.Errorf("Updated, but the restart failed. Restart the server yourself: systemctl --user restart %s (%v)", UnitName, err)
	}
	// Bounded self-verify: systemd-run starting is not the same as the unit
	// restarting (its systemctl can fail against the manager, or a unit-name
	// drift stop the stop from ever reaching us). If this daemon is still
	// serving after restartVerifyDelay, the restart never happened — and the
	// one place that can still say so honestly is this process's own log.
	// The delay is read once here so a sleeping verify never races a later
	// change of the seam.
	delay := restartVerifyDelay
	go func() {
		time.Sleep(delay)
		logf("The restart has not happened. The update is installed, but this old process is still serving: restart it now with: systemctl --user restart " + UnitName)
	}()
	return nil
}

// short renders the first 12 hex of a digest, the convention release tools
// use for human-facing checksum evidence.
func short(hexDigest string) string {
	if len(hexDigest) <= 12 {
		return hexDigest
	}
	return hexDigest[:12]
}

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type releaseInfo struct {
	TagName string         `json:"tag_name"`
	Assets  []releaseAsset `json:"assets"`
}

// releaseJSON is the minimal GitHub releases/latest shape: only tag_name
// and assets[].name/.browser_download_url are read; everything else the API
// sends is ignored, and a channel that is not this shape fails honestly.
func fetchRelease(ctx context.Context, channelURL string) (*releaseInfo, error) {
	body, err := fetchText(ctx, channelURL)
	if err != nil {
		return nil, fmt.Errorf("check the release channel: %w", err)
	}
	var release releaseInfo
	if err := json.Unmarshal([]byte(body), &release); err != nil {
		return nil, fmt.Errorf("check the release channel: the response was not readable JSON: %w", err)
	}
	if release.TagName == "" {
		return nil, errors.New("the newest release on the channel has no version tag")
	}
	return &release, nil
}

func fetchText(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", BinaryName+"/"+UnitName)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s returned %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// streamTo copies the URL's body into w, honouring ctx cancellation.
func streamTo(ctx context.Context, url string, w io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", BinaryName+"/"+UnitName)
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned %s", url, resp.Status)
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

// shaForAsset finds the SHA256SUMS lines for assetName and returns the one
// digest. The name must match exactly by base name (filepath.Base), so a
// suffixed or path-adjacent look-alike is never mistaken for our asset;
// the digest may sit behind coreutils' "*" binary-mode marker and one or
// two spaces. Two lines naming our asset with DIFFERENT digests are an
// ambiguous checksum file, and an unverified download is refused.
func shaForAsset(sums, assetName string) (string, error) {
	var digests []string
	for _, line := range strings.Split(sums, "\n") {
		line = strings.TrimSpace(line)
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[len(fields)-1], "*")
		if filepath.Base(name) != assetName {
			continue
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != 64 {
			return "", fmt.Errorf("%s has a malformed checksum line for %s: %.80q", SumsName, assetName, line)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return "", fmt.Errorf("%s has a malformed checksum line for %s: %.80q", SumsName, assetName, line)
		}
		digests = append(digests, digest)
	}
	if len(digests) == 0 {
		return "", fmt.Errorf("%s has no checksum line for %s — refusing to install an unverified download", SumsName, assetName)
	}
	for _, d := range digests[1:] {
		if d != digests[0] {
			return "", fmt.Errorf("%s is ambiguous: it carries two different checksums for %s — refusing to install an unverified download", SumsName, assetName)
		}
	}
	return digests[0], nil
}

// parseVersion reads "v0.4.2" (leading "v" optional, one to three numeric
// segments) into a comparable array. Anything else — "banana", "v0.4.2.1",
// a prerelease suffix — is an error the callers report honestly.
func parseVersion(raw string) ([3]int, error) {
	var v [3]int
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if s == "" {
		return v, errors.New("empty version")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return v, fmt.Errorf("too many version segments in %q", raw)
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return v, fmt.Errorf("version segment %q is not a number", part)
		}
		v[i] = n
	}
	return v, nil
}

func compareVersions(a, b [3]int) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}
