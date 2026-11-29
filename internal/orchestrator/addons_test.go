package orchestrator

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// stubAddonSync swaps the docker registry-sync seam for a recorder that logs
// "<image>@<registryPort>" per call and returns syncErr (when non-nil). No
// unit test ever execs the real docker CLI.
func stubAddonSync(t *testing.T, calls *[]string, syncErr error) {
	t.Helper()
	old := syncToRegistry
	t.Cleanup(func() { syncToRegistry = old })
	syncToRegistry = func(_ context.Context, image string, port int, _ func(string)) error {
		*calls = append(*calls, image+"@"+strconv.Itoa(port))
		return syncErr
	}
}

func addonSandbox(images ...string) *sandbox.Sandbox {
	return &sandbox.Sandbox{ID: "inst-1", Settings: sandbox.Settings{
		Addons: map[string]sandbox.Addon{"docker": {Enabled: true, Images: images}},
	}}
}

// TestSyncAddonsStagesImages: enabled plus images calls the seam once per
// image, in order, with the slot's registry port; names already tagged for a
// loopback registry are skipped (mirrors of an earlier sync).
func TestSyncAddonsStagesImages(t *testing.T) {
	var calls []string
	stubAddonSync(t, &calls, nil)
	sb := addonSandbox("alpine:3.20", "127.0.0.1:5040/already-pushed:1", "golang:1.22")
	if err := SyncAddonsForBoot(sb, sandbox.PortsForSlot(4), nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"alpine:3.20@5040", "golang:1.22@5040"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("seam calls = %q, want %q", calls, want)
	}
}

// TestSyncAddonsNoOps: absent, disabled or empty add-on configs never reach
// the docker seam.
func TestSyncAddonsNoOps(t *testing.T) {
	var calls []string
	stubAddonSync(t, &calls, errors.New("seam must not be called"))
	cases := map[string]map[string]sandbox.Addon{
		"absent":          nil,
		"other add-on":    {"podman": {Enabled: true, Images: []string{"quay.io/x:1"}}},
		"disabled":        {"docker": {}},
		"off with images": {"docker": {Images: []string{"alpine:3.20"}}},
		"on no images":    {"docker": {Enabled: true}},
	}
	for name, addons := range cases {
		sb := &sandbox.Sandbox{ID: "inst-1", Settings: sandbox.Settings{Addons: addons}}
		if err := SyncAddonsForBoot(sb, sandbox.PortsForSlot(0), nil); err != nil {
			t.Errorf("%s: SyncAddonsForBoot error = %v, want nil", name, err)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("seam called for no-op configs: %q", calls)
	}
}

// TestSyncAddonsMissingImageHint: a docker CLI complaint containing "No such
// image" (any case) or "not found" gains the honest pull-it-here hint and
// still names the image, while wrapping the original error.
func TestSyncAddonsMissingImageHint(t *testing.T) {
	for _, complaint := range []string{
		"docker push 127.0.0.1:5000/alpine:3.20: Error response from daemon: NO SUCH IMAGE: alpine:3.20",
		"docker tag alpine:3.20 127.0.0.1:5000/alpine:3.20: image not found",
	} {
		boom := errors.New(complaint)
		var calls []string
		stubAddonSync(t, &calls, boom)
		err := SyncAddonsForBoot(addonSandbox("alpine:3.20"), sandbox.PortsForSlot(0), nil)
		if err == nil || !errors.Is(err, boom) {
			t.Fatalf("error = %v, want the seam error wrapped", err)
		}
		if !strings.Contains(err.Error(), "alpine:3.20") || !strings.Contains(err.Error(), "pull it on This server first") {
			t.Errorf("error = %q, want the image name plus the pull-here hint", err)
		}
	}
}

// TestSyncAddonsOtherErrorStaysHonest: unrelated docker failures are wrapped
// with the image name but never pretend the image is missing.
func TestSyncAddonsOtherErrorStaysHonest(t *testing.T) {
	boom := errors.New("docker daemon vanished mid-push")
	var calls []string
	stubAddonSync(t, &calls, boom)
	err := SyncAddonsForBoot(addonSandbox("alpine:3.20"), sandbox.PortsForSlot(0), nil)
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("error = %v, want the seam error wrapped", err)
	}
	if !strings.Contains(err.Error(), "alpine:3.20") {
		t.Errorf("error = %q, want it to name the image", err)
	}
	if strings.Contains(err.Error(), "pull it on This server first") {
		t.Errorf("error = %q, want no missing-image hint for an unrelated failure", err)
	}
}

// TestRunStagesAddonsBetweenNetworkAndAgent: the sync step rides the boot
// tail — after the network hook, immediately before StartAgent — with the
// instance's own registry port (slot math: slot 0 → 5000).
func TestRunStagesAddonsBetweenNetworkAndAgent(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var seq []string
	oldEnv := configureVMEnv
	t.Cleanup(func() { configureVMEnv = oldEnv })
	configureVMEnv = func(r guest.Runner, restrict string) error {
		seq = append(seq, "env")
		return oldEnv(r, restrict)
	}
	oldSync := syncToRegistry
	t.Cleanup(func() { syncToRegistry = oldSync })
	syncToRegistry = func(_ context.Context, image string, port int, _ func(string)) error {
		seq = append(seq, "sync:"+image+"@"+strconv.Itoa(port))
		return nil
	}
	st.Network = func(guest.Runner) error { seq = append(seq, "network"); return nil }
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error {
		seq = append(seq, "agent")
		return nil
	}
	sb := addonSandbox("alpine:3.20")
	sb.Ports = st.Ports
	if err := Run(sb, st); err != nil {
		t.Fatal(err)
	}
	want := []string{"env", "network", "sync:alpine:3.20@5000", "agent"}
	if !reflect.DeepEqual(seq, want) {
		t.Fatalf("boot order = %q, want %q", seq, want)
	}
}

