// Package hostdocker wraps the host docker CLI for the Docker add-on: the
// image catalog for the web API, pulls, and syncing images into a local
// per-sandbox OCI registry. It ports the bash sync_docker (lines 2705-2733)
// with exact argv vectors, never through a shell.
package hostdocker

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

// Image is one host docker image; Name is "repo:tag".
type Image struct {
	Name string
	Size string
}

// cliRun is the exec seam for every docker call; it returns the combined
// stdout/stderr of the process. Tests and callers may substitute a fake.
var cliRun = func(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Available reports whether a docker CLI and a reachable daemon exist. The
// probe is `docker info -f json`, and the ANSWER is the verdict, not just
// the exit code: the CLI prints a full JSON skeleton even with the daemon
// down (proved live on 29.x — empty ID/ServerVersion on stdout). A run
// only counts as available when the document carries the engine's own
// stamp (ServerVersion/ID) and no embedded Errors; ClientInfo.Version is
// the CLI's stamp and is never trusted here.
func Available() error {
	out, err := cliRun(context.Background(), "docker", "info", "-f", "json")
	if err != nil {
		return cliError("the local docker daemon is not reachable", out, err)
	}
	var answer struct {
		ID            string   `json:"ID"`
		ServerVersion string   `json:"ServerVersion"`
		Errors        []string `json:"Errors"`
	}
	if uerr := json.Unmarshal([]byte(strings.TrimSpace(out)), &answer); uerr != nil {
		return cliError("the local docker daemon did not answer the info probe", out, uerr)
	}
	if answer.ServerVersion == "" || answer.ID == "" || len(answer.Errors) > 0 {
		return cliError("the local docker daemon is not reachable", out,
			fmt.Errorf("docker info answered without a server: %s", strings.Join(answer.Errors, "; ")))
	}
	return nil
}

// Run performs one arbitrary docker CLI call and returns the process's
// combined stdout/stderr. It is the exported seam internal/webservices drives
// (inspect/run/start/build); failures are wrapped cliError-style as
// "run: docker <args>: <cli message> (<err>)" so the daemon's own complaint
// survives and the exec error stays visible to errors.Is.
func Run(ctx context.Context, args ...string) (string, error) {
	out, err := cliRun(ctx, "docker", args...)
	if err != nil {
		return out, cliError("run: docker "+strings.Join(args, " "), out, err)
	}
	return out, nil
}

// The docker CLI expands \t inside a --format template, so the argument
// carries a literal backslash-t.
const imagesFormat = "{{.Repository}}:{{.Tag}}\\t{{.Size}}"

// Catalog lists host images sorted by name, skipping the local registry
// mirrors (the 127.0.0.1 grep at bash line 2721) and <none> rows.
func Catalog() ([]Image, error) {
	out, err := cliRun(context.Background(), "docker", "images", "--format", imagesFormat)
	if err != nil {
		return nil, cliError("docker images", out, err)
	}
	var images []Image
	for _, line := range splitLines(out) {
		name, size, _ := strings.Cut(line, "\t")
		if isRegistryMirror(name) || strings.Contains(name, "<none>") {
			continue
		}
		images = append(images, Image{Name: name, Size: size})
	}
	sort.Slice(images, func(i, j int) bool { return images[i].Name < images[j].Name })
	return images, nil
}

// isRegistryMirror matches names pushed to the loopback registries, which
// appear as 127.0.0.1:<port>/repo:tag (the shape bash line 2721 greps out).
// Deliberately narrowed from bash's bare `grep 127.0.0.1` (anywhere in the
// line) to a prefix match, so an unrelated repo that merely mentions the
// loopback host mid-name is not mistaken for a mirror.
func isRegistryMirror(name string) bool {
	return strings.HasPrefix(name, "127.0.0.1:") || strings.HasPrefix(name, "127.0.0.1/")
}

// Pull fetches image and, once the call finishes, hands logf (when non-nil)
// every combined stdout/stderr line: delivery is post-completion, not
// streaming, because the CLI output is collected with CombinedOutput.
func Pull(ctx context.Context, image string, logf func(string)) error {
	if err := ValidImageName(image); err != nil {
		return err
	}
	out, err := runLogged(ctx, logf, "pull", image)
	if err != nil {
		return cliError("docker pull "+image, out, err)
	}
	return nil
}

// SyncToRegistry retags image for the local registry on registryPort and
// pushes it, exactly the two calls sync_docker makes (bash lines 2730-2732).
func SyncToRegistry(ctx context.Context, image string, registryPort int, logf func(string)) error {
	if err := ValidImageName(image); err != nil {
		return err
	}
	target := fmt.Sprintf("127.0.0.1:%d/%s", registryPort, image)
	out, err := runLogged(ctx, logf, "tag", image, target)
	if err != nil {
		return cliError("docker tag "+target, out, err)
	}
	out, err = runLogged(ctx, logf, "push", target)
	if err != nil {
		return cliError("docker push "+target, out, err)
	}
	return nil
}

var imageNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*(:[A-Za-z0-9._-]+)?$`)

// ValidImageName guards a name before it reaches the docker CLI: the
// character set above, no . or .. path components, and no leading dash that
// would read back as a flag.
func ValidImageName(s string) error {
	if !imageNameRE.MatchString(s) {
		return fmt.Errorf("invalid image name %q", s)
	}
	if strings.HasPrefix(s, "-") {
		return fmt.Errorf("invalid image name %q: must not start with '-'", s)
	}
	for _, component := range strings.Split(s, "/") {
		if component == "." || component == ".." {
			return fmt.Errorf("invalid image name %q: component %q", s, component)
		}
	}
	return nil
}

// runLogged performs one docker call and hands logf (when non-nil) each
// combined output line, whether the call succeeded or failed.
func runLogged(ctx context.Context, logf func(string), args ...string) (string, error) {
	out, err := cliRun(ctx, "docker", args...)
	if logf != nil {
		for _, line := range splitLines(out) {
			logf(line)
		}
	}
	return out, err
}

// cliError wraps a failed docker call and keeps the CLI's own message, the
// way sync_docker echoes the daemon's complaint instead of a bare exit code.
func cliError(action, out string, err error) error {
	if msg := strings.TrimSpace(out); msg != "" {
		return fmt.Errorf("%s: %s (%w)", action, msg, err)
	}
	return fmt.Errorf("%s: %w", action, err)
}

func splitLines(out string) []string {
	out = strings.TrimRight(out, "\r\n")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}
