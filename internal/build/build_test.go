package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
)

const goodSerial = "+ echo agent-sandbox-provision-ok > /dev/console\r\n" +
	"agent-sandbox-provision-ok\r\n" +
	"AS-HERMES-VERSION 1.2.3   \r\n"

func writeSerial(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckMarkersOk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build-serial.log")
	writeSerial(t, path, goodSerial)
	version, err := CheckMarkers(path)
	if err != nil {
		t.Fatalf("CheckMarkers: %v", err)
	}
	if version != "1.2.3" {
		t.Errorf("version = %q, want %q (CR and trailing spaces must be stripped)", version, "1.2.3")
	}
}

func TestCheckMarkersProvisionIndentedIsNotEnough(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build-serial.log")
	writeSerial(t, path, "  agent-sandbox-provision-ok\nAS-HERMES-VERSION 1.2.3\n")
	if _, err := CheckMarkers(path); !errors.Is(err, ErrNoProvisionMarker) {
		t.Fatalf("err = %v, want ErrNoProvisionMarker", err)
	}
}

func TestCheckMarkersNoHermes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build-serial.log")
	writeSerial(t, path, "agent-sandbox-provision-ok\n")
	if _, err := CheckMarkers(path); !errors.Is(err, ErrNoHermesVersion) {
		t.Fatalf("err = %v, want ErrNoHermesVersion", err)
	}
}

func TestCheckMarkersUsesLastHermesVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build-serial.log")
	writeSerial(t, path, "agent-sandbox-provision-ok\n"+
		"AS-HERMES-VERSION 0.1.0\r\n"+
		"+ echo AS-HERMES-VERSION 0.2.0\n"+
		"AS-HERMES-VERSION 9.8.7  \n")
	version, err := CheckMarkers(path)
	if err != nil {
		t.Fatalf("CheckMarkers: %v", err)
	}
	if version != "9.8.7" {
		t.Errorf("version = %q, want the last console marker %q", version, "9.8.7")
	}
}

func assertNoSerialLog(t *testing.T, err error, path string) {
	t.Helper()
	if !errors.Is(err, ErrNoSerialLog) {
		t.Fatalf("err = %v, want ErrNoSerialLog", err)
	}
	if errors.Is(err, ErrBuildTimeout) {
		t.Error("missing/unreadable serial log must not be misclassified as ErrBuildTimeout")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("error %q does not name the serial log %q", err, path)
	}
}

func TestCheckMarkersNoSerialLog(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "build-serial.log")
		_, err := CheckMarkers(path)
		assertNoSerialLog(t, err, path)
	})
	t.Run("unreadable", func(t *testing.T) {
		path := t.TempDir() // a directory cannot be read as a console log
		_, err := CheckMarkers(path)
		assertNoSerialLog(t, err, path)
	})
}

type goldenCall struct {
	dir  string
	name string
	args []string
}

type goldenFixture struct {
	stateDir string
	cfg      *config.ServerConfig
	base     string
	golden   string
	serial   string
	userData string
	metaData string
	iso      string
	stamp    string
	pflash   []string
	logs     []string
	calls    []goldenCall
}

