package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// addonImage is the Docker add-on test image. alpine:3.20 is ~8 MB, so even
// a first host-side pull from Docker Hub and the guest-side pull through
// guestfwd stay far inside the generous timeouts below. A re-pull of an
// image the host already has is fine — the scenario's point is that the
// pull route, the boot-time registry sync and the offline guest run all
// work end to end, not that bytes cross the wire.
const addonImage = "alpine:3.20"

const (
	// hostPullTimeout bounds POST /api/server/docker/pull: the first pull
	// on a fresh host pays for the Docker Hub download.
	hostPullTimeout = 15 * time.Minute
	// guestDockerRunTimeout bounds the FIRST `docker run` inside the VM: it
	// cold-starts the guest dockerd and pulls the image from the sandbox's
	// local registry through guestfwd (10.0.2.100:5000), with no internet.
	guestDockerRunTimeout = 10 * time.Minute
)

// TestDockerAddonEndToEnd proves the Docker add-on's full offline path. It
// first runs a server-side pull job for addonImage — with no daemon on the
// host the job itself fails with the docker CLI's honest complaint, which
// is the scenario's failure mode (no skip-guard: this host runs rootless
// docker). Then it creates a model-only sandbox with the add-on selecting
// that image: the create job's boot sync tags+pushes it into the slot's
// local OCI registry. Inside the guest, `docker run` must succeed with no
// internet at all: the golden image's docker wrapper rewrites the bare name
// to 10.0.2.100:5000 and the guest daemon resolves it through the QEMU
// guestfwd tunnel, so a successful run proves the whole chain.
func TestDockerAddonEndToEnd(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)

	// The pull route end to end: valid name -> server-wide job -> done.
	j := postJob(t, "/api/server/docker/pull", map[string]any{"image": addonImage})
	if done := waitJob(t, j.ID, hostPullTimeout); done.Status != "done" {
		t.Fatalf("pull %s = %+v\nlogs:\n%s", addonImage, done, strings.Join(done.Logs, "\n"))
	}
	t.Logf("host pull of %s done", addonImage)

	sb, cj := createSandboxWithJob(t, sandboxOptions{
		Name: "Docker Addon E2E", Agent: "opencode", Memory: "4G", NetworkMode: "model-only",
		Addons: map[string]sandbox.Addon{"docker": {Enabled: true, Images: []string{addonImage}}},
	})
	if done := waitJob(t, cj.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("create with docker add-on = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}
	// The create response must echo the persisted per-sandbox selection.
	if addon, ok := sb.Settings.Addons["docker"]; !ok || !addon.Enabled || len(addon.Images) != 1 || addon.Images[0] != addonImage {
		t.Fatalf("sandbox settings addons = %+v, want docker enabled with [%s]", sb.Settings.Addons, addonImage)
	}

	r := guestRunner(t, sb)
	// The decisive offline proof: model-only has no internet, so this run
	// can only succeed through the wrapper rewrite and the local registry.
	out := guestExecTimeout(t, r, "agent", "docker run --rm "+addonImage+" echo offline-ok", guestDockerRunTimeout)
	if !strings.Contains(out, "offline-ok") {
		t.Fatalf("docker run --rm %s echo offline-ok = %q, want it to contain offline-ok", addonImage, out)
	}
	imgs := guestExec(t, r, "agent", "docker images --format '{{.Repository}}:{{.Tag}}'")
	if !strings.Contains(imgs, "10.0.2.100:5000/"+addonImage) {
		t.Fatalf("guest docker images = %q, want a row for 10.0.2.100:5000/%s", imgs, addonImage)
	}
	t.Logf("%s ran inside the model-only guest; its image resolves as 10.0.2.100:5000/%s (host mirror port %d)",
		addonImage, addonImage, sb.Ports.Registry)

	stopSandbox(t, sb.ID)
}
