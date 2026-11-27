package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

const (
	baseImageName   = "vm-base-image.qcow2"
	goldenImageName = "vm-golden-image.qcow2"
	seedISOName     = "seed.iso"
	serialLogName   = "build-serial.log"
	ovmfCodeName    = "OVMF_CODE.fd"
	ovmfVarsName    = "OVMF_VARS.fd"
	goldenDiskSize  = "20G"
	pinFetchTimeout = 30 * time.Second
)

// Public build failures. Errors from a killed or incomplete boot are mapped
// onto these so callers can distinguish a timeout from a failed provision.
// A missing or unreadable serial console log is ErrNoSerialLog: a clean qemu
// exit with no log is a provisioning failure, not a boot timeout.
var (
	ErrNoProvisionMarker = errors.New("cloud-init did not finish provisioning the golden image")
	ErrNoHermesVersion   = errors.New("the Hermes install inside the build VM did not report a version")
	ErrBuildTimeout      = errors.New("golden image build timed out")
	ErrNoSerialLog       = errors.New("no serial console log from the golden build boot")
)

// Exec runs a host command in dir and returns its combined output. It is a
// package-level hook so tests can stub qemu-img/qemu without either binary.
var Exec = func(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Test seams around host probes and the ISO writer. Production uses the Task 6
// implementations; tests substitute hermetic fakes.
var (
	checkPrereqs = CheckPrereqs
	buildSeedISO = SeedISO
)

var (
	provisionMarkerRE = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(provisionSentinel))
	hermesMarkerRE    = regexp.MustCompile(`(?m)^AS-HERMES-VERSION (.+)$`)
)

// CheckMarkers validates the two console markers of a completed provisioning
// boot: the provision sentinel must start a line, and the last Hermes version
// report (inaugural marker included) must have a non-empty value.
func CheckMarkers(serialPath string) (string, error) {
	data, err := os.ReadFile(serialPath)
	if err != nil {
		return "", fmt.Errorf("%w: cannot read %s: %v", ErrNoSerialLog, serialPath, err)
	}
	if !provisionMarkerRE.Match(data) {
		return "", ErrNoProvisionMarker
	}
	matches := hermesMarkerRE.FindAllSubmatch(data, -1)
	if len(matches) == 0 {
		return "", ErrNoHermesVersion
	}
	version := strings.TrimSpace(string(matches[len(matches)-1][1]))
	if version == "" {
		return "", ErrNoHermesVersion
	}
	return version, nil
}

// pflashFiles extracts firmware image paths from the qemu pflash argv pair
// (for example "if=pflash,format=raw,readonly=on,file=/path/OVMF_CODE.fd").
// BuildGolden stats these after the clean step to catch paths that pointed at
// the stateDir OVMF copies that clean just deleted.
func pflashFiles(pflash []string) []string {
	var files []string
	for _, arg := range pflash {
		for _, opt := range strings.Split(arg, ",") {
			if path, ok := strings.CutPrefix(opt, "file="); ok && path != "" {
				files = append(files, path)
			}
		}
	}
	return files
}

// preservePreviousGolden sets aside a valid qcow2 golden image and its matching
// stamp before the clean step and returns a single finalizer: on success the
// old copies are discarded, on failure the half-built image is removed and the
// old copies are put back. Restoring the stamp matters because /api/state uses
// it to report whether a usable image exists. Invalid old artefacts (the unit
// fixtures write "stale" there) are left to the clean step.
func preservePreviousGolden(golden, stamp string, emit func(string)) func(bool) {
	type saved struct{ from, to string }
	var kept []saved
	_ = os.Remove(golden + ".previous")
	_ = os.Remove(stamp + ".previous")

	f, err := os.Open(golden)
	if err == nil {
		magic := make([]byte, len(qcow2Magic))
		_, readErr := io.ReadFull(f, magic)
		_ = f.Close()
		if readErr == nil && bytes.Equal(magic, qcow2Magic) {
			kept = append(kept, saved{golden, golden + ".previous"})
		}
	}
	// Only a complete stamp (builder + Hermes version) describes a usable
	// image; a truncated or stale file must not be resurrected after failure.
	if old, err := ReadStamp(filepath.Dir(stamp)); err == nil && old.BuiltByGo() && old.HasHermes() {
		kept = append(kept, saved{stamp, stamp + ".previous"})
	}
	moved := make([]saved, 0, len(kept))
	for _, k := range kept {
		if err := os.Rename(k.from, k.to); err != nil {
			emit("Could not preserve previous artefact: " + err.Error())
			break
		}
		moved = append(moved, k)
	}
	kept = moved
	return func(success bool) {
		if success {
			for _, k := range kept {
				_ = os.Remove(k.to)
			}
			return
		}
		if err := os.Remove(golden); err != nil && !errors.Is(err, os.ErrNotExist) {
			emit("Could not remove half-built golden image " + golden + ": " + err.Error())
		}
		for _, k := range kept {
			if err := os.Rename(k.to, k.from); err != nil {
				emit("Could not restore previous artefact " + k.to + ": " + err.Error())
			}
		}
	}
}

