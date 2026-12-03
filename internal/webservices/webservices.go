// Package webservices owns the appliance's host-side web pipe: three pinned,
// hardened containers — a SearXNG search API, a Tor SOCKS proxy, and a
// trafilatura reader — run by the host's (rootless) docker daemon. Every
// image is pinned (SearXNG by digest, the tor/reader mini-images by a local
// build tag), every port is published on 127.0.0.1 only, and every docker
// call goes through the hostdocker CLI seam, never a shell.
package webservices

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
	"github.com/adiffpirate/agent-sandbox/internal/hostdocker"
)

const (
	// Container names, pinned.
	SearxngName = "asb-searxng"
	TorName     = "asb-tor"
	ReaderName  = "asb-reader"

	// SearxngImage is digest-pinned: the pipe only ever runs the reviewed
	// build.
	SearxngImage = "searxng/searxng@sha256:d33fb80abb0cfc1fcb131d2d6eb85f9de0db11c6b0c37b173f2131611cc5566e"

	// WebImageTag is the tag of the locally-built tor/reader mini-images;
	// bumping it forces a rebuild from the embedded Dockerfiles. (asb2: the
	// reader's trafilatura call — include_title is not a 2.x extract kwarg,
	// and the old server crashed on every request, leaving every extraction
	// to webpipe's crude fallback.)
	WebImageTag = "asb2"

	// torDataVolume is the named volume holding the tor state; named volumes
	// inherit the image's /var/lib/tor ownership, so no chown step is needed
	// (a bind mount would need one under rootless docker).
	torDataVolume = "asb-tor-data"

	// StateAbsent is the State a Status row carries when its container does
	// not exist at all.
	StateAbsent = "absent"
)

// torImage and readerImage name the two locally-built mini-images.
func torImage() string    { return "asb/tor:" + WebImageTag }
func readerImage() string { return "asb/reader:" + WebImageTag }

// Ports are the host-global 127.0.0.1-published ports of the three services
// (config server_config searxng_port / tor_socks_port / reader_port).
type Ports struct {
	Searxng int
	Tor     int
	Reader  int
}

// Service is one row of the pipe's status. State is the docker status word
// (running, exited, created, ...) or StateAbsent when there is no container.
type Service struct {
	Name  string
	State string
	Image string
}

// CLI is the docker seam the Manager drives; hostdocker supplies the default
// implementation, tests substitute a fake that records argv.
type CLI interface {
	Available() error
	Run(ctx context.Context, args ...string) (string, error)
}

// hostdockerCLI adapts the hostdocker package to CLI.
type hostdockerCLI struct{}

func (hostdockerCLI) Available() error { return hostdocker.Available() }

func (hostdockerCLI) Run(ctx context.Context, args ...string) (string, error) {
	return hostdocker.Run(ctx, args...)
}

// Manager runs and pins the web pipe containers under stateDir.
type Manager struct {
	cli      CLI
	stateDir string
	ports    Ports
}

// New returns a Manager whose CLI is the host docker CLI.
func New(stateDir string, ports Ports) *Manager {
	return &Manager{cli: hostdockerCLI{}, stateDir: stateDir, ports: ports}
}

// Ports returns the configured host-global service ports. The boot path
// derives the webpipe's upstream URLs (http://127.0.0.1:<searxng>,
// socks5h://127.0.0.1:<tor>, http://127.0.0.1:<reader>) from them, so the
// pipe always talks to the ports the containers were published on.
func (m *Manager) Ports() Ports { return m.ports }

func (m *Manager) webDir() string { return filepath.Join(m.stateDir, "web-service") }

func (m *Manager) settingsPath() string { return filepath.Join(m.webDir(), "settings.yml") }

func (m *Manager) secretPath() string { return filepath.Join(m.webDir(), "secret") }

func (m *Manager) torrcPath() string { return filepath.Join(m.webDir(), "torrc") }

func (m *Manager) buildCtx(dirName string) string { return filepath.Join(m.webDir(), "build", dirName) }