// newGoldenFixture stubs every host interaction so a golden build is hermetic.
// qemu-img is stubbed through Exec; qemu itself is supplied by the caller.
func newGoldenFixture(t *testing.T, qemu func(context.Context, string, string, ...string) (string, error)) *goldenFixture {
	t.Helper()
	dir := t.TempDir()
	f := &goldenFixture{
		stateDir: dir,
		base:     filepath.Join(dir, "vm-base-image.qcow2"),
		golden:   filepath.Join(dir, "vm-golden-image.qcow2"),
		serial:   filepath.Join(dir, "build-serial.log"),
		userData: filepath.Join(dir, "user-data"),
		metaData: filepath.Join(dir, "meta-data"),
		iso:      filepath.Join(dir, "seed.iso"),
		stamp:    filepath.Join(dir, "vm-image.stamp"),
		cfg: &config.ServerConfig{
			Accel:          "kvm",
			OpenCodePin:    "2.2.7",
			OpenCodeTarget: "cli-linux-x64",
			HermesWebuiPin: "v0.52.735",
			BuildTimeout:   2400,
		},
	}

	// Stale artefacts from a previous build, all of which the clean step must
	// remove except the (expensive) base image.
	for _, path := range []string{f.golden, f.serial, f.userData, f.metaData, f.iso, f.stamp,
		filepath.Join(dir, "OVMF_CODE.fd"), filepath.Join(dir, "OVMF_VARS.fd")} {
		writeSerial(t, path, "stale")
	}
	writeSerial(t, f.base, "QFI\xfbbase") // DownloadBase skips an existing file.

	// A complete key pair keeps EnsureSSHKey from shelling out to ssh-keygen.
	writeSerial(t, filepath.Join(dir, sshKeyName), "private")
	writeSerial(t, filepath.Join(dir, sshKeyName+".pub"), "ssh-ed25519 AAAATEST go-key\n")

	caDir := t.TempDir()
	writeSerial(t, filepath.Join(caDir, "test.crt"), "-----BEGIN CERTIFICATE-----\nZm9v\n-----END CERTIFICATE-----\n")

	// The build validates pflash paths with os.Stat after the clean step, so
	// the firmware files must live outside stateDir (which the clean empties).
	firmwareDir := t.TempDir()
	codePath := filepath.Join(firmwareDir, ovmfCodeName)
	varsPath := filepath.Join(firmwareDir, ovmfVarsName)
	writeSerial(t, codePath, "firmware code")
	writeSerial(t, varsPath, "firmware vars")
	f.pflash = []string{
		"-drive", "if=pflash,format=raw,readonly=on,file=" + codePath,
		"-drive", "if=pflash,format=raw,file=" + varsPath,
	}

	prevPrereqs, prevSeed, prevExec, prevCA := checkPrereqs, buildSeedISO, Exec, customCADir
	checkPrereqs = func() []PrereqCheck {
		return []PrereqCheck{{Name: "docker", Help: "advisory", OK: false, Advisory: true}}
	}
	buildSeedISO = func(userData, metaData, iso string) error {
		for _, path := range []string{userData, metaData} {
			if _, err := os.Stat(path); err != nil {
				t.Errorf("seed ISO called before %s was written: %v", path, err)
			}
		}
		return os.WriteFile(iso, []byte("iso"), 0600)
	}
	Exec = func(ctx context.Context, dir, name string, args ...string) (string, error) {
		f.calls = append(f.calls, goldenCall{dir, name, append([]string(nil), args...)})
		switch name {
		case "qemu-img":
			return "", os.WriteFile(f.golden, []byte("qcow2"), 0600)
		case "qemu-system-x86_64":
			return qemu(ctx, dir, name, args...)
		default:
			t.Errorf("unexpected Exec(%q)", name)
			return "", fmt.Errorf("unexpected exec %s", name)
		}
	}
	customCADir = caDir
	t.Cleanup(func() {
		checkPrereqs, buildSeedISO, Exec, customCADir = prevPrereqs, prevSeed, prevExec, prevCA
	})
	return f
}

func (f *goldenFixture) logf(s string) { f.logs = append(f.logs, s) }

// qemuWithSerial is a successful qemu stub that writes a fake serial console
// log in its working directory (the state dir).
func qemuWithSerial(serial string) func(context.Context, string, string, ...string) (string, error) {
	return func(_ context.Context, dir, _ string, _ ...string) (string, error) {
		return "", os.WriteFile(filepath.Join(dir, "build-serial.log"), []byte(serial), 0600)
	}
}

func (f *goldenFixture) command(name string) (goldenCall, bool) {
	for _, call := range f.calls {
		if call.name == name {
			return call, true
		}
	}
	return goldenCall{}, false
}

func TestBuildGoldenTimeoutDeletesImage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	f := newGoldenFixture(t, func(ctx context.Context, _, _ string, _ ...string) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
			return "", nil
		}
	})

	start := time.Now()
	err := BuildGolden(ctx, f.cfg, f.stateDir, f.logf, nil, f.pflash)
	if !errors.Is(err, ErrBuildTimeout) {
		t.Fatalf("err = %v, want ErrBuildTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("build took %s; the boot context should stop it near 100ms", elapsed)
	}
	if _, statErr := os.Stat(f.golden); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("golden image survived a timed-out build: %v", statErr)
	}
	if _, statErr := os.Stat(f.stamp); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stamp written after a timed-out build: %v", statErr)
	}
}