// BuildGolden rebuilds the golden image against cfg. It stops every running
// sandbox first (stopAll), clears only the build artefacts, then runs the full
// bash build flow. pflash is the ready-to-use qemu firmware argv pair supplied
// by the UEFI helpers (Task 8/Task 13).
func BuildGolden(ctx context.Context, cfg *config.ServerConfig, stateDir string, logf func(string), stopAll func() error, pflash []string) error {
	if cfg == nil {
		return errors.New("build golden image: nil server config")
	}
	// The reference script stops every instance before touching shared files.
	if stopAll != nil {
		if err := stopAll(); err != nil {
			return fmt.Errorf("stop sandboxes before build: %w", err)
		}
	}
	if err := EnsureStateDir(stateDir); err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	absStateDir, err := filepath.Abs(stateDir)
	if err != nil {
		return fmt.Errorf("absolute state directory: %w", err)
	}
	stateDir = absStateDir
	emit := func(message string) {
		if logf != nil {
			logf(message)
		}
	}

	baseImage := filepath.Join(stateDir, baseImageName)
	goldenImage := filepath.Join(stateDir, goldenImageName)
	seedISO := filepath.Join(stateDir, seedISOName)
	serialLog := filepath.Join(stateDir, serialLogName)
	userData := filepath.Join(stateDir, "user-data")
	metaData := filepath.Join(stateDir, "meta-data")

	// A failed rebuild must never leave a half-provisioned golden image behind,
	// but it must not destroy the last good image either: sandboxes still
	// running from that image need it until their overlays are wiped by a
	// successful rebuild. Move a valid image aside, then put it back on failure.
	stampPath := filepath.Join(stateDir, stampFile)
	finishGolden := preservePreviousGolden(goldenImage, stampPath, emit)
	success := false
	defer func() { finishGolden(success) }()

	// _clean_build_artefacts: keep the base image (250 MB), drop everything
	// else. Session overlays belong to the per-instance rebuild orchestrator.
	for _, path := range []string{seedISO, userData, metaData,
		filepath.Join(stateDir, ovmfCodeName), filepath.Join(stateDir, ovmfVarsName),
		filepath.Join(stateDir, stampFile), serialLog} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			emit("Could not remove " + path + ": " + err.Error())
		}
	}
	// TODO(T12): clean_session_files equivalent (session overlays and
	// per-instance OVMF vars copies) once rebuild owns the instance list.

	// The pflash argv is assembled by the caller, often before this clean step
	// removed the stateDir OVMF copies it points at. Validate it now, before
	// boot, rather than starting qemu with missing firmware (bash refuses to
	// attach a VM with no UEFI firmware either).
	if len(pflash) == 0 {
		return errors.New("no UEFI firmware available: empty pflash argv")
	}
	for _, path := range pflashFiles(pflash) {
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("UEFI firmware copy %s is missing — rebuild aborted before boot: %w", path, err)
		}
	}

	accel := cfg.Accel
	if accel == "" {
		accel = "kvm"
	}
	if err := checkBuildPrereqs(accel, emit); err != nil {
		return err
	}
	if err := DownloadBase(ctx, baseImage, BaseImageURL, emit); err != nil {
		return fmt.Errorf("download base image: %w", err)
	}

	// Pins are resolved on the host before boot, each with curl's --max-time.
	version, err := withPinTimeout(ctx, func(pinCtx context.Context) (string, error) {
		return ResolveOpenCodeVersion(pinCtx, cfg.OpenCodePin, cfg.OpenCodeTarget)
	})
	if err != nil {
		return fmt.Errorf("resolve OpenCode version: %w", err)
	}

	rootPassword := sandbox.RandomSecret()
	hermesRef := cfg.HermesPin
	hermesMode := "stable"
	if hermesRef != "" {
		hermesMode = "branch"
	}
	webuiVersion, err := withPinTimeout(ctx, func(pinCtx context.Context) (string, error) {
		return ResolveHermesWebuiVersion(pinCtx, cfg.HermesWebuiPin)
	})
	if err != nil {
		return fmt.Errorf("resolve hermes-webui version: %w", err)
	}

	emit("")
	emit("Base image : " + BaseImageURL)
	emit("OpenCode   : " + cfg.OpenCodeTarget + " " + version)
	hermesLabel := "stable channel"
	if hermesRef != "" {
		hermesLabel = hermesRef
	}
	emit("Hermes     : " + hermesLabel)
	emit("Web UI     : hermes-webui " + webuiVersion)
	packages := "git rsync nftables ripgrep vim-tiny apparmor docker.io python3-venv libatomic1"
	if len(cfg.ExtraPackages) > 0 {
		packages += " " + strings.Join(cfg.ExtraPackages, " ")
	}
	emit("Packages   : " + packages)
	emit("Root pass  : " + rootPassword)
	emit("             (SSH is key-only; this is for the serial console only)")
	emit("")

	keyPath, err := EnsureSSHKey(stateDir)
	if err != nil {
		return fmt.Errorf("ensure SSH key: %w", err)
	}
	sshPub, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		return fmt.Errorf("read SSH public key: %w", err)
	}
	input := CloudInitInput{
		SSHPub:           string(sshPub), // CloudInitUserData trims the newline.
		AgentUser:        "agent",
		AgentUID:         1001,
		AgentGID:         1002,
		OpenCodeTarget:   cfg.OpenCodeTarget,
		OpenCodeVersion:  version,
		HermesRef:        hermesRef,
		HermesWebui:      webuiVersion,
		HermesMode:       hermesMode,
		ExtraPackages:    cfg.ExtraPackages,
		RootPassword:     rootPassword,
		CustomCAConfig:   CollectCustomCA(),
		RegistryEndpoint: "10.0.2.100:5000",
	}
	if err := os.WriteFile(userData, []byte(CloudInitUserData(input)), 0600); err != nil {
		return fmt.Errorf("write user-data: %w", err)
	}
	if err := os.WriteFile(metaData, []byte(CloudInitMetaData()), 0600); err != nil {
		return fmt.Errorf("write meta-data: %w", err)
	}
	if err := buildSeedISO(userData, metaData, seedISO); err != nil {
		return fmt.Errorf("build seed ISO: %w", err)
	}

	// qemu-img creates the overlay that provisioning will modify.
	if _, err := Exec(ctx, stateDir, "qemu-img", "create", "-f", "qcow2", "-b", baseImage,
		"-F", "qcow2", goldenImage, goldenDiskSize); err != nil {
		return fmt.Errorf("create golden qcow2: %w", err)
	}

	cpuModel := "host"
	if accel != "kvm" {
		cpuModel = "max" // -cpu host is invalid under TCG.
	}
	threads := runtime.NumCPU() * 80 / 100
	if threads < 1 {
		threads = 4
	}
	bootArgs := []string{
		"-accel", accel,
		"-cpu", cpuModel,
		"-smp", strconv.Itoa(threads),
		"-m", "4G",
		"-display", "none", "-monitor", "none",
		"-serial", "file:" + serialLog,
		"-no-reboot",
	}
	bootArgs = append(bootArgs, pflash...)
	bootArgs = append(bootArgs,
		"-drive", "file="+goldenImage+",if=virtio,format=qcow2",
		"-drive", "file="+seedISO+",format=raw",
		"-device", "virtio-net-pci,netdev=net0",
		"-netdev", "user,id=net0,restrict=off,hostfwd=tcp:127.0.0.1:"+
			strconv.Itoa(sandbox.PortsForSlot(0).SSH)+"-:22",
	)

	timeout := cfg.BuildTimeout
	if timeout <= 0 {
		timeout = 2400
	}
	bootCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	emit("Provisioning the golden image... cloud-init console log: " + serialLog)
	if _, err := Exec(bootCtx, stateDir, "qemu-system-x86_64", bootArgs...); err != nil {
		return qemuBuildError(err, bootCtx)
	}

	// A clean qemu exit is not enough: cloud-init can shut down after failing.
	hermesVersion, err := CheckMarkers(serialLog)
	if err != nil {
		return err
	}

	if err := WriteStamp(stateDir, Stamp{
		BaseImage:   BaseImageURL,
		OpenCode:    cfg.OpenCodeTarget + " " + version,
		Hermes:      hermesVersion,
		HermesWebui: webuiVersion,
		Built:       time.Now().Format(time.RFC3339),
		Builder:     "go",
	}); err != nil {
		return fmt.Errorf("write image stamp: %w", err)
	}
	success = true
	return nil
}