// TestRunSkipsAddonsOnAgentlessTempBoots: backup/restore/golden-rebuild temp
// boots set StartAgent=nil on purpose; they must never pay for — or fail on —
// add-on sync, while the rest of the agentless pipeline still completes.
func TestRunSkipsAddonsOnAgentlessTempBoots(t *testing.T) {
	_, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	var calls []string
	stubAddonSync(t, &calls, errors.New("sync seam must not run on an agentless boot"))
	st.Network = func(guest.Runner) error { return nil }
	st.StartAgent = nil
	if err := Run(addonSandbox("alpine:3.20", "golang:1.22"), st); err != nil {
		t.Fatalf("agentless temp boot failed: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("agentless temp boot synced add-on images: %q", calls)
	}
	if s.qemu != 1 || s.ssh != 1 || s.mount != 1 || s.env != 1 || s.agent != 0 {
		t.Fatalf("agentless boot pipeline incomplete: %+v", s)
	}
}

// TestRunStopsAllWhenAddonSyncHangs: a wedged docker daemon must not wedge
// bootMu — the appliance's single boot-serialization point — forever. The
// seam ignores the per-image deadline entirely (the worst case: a docker
// push stuck in a syscall that never returns), so the wrapper's own bound
// must fire: the honest "docker image sync timed out" error, Run unwinds
// through StopAll, and StartAgent never runs.
func TestRunStopsAllWhenAddonSyncHangs(t *testing.T) {
	p, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)

	oldTimeout := addonSyncTimeout
	t.Cleanup(func() { addonSyncTimeout = oldTimeout })
	addonSyncTimeout = 40 * time.Millisecond

	// The seam blocks on a channel nothing closes until the test cleanup, so
	// it is provably still hung when the bound fires (and never leaks past
	// the test).
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	oldSync := syncToRegistry
	t.Cleanup(func() { syncToRegistry = oldSync })
	syncToRegistry = func(_ context.Context, _ string, _ int, _ func(string)) error {
		<-release
		return nil
	}

	st.Network = func(guest.Runner) error { return nil }
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error {
		s.agent++
		return nil
	}
	var logs []string
	st.Logf = func(line string) { logs = append(logs, line) }

	err := Run(addonSandbox("alpine:3.20"), st)
	if err == nil {
		t.Fatal("Run with a hung sync seam = nil, want the timeout error")
	}
	if !strings.Contains(err.Error(), "docker image sync timed out for alpine:3.20") {
		t.Errorf("Run error = %q, want the honest per-image timeout message", err)
	}
	if s.agent != 0 {
		t.Errorf("StartAgent ran %d times despite the timed-out sync", s.agent)
	}
	for name, path := range map[string]string{
		"virtiofsd": p.VirtiofsdPID, "haproxy": p.HAProxyPID,
		"registry": p.RegistryPID, "qemu": p.QEMUPID,
	} {
		if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s pidfile %s survived the sync-timeout unwind (stat error %v)", name, path, statErr)
		}
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "Stopping virtiofsd...") || !strings.Contains(joined, "Stopping qemu...") {
		t.Errorf("sync timeout did not unwind through StopAll: %q", joined)
	}
}

// TestRunStopsAllWhenAddonSyncFails: a missing host image must not leave a
// half-booted sandbox — StopAll unwinds every stubbed daemon (their pidfiles
// are gone and the stops were logged) before Run returns the wrapped hint,
// and StartAgent never runs.
func TestRunStopsAllWhenAddonSyncFails(t *testing.T) {
	p, st := testState(t, true)
	var s seamState
	stubRunSeams(t, &s)
	boom := errors.New("docker tag alpine:3.20 127.0.0.1:5000/alpine:3.20: Error response from daemon: No such image: alpine:3.20")
	stubAddonSync(t, &[]string{}, boom)
	var logs []string
	st.Logf = func(line string) { logs = append(logs, line) }
	st.Network = func(guest.Runner) error { return nil }
	st.StartAgent = func(guest.Runner, sandbox.Ports, *sandbox.Env) error {
		s.agent++
		return nil
	}

	err := Run(addonSandbox("alpine:3.20"), st)
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("Run error = %v, want the seam error wrapped", err)
	}
	if !strings.Contains(err.Error(), "pull it on This server first") {
		t.Errorf("Run error = %q, want the pull-here hint", err)
	}
	if s.agent != 0 {
		t.Errorf("StartAgent ran %d times despite the sync failure", s.agent)
	}
	for name, path := range map[string]string{
		"virtiofsd": p.VirtiofsdPID, "haproxy": p.HAProxyPID,
		"registry": p.RegistryPID, "qemu": p.QEMUPID,
	} {
		if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s pidfile %s survived the sync-failure unwind (stat error %v)", name, path, statErr)
		}
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "Stopping virtiofsd...") || !strings.Contains(joined, "Stopping qemu...") {
		t.Errorf("sync failure did not unwind through StopAll: %q", joined)
	}
}