// TestBuildGoldenFailureKeepsPreviousImage: a failed rebuild must leave the
// last good golden image usable for the sandboxes that still point at it.
func TestBuildGoldenFailureKeepsPreviousImage(t *testing.T) {
	f := newGoldenFixture(t, qemuWithSerial("cloud-init: Failed to run module\n"))
	previous := []byte{'Q', 'F', 'I', 0xfb, ' ', 'o', 'l', 'd'}
	if err := os.WriteFile(f.golden, previous, 0600); err != nil {
		t.Fatal(err)
	}
	if err := WriteStamp(f.stateDir, Stamp{Builder: "go", Hermes: "1.2.3"}); err != nil {
		t.Fatal(err)
	}

	err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash)
	if !errors.Is(err, ErrNoProvisionMarker) {
		t.Fatalf("err = %v, want ErrNoProvisionMarker", err)
	}
	got, readErr := os.ReadFile(f.golden)
	if readErr != nil || !bytes.Equal(got, previous) {
		t.Fatalf("previous golden image was lost: got %q, err %v", got, readErr)
	}
	if _, statErr := os.Stat(f.golden + ".previous"); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stashed previous image survived the failure: %v", statErr)
	}
	restored, err := ReadStamp(f.stateDir)
	if err != nil || !restored.BuiltByGo() || restored.Hermes != "1.2.3" {
		t.Errorf("previous stamp was lost: %+v, %v", restored, err)
	}
}

func TestBuildGoldenNoMarkerDeletesImage(t *testing.T) {
	f := newGoldenFixture(t, qemuWithSerial("cloud-init: Failed to run module\n"))

	err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash)
	if !errors.Is(err, ErrNoProvisionMarker) {
		t.Fatalf("err = %v, want ErrNoProvisionMarker", err)
	}
	if _, statErr := os.Stat(f.golden); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("golden image survived a failed provision: %v", statErr)
	}
	if _, statErr := os.Stat(f.stamp); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stamp written after failed provision: %v", statErr)
	}
}

func TestBuildGoldenNoSerialLogDeletesImage(t *testing.T) {
	// qemu exits cleanly but leaves no console log behind. That is a failed
	// provision, not a boot timeout.
	f := newGoldenFixture(t, func(context.Context, string, string, ...string) (string, error) {
		return "", nil
	})

	err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash)
	assertNoSerialLog(t, err, f.serial)
	if _, statErr := os.Stat(f.golden); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("golden image survived a build with no serial log: %v", statErr)
	}
	if _, statErr := os.Stat(f.stamp); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stamp written after a build with no serial log: %v", statErr)
	}
}

func TestBuildGoldenWritesStamp(t *testing.T) {
	f := newGoldenFixture(t, qemuWithSerial(goodSerial))

	if err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash); err != nil {
		t.Fatalf("BuildGolden: %v", err)
	}
	stamp, err := ReadStamp(f.stateDir)
	if err != nil {
		t.Fatalf("ReadStamp: %v", err)
	}
	if !stamp.BuiltByGo() || !stamp.HasHermes() {
		t.Errorf("stamp = %+v, want builder=go and a Hermes version", stamp)
	}
	if stamp.Hermes != "1.2.3" {
		t.Errorf("Hermes = %q, want 1.2.3", stamp.Hermes)
	}
	if stamp.OpenCode != "cli-linux-x64 2.2.7" {
		t.Errorf("OpenCode = %q, want %q", stamp.OpenCode, "cli-linux-x64 2.2.7")
	}
	if stamp.HermesWebui != "v0.52.735" {
		t.Errorf("HermesWebui = %q, want v0.52.735", stamp.HermesWebui)
	}
	if stamp.BaseImage != BaseImageURL {
		t.Errorf("BaseImage = %q, want %q", stamp.BaseImage, BaseImageURL)
	}
	if _, err := time.Parse(time.RFC3339, stamp.Built); err != nil {
		t.Errorf("Built = %q, want RFC3339: %v", stamp.Built, err)
	}

	joined := strings.Join(f.logs, "\n")
	var password string
	for _, line := range f.logs {
		if strings.HasPrefix(line, "Root pass  : ") {
			if password != "" {
				t.Errorf("root password logged more than once")
			}
			password = strings.TrimPrefix(line, "Root pass  : ")
		}
	}
	if password == "" {
		t.Fatal("root password was never logged")
	}
	if strings.Count(joined, password) != 1 {
		t.Errorf("root password appears %d times in the log, want exactly once", strings.Count(joined, password))
	}
	if !strings.Contains(joined, "(SSH is key-only; this is for the serial console only)") {
		t.Error("missing the bash serial-console explanation")
	}
}