// Ensure converges the pipe: it refuses outright when docker is unavailable,
// writes the pinned service files (reusing the generated secret), and brings
// each service up — searxng first (digest-pinned, nothing to build), then
// each mini-image is built from the embedded assets if absent before its
// container is created. It is idempotent: containers already on the
// configured host port are left alone or started, ones published elsewhere
// are re-created, and existing images are never rebuilt.
func (m *Manager) Ensure(ctx context.Context) error {
	// (0) Fail closed before touching the filesystem. The daemon sentence
	// Available carries is the honest one API layers will pass through.
	if err := m.cli.Available(); err != nil {
		return fmt.Errorf("web pipe needs the docker daemon: %w", err)
	}

	// (1) Pinned service files. settings.yml and torrc are bind-mounted and
	// read by the container's own user (searxng, tor): under rootless docker
	// those users map outside the file owner, so they ship 0644 — exactly
	// what the proven probes used. The secret stays 0600.
	settings, err := m.SettingsYAML()
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(m.settingsPath(), []byte(settings), 0644); err != nil {
		return fmt.Errorf("write searxng settings: %w", err)
	}
	if err := fsutil.WriteFileAtomic(m.torrcPath(), []byte(pinnedTorrc), 0644); err != nil {
		return fmt.Errorf("write torrc: %w", err)
	}

	// (2) SearXNG first; then build-then-run for each mini-image, since a
	// missing local build tag can only mean "not built yet" — creating the
	// container first would make docker try (and fail) to pull it.
	if err := m.ensureContainer(ctx, m.searxngRun(), SearxngName, SearxngImage, 8080, m.ports.Searxng); err != nil {
		return err
	}
	if err := m.ensureImage(ctx, torImage(), "tor"); err != nil {
		return err
	}
	if err := m.ensureContainer(ctx, m.torRun(), TorName, torImage(), 9050, m.ports.Tor); err != nil {
		return err
	}
	if err := m.ensureImage(ctx, readerImage(), "reader"); err != nil {
		return err
	}
	return m.ensureContainer(ctx, m.readerRun(), ReaderName, readerImage(), 8081, m.ports.Reader)
}

// inspectProbe is the one container probe the manager issues: status, the
// image it was created from, plus the published-port spec (json of
// HostConfig.PortBindings, "null" when the container has no -p publish), so
// a single inspect answers all three convergence questions.
const inspectProbe = "{{.State.Status}}|{{.Config.Image}}|{{json .HostConfig.PortBindings}}"

// portBinding is one entry of HostConfig.PortBindings' json form, e.g.
// {"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"8888"}]}.
type portBinding struct {
	HostIp   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type portBindings map[string][]portBinding

// parseInspect splits an inspectProbe reply into the status word, the image
// it was created from, and the published-port spec (nil when nothing is
// published).
func parseInspect(out string) (string, string, portBindings, error) {
	status, rest, ok1 := strings.Cut(strings.TrimSpace(out), "|")
	image, rest, ok2 := strings.Cut(rest, "|")
	if status == "" || !ok1 || !ok2 {
		return "", "", nil, fmt.Errorf("unexpected inspect output %q", out)
	}
	if rest == "" || rest == "null" {
		return status, image, nil, nil
	}
	var pb portBindings
	if err := json.Unmarshal([]byte(rest), &pb); err != nil {
		return "", "", nil, fmt.Errorf("unexpected inspect output %q: %w", out, err)
	}
	return status, image, pb, nil
}

// publishedHost returns the host port published for containerPort, if any.
func publishedHost(pb portBindings, containerPort int) (string, bool) {
	bindings := pb[fmt.Sprintf("%d/tcp", containerPort)]
	if len(bindings) == 0 || bindings[0].HostPort == "" {
		return "", false
	}
	return bindings[0].HostPort, true
}

// ensureContainer converges one service on "running at the configured host
// port from the wanted image": live containers matching both are untouched,
// stopped ones matching are started, a missing one is created with the
// pinned run argv, and one whose published host port OR image differs is
// removed and re-created — publish and image are both baked in at create
// time, so no start can ever fix either. The image half is the tag-upgrade
// path: bumping WebImageTag (or the SearXNG digest pin) must actually
// replace containers, or a host keeps running the stale build forever (the
// asb1 reader shipped a broken extractor exactly this way). Only the CLI's
// own "no such object/container" answer counts as missing; any other
// inspect failure is returned, so the manager never creates a duplicate
// container behind the daemon's back.
func (m *Manager) ensureContainer(ctx context.Context, runArgs []string, name, wantImage string, containerPort, hostPort int) error {
	out, err := m.cli.Run(ctx, "inspect", "--format", inspectProbe, name)
	if err != nil {
		if !missingContainerReply(out) {
			return fmt.Errorf("inspect %s: %w", name, err)
		}
		if _, err := m.cli.Run(ctx, runArgs...); err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		return nil
	}
	status, image, pb, err := parseInspect(out)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", name, err)
	}
	gotPort, portOK := publishedHost(pb, containerPort)
	if !portOK || gotPort != strconv.Itoa(hostPort) || image != wantImage {
		if _, err := m.cli.Run(ctx, "rm", "-f", name); err != nil {
			return fmt.Errorf("remove stale %s (image %s, published port %s; want image %s, port %d): %w",
				name, quoteOrNone(image), portOrNone(gotPort), wantImage, hostPort, err)
		}
		if _, err := m.cli.Run(ctx, runArgs...); err != nil {
			return fmt.Errorf("recreate %s: %w", name, err)
		}
		return nil
	}
	if status == "running" {
		return nil
	}
	if _, err := m.cli.Run(ctx, "start", name); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	return nil
}

func quoteOrNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func portOrNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// ensureImage makes sure the mini-image image exists, building it from the
// embedded assets into <stateDir>/web-service/build/<dirName> when the
// images probe comes back empty.
func (m *Manager) ensureImage(ctx context.Context, image, dirName string) error {
	out, err := m.cli.Run(ctx, "images", "--format", "{{.Repository}}:{{.Tag}}", image)
	if err != nil {
		return fmt.Errorf("check image %s: %w", image, err)
	}
	if strings.TrimSpace(out) != "" {
		return nil
	}
	assets, err := buildContext(dirName)
	if err != nil {
		return err
	}
	for _, a := range assets {
		if err := fsutil.WriteFileAtomic(filepath.Join(m.buildCtx(dirName), a.name), a.data, 0644); err != nil {
			return fmt.Errorf("write build file %s: %w", a.name, err)
		}
	}
	if _, err := m.cli.Run(ctx, "build", "-t", image, m.buildCtx(dirName)); err != nil {
		return fmt.Errorf("build image %s: %w", image, err)
	}
	return nil
}

// Stop takes the pipe down: every running service gets a docker stop; absent
// or already-stopped ones are skipped. Only the CLI's own "no such
// object/container" answer counts as absent — any other inspect failure is
// collected and returned (joined) like a failed stop, so the caller learns
// the daemon refused to answer instead of being told everything came down.
func (m *Manager) Stop(ctx context.Context) error {
	var errs []error
	for _, name := range []string{SearxngName, TorName, ReaderName} {
		out, err := m.cli.Run(ctx, "inspect", "--format", inspectProbe, name)
		if err != nil {
			if !missingContainerReply(out) {
				errs = append(errs, fmt.Errorf("inspect %s: %w", name, err))
			}
			continue // missing (or unreachable, already reported): nothing to stop
		}
		status, _, _, err := parseInspect(out)
		if err != nil || status != "running" {
			continue // not running, or a reply we cannot read: leave it
		}
		if _, err := m.cli.Run(ctx, "stop", name); err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// Status reports the three services in a fixed order (SearXNG, Tor, reader)
// from one docker ps call; a service with no container gets a StateAbsent
// row instead of an invented state. The ps call doubles as the availability
// probe: with no daemon it fails with the CLI's honest complaint, wrapped so
// an API layer can detect it.
func (m *Manager) Status(ctx context.Context) ([]Service, error) {
	args := []string{"ps", "-a"}
	for _, name := range []string{SearxngName, TorName, ReaderName} {
		args = append(args, "--filter", "name="+name)
	}
	// The docker CLI expands \t inside a --format template (hostdocker's
	// imagesFormat carries the same literal backslash-t).
	args = append(args, "--format", "{{.Names}}\\t{{.State}}\\t{{.Image}}")

	out, err := m.cli.Run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("web pipe status: %w", err)
	}
	seen := map[string]Service{}
	for _, line := range splitRows(out) {
		name, rest, ok := strings.Cut(line, "\t")
		state, image, ok2 := strings.Cut(rest, "\t")
		if !ok || !ok2 {
			continue
		}
		switch name {
		case SearxngName, TorName, ReaderName:
			seen[name] = Service{Name: name, State: state, Image: image}
		}
	}
	services := make([]Service, 0, 3)
	for _, name := range []string{SearxngName, TorName, ReaderName} {
		if s, ok := seen[name]; ok {
			services = append(services, s)
		} else {
			services = append(services, Service{Name: name, State: StateAbsent})
		}
	}
	return services, nil
}

// pinnedSettings is the SearXNG config template: stock defaults, limiter off
// (the service is loopback-only), html+json output formats. %s is the
// secret_key.
const pinnedSettings = `use_default_settings: true
server:
  secret_key: "%s"
  limiter: false
search:
  formats:
    - html
    - json
`

// pinnedTorrc is the S0-proven torrc: a bare "SocksPort 9050" would bind
// loopback-only inside the container, so the explicit 0.0.0.0 bind plus the
// private-network accept and catch-all reject is mandatory; DataDirectory
// lives on the named volume so tor's state survives restarts.
const pinnedTorrc = `SocksPort 0.0.0.0:9050
SocksPolicy accept 172.16.0.0/12
SocksPolicy reject *
DataDirectory /var/lib/tor
SafeSocks 0
`

// SettingsYAML renders the pinned settings.yml, generating the secret_key
// once and reusing the persisted 0600 copy from then on.
func (m *Manager) SettingsYAML() (string, error) {
	secret, err := m.secretKey()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(pinnedSettings, secret), nil
}

func (m *Manager) secretKey() (string, error) {
	if data, err := os.ReadFile(m.secretPath()); err == nil {
		if key := strings.TrimSpace(string(data)); key != "" {
			return key, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read secret key: %w", err)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate secret key: %w", err)
	}
	key := hex.EncodeToString(buf)
	if err := fsutil.WriteFileAtomic(m.secretPath(), []byte(key), 0600); err != nil {
		return "", fmt.Errorf("persist secret key: %w", err)
	}
	return key, nil
}

// searxngRun is the pinned searxng create argv: no capabilities, no privilege
// escalation, read-only root with tmpfs for its cache and socket, and the
// settings bind-mounted read-only.
func (m *Manager) searxngRun() []string {
	return []string{
		"run", "-d", "--name", SearxngName,
		"--restart", "unless-stopped",
		"--memory", "512m",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--read-only",
		"--tmpfs", "/tmp", "--tmpfs", "/var/cache/searxng", "--tmpfs", "/run",
		"-v", m.settingsPath() + ":/etc/searxng/settings.yml:ro",
		"-p", fmt.Sprintf("127.0.0.1:%d:8080", m.ports.Searxng),
		SearxngImage,
	}
}

// torRun is the pinned tor argv. USER tor comes from the mini-image (the apk
// package ships that user); the named volume inherits its ownership.
func (m *Manager) torRun() []string {
	return []string{
		"run", "-d", "--name", TorName,
		"--restart", "unless-stopped",
		"--memory", "256m",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--read-only",
		"--tmpfs", "/tmp", "--tmpfs", "/run",
		"-v", m.torrcPath() + ":/etc/tor/torrc:ro",
		"-v", torDataVolume + ":/var/lib/tor",
		"-p", fmt.Sprintf("127.0.0.1:%d:9050", m.ports.Tor),
		torImage(),
	}
}

// readerRun is the pinned reader argv: same hardening, stateless, so it
// carries no volumes at all.
func (m *Manager) readerRun() []string {
	return []string{
		"run", "-d", "--name", ReaderName,
		"--restart", "unless-stopped",
		"--memory", "384m",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--read-only",
		"--tmpfs", "/tmp", "--tmpfs", "/run",
		"-p", fmt.Sprintf("127.0.0.1:%d:8081", m.ports.Reader),
		readerImage(),
	}
}

// missingContainerReply recognizes the CLI's own "that container does not
// exist" wording (inspect says "No such object", older CLIs say "No such
// container").
func missingContainerReply(out string) bool {
	low := strings.ToLower(out)
	return strings.Contains(low, "no such object") || strings.Contains(low, "no such container")
}

// splitRows splits a docker --format table into lines.
func splitRows(out string) []string {
	out = strings.TrimRight(out, "\r\n")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}