// checkBuildPrereqs treats only non-advisory failures as fatal and ignores the
// /dev/kvm probe when the build will run under TCG (CheckPrereqs itself probes
// it unconditionally for the UI's diagnostic listing).
func checkBuildPrereqs(accel string, logf func(string)) error {
	missing := 0
	for _, check := range checkPrereqs() {
		if check.OK {
			continue
		}
		if check.Name == "/dev/kvm" && accel != "kvm" {
			continue
		}
		if logf != nil {
			logf(check.Help)
		}
		if !check.Advisory {
			missing++
		}
	}
	if missing > 0 {
		return fmt.Errorf("%d required host prerequisite(s) missing", missing)
	}
	return nil
}

func withPinTimeout(ctx context.Context, lookup func(context.Context) (string, error)) (string, error) {
	pinCtx, cancel := context.WithTimeout(ctx, pinFetchTimeout)
	defer cancel()
	return lookup(pinCtx)
}

// qemuBuildError maps a killed boot (context deadline, or the bash `timeout`
// exit codes 124/137) onto ErrBuildTimeout; other qemu failures stay distinct.
func qemuBuildError(err error, bootCtx context.Context) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(bootCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: guest never powered off", ErrBuildTimeout)
	}
	type exitCoder interface{ ExitCode() int }
	var coder exitCoder
	if errors.As(err, &coder) {
		switch coder.ExitCode() {
		case 124, 137:
			return fmt.Errorf("%w: guest never powered off", ErrBuildTimeout)
		}
	}
	return fmt.Errorf("qemu exited while provisioning the golden image: %w", err)
}