func TestBuildGoldenCleanStopsFirstAndKeepsBase(t *testing.T) {
	stoppedWithGolden := false
	f := newGoldenFixture(t, func(_ context.Context, dir, _ string, _ ...string) (string, error) {
		if _, err := os.Stat(filepath.Join(dir, stampFile)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stale stamp survived the clean step")
		}
		return "", os.WriteFile(filepath.Join(dir, serialLogName), []byte(goodSerial), 0600)
	})
	stopAll := func() error {
		_, err := os.Stat(f.golden)
		stoppedWithGolden = err == nil
		return nil
	}

	if err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, stopAll, f.pflash); err != nil {
		t.Fatalf("BuildGolden: %v", err)
	}
	if !stoppedWithGolden {
		t.Error("stopAll was not called before the clean step deleted artefacts")
	}
	if _, err := os.Stat(f.base); err != nil {
		t.Errorf("clean step removed the base image: %v", err)
	}
	for _, name := range []string{"seed.iso", "user-data", "meta-data"} {
		if _, err := os.Stat(filepath.Join(f.stateDir, name)); err != nil {
			t.Errorf("%s missing after a successful build: %v", name, err)
		}
	}
	// Firmware copies are supplied by the caller through pflash, so the build
	// clean step removes them and does not regenerate them.
	for _, name := range []string{"OVMF_CODE.fd", "OVMF_VARS.fd"} {
		if _, err := os.Stat(filepath.Join(f.stateDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived the clean step: %v", name, err)
		}
	}
}

func TestBuildGoldenQEMUArgs(t *testing.T) {
	f := newGoldenFixture(t, qemuWithSerial(goodSerial))
	f.cfg.Accel = "tcg" // TCG must use -cpu max, like the bash script.

	if err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash); err != nil {
		t.Fatalf("BuildGolden: %v", err)
	}
	call, ok := f.command("qemu-system-x86_64")
	if !ok {
		t.Fatal("qemu was never started")
	}
	if call.dir != f.stateDir {
		t.Errorf("qemu cwd = %q, want %q", call.dir, f.stateDir)
	}
	for _, want := range []string{"-accel", "tcg", "-cpu", "max", "-display", "none",
		"-monitor", "none", "-no-reboot", "-device", "virtio-net-pci,netdev=net0",
		"-netdev", "user,id=net0,restrict=off,hostfwd=tcp:127.0.0.1:2222-:22",
		"-drive", "file=" + f.golden + ",if=virtio,format=qcow2",
		"-drive", "file=" + f.iso + ",format=raw"} {
		if !contains(call.args, want) {
			t.Errorf("qemu argv missing %q: %v", want, call.args)
		}
	}
	if !containsPair(call.args, "-serial", "file:"+f.serial) {
		t.Errorf("qemu argv missing -serial file:%s: %v", f.serial, call.args)
	}
	for _, want := range []string{"-smp", "-m"} {
		idx := indexOf(call.args, want)
		if idx < 0 || idx+1 >= len(call.args) || call.args[idx+1] == "" {
			t.Errorf("qemu argv missing value for %s: %v", want, call.args)
		}
	}
	noReboot := indexOf(call.args, "-no-reboot")
	for i, arg := range f.pflash {
		if call.args[noReboot+1+i] != arg {
			t.Errorf("pflash args not attached after -no-reboot: %v", call.args)
		}
	}
	for _, path := range []string{f.golden, f.iso, f.serial, f.base} {
		if !filepath.IsAbs(path) {
			t.Errorf("path is not absolute: %q", path)
		}
	}

	img, ok := f.command("qemu-img")
	if !ok {
		t.Fatal("qemu-img was never called")
	}
	wantImg := []string{"create", "-f", "qcow2", "-b", f.base, "-F", "qcow2", f.golden, "20G"}
	if strings.Join(img.args, " ") != strings.Join(wantImg, " ") {
		t.Errorf("qemu-img argv = %v, want %v", img.args, wantImg)
	}
}

func TestBuildGoldenRejectsEmptyPflashBeforeBoot(t *testing.T) {
	f := newGoldenFixture(t, func(context.Context, string, string, ...string) (string, error) {
		return "", nil
	})

	err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "no UEFI firmware") {
		t.Fatalf("err = %v, want a no-UEFI-firmware error", err)
	}
	if _, ok := f.command("qemu-system-x86_64"); ok {
		t.Error("qemu was booted with an empty pflash argv")
	}
}

func TestBuildGoldenRejectsFirmwareDeletedByClean(t *testing.T) {
	f := newGoldenFixture(t, func(context.Context, string, string, ...string) (string, error) {
		return "", nil
	})
	// These are the exact copies the clean step deletes in stateDir; a caller
	// that builds pflash before calling BuildGolden hands us these dead paths.
	code := filepath.Join(f.stateDir, ovmfCodeName)
	vars := filepath.Join(f.stateDir, ovmfVarsName)
	pflash := []string{
		"-drive", "if=pflash,format=raw,readonly=on,file=" + code,
		"-drive", "if=pflash,format=raw,file=" + vars,
	}

	err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, pflash)
	if err == nil {
		t.Fatal("build succeeded with firmware paths deleted by the clean step")
	}
	if !strings.Contains(err.Error(), "UEFI firmware copy "+code+" is missing") {
		t.Errorf("error %q does not name the missing firmware copy %q", err, code)
	}
	if !strings.Contains(err.Error(), "rebuild aborted before boot") {
		t.Errorf("error %q does not say the rebuild was aborted before boot", err)
	}
	if _, ok := f.command("qemu-system-x86_64"); ok {
		t.Error("qemu was booted with missing firmware")
	}
	if _, statErr := os.Stat(f.golden); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("golden image survived the aborted build: %v", statErr)
	}
}

func TestBuildGoldenRendersSSHKeyAndCustomCA(t *testing.T) {
	f := newGoldenFixture(t, qemuWithSerial(goodSerial))
	if err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash); err != nil {
		t.Fatalf("BuildGolden: %v", err)
	}
	data, err := os.ReadFile(f.userData)
	if err != nil {
		t.Fatal(err)
	}
	userData := string(data)
	if !strings.Contains(userData, "ssh-ed25519 AAAATEST go-key") {
		t.Error("user-data does not contain the public key from EnsureSSHKey")
	}
	if !strings.Contains(userData, "cloud-init-per, instance, setup-ca") {
		t.Error("user-data does not contain the collected custom CA block")
	}
}

func TestBuildGoldenPrereqsFatalAndKVMFilter(t *testing.T) {
	check := func(accel string) error {
		f := newGoldenFixture(t, qemuWithSerial(goodSerial))
		f.cfg.Accel = accel
		prev := checkPrereqs
		checkPrereqs = func() []PrereqCheck {
			return []PrereqCheck{
				{Name: "/dev/kvm", Help: "no kvm device", OK: false},
				{Name: "docker", Help: "advisory", OK: false, Advisory: true},
			}
		}
		t.Cleanup(func() { checkPrereqs = prev })
		return BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash)
	}
	if err := check("tcg"); err != nil {
		t.Errorf("tcg build with no /dev/kvm should succeed: %v", err)
	}
	if err := check("kvm"); err == nil {
		t.Error("kvm build with no /dev/kvm should be fatal")
	}
}

func TestBuildGoldenLogsGoldenRemovalFailure(t *testing.T) {
	f := newGoldenFixture(t, func(_ context.Context, dir, _ string, _ ...string) (string, error) {
		// A non-empty directory cannot be removed by os.Remove, so the
		// deferred cleanup must report the surviving half-built image.
		golden := filepath.Join(dir, goldenImageName)
		if err := os.Remove(golden); err != nil {
			return "", err
		}
		if err := os.Mkdir(golden, 0700); err != nil {
			return "", err
		}
		return "", os.WriteFile(filepath.Join(golden, "survivor"), []byte("partial"), 0600)
	})

	err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash)
	assertNoSerialLog(t, err, f.serial)
	want := "Could not remove half-built golden image " + f.golden
	if !strings.Contains(strings.Join(f.logs, "\n"), want) {
		t.Errorf("log does not report the failed golden removal %q: %v", want, f.logs)
	}
}

// TestBuildGoldenDoesNotClobberStashFromCrashedBuild is the review scenario:
// a build killed mid-provision never ran its finalizer, so the last good image
// sits in the .previous stash while a half-built qcow2 overlay (valid magic,
// no stamp) occupies the live path. A failing rebuild must put the good image
// back live and quarantine the half-built one under .crashed, never rotate the
// overlay into .previous over the stash.
func TestBuildGoldenDoesNotClobberStashFromCrashedBuild(t *testing.T) {
	f := newGoldenFixture(t, qemuWithSerial("cloud-init: Failed to run module\n"))
	good := []byte{'Q', 'F', 'I', 0xfb, 'g', 'o', 'o', 'd'}
	halfBuilt := []byte{'Q', 'F', 'I', 0xfb, 'h', 'a', 'l', 'f'}
	if err := os.WriteFile(f.golden+".previous", good, 0600); err != nil {
		t.Fatal(err)
	}
	if err := WriteStamp(f.stateDir, Stamp{Builder: "go", Hermes: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.stamp, f.stamp+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.golden, halfBuilt, 0600); err != nil {
		t.Fatal(err)
	}

	err := BuildGolden(context.Background(), f.cfg, f.stateDir, f.logf, nil, f.pflash)
	if !errors.Is(err, ErrNoProvisionMarker) {
		t.Fatalf("err = %v, want ErrNoProvisionMarker", err)
	}
	got, readErr := os.ReadFile(f.golden)
	if readErr != nil || !bytes.Equal(got, good) {
		t.Fatalf("stashed good image was not put back live: got %q, err %v", got, readErr)
	}
	if _, statErr := os.Stat(f.golden + ".previous"); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stash survived the restore: %v", statErr)
	}
	if _, statErr := os.Stat(f.stamp + ".previous"); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("stashed stamp survived the restore: %v", statErr)
	}
	stamp, stampErr := ReadStamp(f.stateDir)
	if stampErr != nil || !stamp.BuiltByGo() || stamp.Hermes != "1.2.3" {
		t.Errorf("live stamp not restored from the stash: %+v, %v", stamp, stampErr)
	}
	quarantined, globErr := filepath.Glob(f.golden + ".crashed*")
	if globErr != nil || len(quarantined) != 1 {
		t.Fatalf("want exactly one quarantined overlay, got %v (%v)", quarantined, globErr)
	}
	if content, _ := os.ReadFile(quarantined[0]); !bytes.Equal(content, halfBuilt) {
		t.Errorf("quarantine %s holds %q, want the half-built overlay", quarantined[0], content)
	}
	if !strings.Contains(strings.Join(f.logs, "\n"), "Quarantined unproven build artefact "+f.golden) {
		t.Errorf("logs do not name the quarantined overlay: %v", f.logs)
	}
}

// TestPreservePreviousGoldenQuarantinesUnprovenImage: qcow2 magic alone must
// not qualify an image for the .previous stash. With no complete live stamp,
// the image is a bare qemu-img overlay; after a failed build it must sit under
// .crashed, never restored into the live path.
func TestPreservePreviousGoldenQuarantinesUnprovenImage(t *testing.T) {
	dir := t.TempDir()
	golden := filepath.Join(dir, goldenImageName)
	stamp := filepath.Join(dir, stampFile)
	halfBuilt := []byte{'Q', 'F', 'I', 0xfb, 'h', 'a', 'l', 'f'}
	if err := os.WriteFile(golden, halfBuilt, 0600); err != nil {
		t.Fatal(err)
	}
	var logs []string
	finish := preservePreviousGolden(golden, stamp, func(s string) { logs = append(logs, s) })

	// The build proceeds (qemu-img re-creates the live overlay) and fails.
	if err := os.WriteFile(golden, []byte("fresh overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	finish(false)

	if _, err := os.Stat(golden); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the failed build left a live image: %v", err)
	}
	if _, err := os.Stat(golden + ".previous"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an unproven image was stashed as .previous: %v", err)
	}
	quarantined, err := filepath.Glob(golden + ".crashed*")
	if err != nil || len(quarantined) != 1 {
		t.Fatalf("want exactly one quarantined overlay, got %v (%v)", quarantined, err)
	}
	if content, _ := os.ReadFile(quarantined[0]); !bytes.Equal(content, halfBuilt) {
		t.Errorf("quarantine holds %q, want the unproven overlay", content)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "Quarantined unproven build artefact "+golden) {
		t.Errorf("logs do not name the quarantine: %v", logs)
	}
}

func contains(args []string, want string) bool { return indexOf(args, want) >= 0 }

func indexOf(args []string, want string) int {
	for i, arg := range args {
		if arg == want {
			return i
		}
	}
	return -1
}

func containsPair(args []string, flag, value string) bool {
	i := indexOf(args, flag)
	return i >= 0 && i+1 < len(args) && args[i+1] == value
}
