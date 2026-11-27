package build

import (
	"os"
	"os/exec"
	"path/filepath"
)

// PrereqCheck is one host prerequisite the build needs.
type PrereqCheck struct {
	Name     string
	Help     string
	OK       bool
	Advisory bool
}

var commandPrereqs = []string{
	"curl", "ssh", "ssh-keygen", "qemu-system-x86_64", "qemu-img",
	"newuidmap", "nc", "haproxy", "socat", "rsync", "python3",
}

// CheckPrereqs probes every prerequisite in the order used by ensure_packages.
// Advisory failures (docker) are reported but never fatal; the caller decides.
func CheckPrereqs() []PrereqCheck {
	checks := make([]PrereqCheck, 0, len(commandPrereqs)+6)
	for _, name := range commandPrereqs {
		checks = append(checks, PrereqCheck{
			Name: name,
			Help: "Missing command: " + name + ". Install it with 'sudo apt install " + name + "'.",
			OK:   commandExists(name),
		})
	}

	registry := RegistryBinary()
	checks = append(checks, PrereqCheck{
		Name: "OCI registry",
		Help: "Missing binary: OCI registry (" + registry + "). Install the distribution registry binary in PATH or ~/.local/bin.",
		OK:   executableFile(registry),
	})

	_, isoErr := ISOTool()
	checks = append(checks, PrereqCheck{
		Name: "ISO tool",
		Help: "Missing command: genisoimage, mkisofs or xorriso (needed to build the cloud-init seed)",
		OK:   isoErr == nil,
	})

	_, virtiofsdErr := FindVirtiofsd()
	checks = append(checks, PrereqCheck{
		Name: "virtiofsd",
		Help: "Missing command: virtiofsd",
		OK:   virtiofsdErr == nil,
	})

	_, firmwareErr := FindOVMFCode()
	checks = append(checks, PrereqCheck{
		Name: "UEFI firmware",
		Help: "Missing UEFI firmware: install 'ovmf' (or set OVMF_CODE_SOURCE/OVMF_VARS_SOURCE)",
		OK:   firmwareErr == nil,
	})

	checks = append(checks, kvmCheck())

	// Docker is optional: only the add-on needs it.
	checks = append(checks, PrereqCheck{
		Name:     "docker",
		Help:     "the Docker add-on needs this",
		OK:       commandExists("docker"),
		Advisory: true,
	})
	return checks
}

func kvmCheck() PrereqCheck {
	help := "Missing /dev/kvm (KVM not available). Set SANDBOX_ACCEL=tcg to run emulated. " +
		"No permission to use /dev/kvm (are you in the kvm group?) " +
		"sudo usermod -aG kvm $USER   # then start a new shell; or run with SANDBOX_ACCEL=tcg"
	if _, err := os.Stat("/dev/kvm"); err != nil {
		return PrereqCheck{Name: "/dev/kvm", Help: help}
	}
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return PrereqCheck{Name: "/dev/kvm", Help: help}
	}
	f.Close()
	return PrereqCheck{Name: "/dev/kvm", Help: help, OK: true}
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func executableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0111 != 0
}

// UEFICodeCandidates lists firmware code files in the bash lookup order; an
// OVMF_CODE_SOURCE override, when set, comes first.
func UEFICodeCandidates() []string {
	var candidates []string
	if src := os.Getenv("OVMF_CODE_SOURCE"); src != "" {
		candidates = append(candidates, src)
	}
	return append(candidates, uefiCodeFallbacks...)
}

// UEFIVarsCandidates lists firmware variable-store files in the bash lookup
// order; an OVMF_VARS_SOURCE override, when set, comes first.
func UEFIVarsCandidates() []string {
	var candidates []string
	if src := os.Getenv("OVMF_VARS_SOURCE"); src != "" {
		candidates = append(candidates, src)
	}
	return append(candidates, uefiVarsFallbacks...)
}

var uefiCodeFallbacks = []string{
	"/usr/share/OVMF/OVMF_CODE_4M.fd",
	"/usr/share/OVMF/OVMF_CODE.fd",
	"/usr/share/qemu/OVMF_CODE_4M.fd",
	"/usr/share/edk2/ovmf/OVMF_CODE_4M.fd",
	"/usr/share/ovmf/OVMF_CODE.fd",
	"/usr/share/ovmf/OVMF.fd",
}

var uefiVarsFallbacks = []string{
	"/usr/share/OVMF/OVMF_VARS_4M.fd",
	"/usr/share/OVMF/OVMF_VARS.fd",
	"/usr/share/qemu/OVMF_VARS_4M.fd",
	"/usr/share/edk2/ovmf/OVMF_VARS_4M.fd",
	"/usr/share/ovmf/OVMF_VARS.fd",
}

// FindOVMFCode returns the first readable UEFI code image.
func FindOVMFCode() (string, error) {
	return firstReadable(UEFICodeCandidates())
}

// FindOVMFVars returns the first readable UEFI variable store, if any.
func FindOVMFVars() (string, error) {
	return firstReadable(UEFIVarsCandidates())
}

func firstReadable(paths []string) (string, error) {
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		info, err := f.Stat()
		f.Close()
		if err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", os.ErrNotExist
}

// FindVirtiofsd looks in PATH, then the two locations virtiofsd is packaged in.
func FindVirtiofsd() (string, error) {
	if path, err := exec.LookPath("virtiofsd"); err == nil {
		return path, nil
	}
	for _, path := range []string{"/usr/libexec/virtiofsd", "/usr/lib/qemu/virtiofsd"} {
		if executableFile(path) {
			return path, nil
		}
	}
	return "", os.ErrNotExist
}

// RegistryBinary is the registry executable named by REGISTRY_BIN, else the
// one in PATH, else the user-local copy (bash line 123's lookup order).
func RegistryBinary() string {
	if path := os.Getenv("REGISTRY_BIN"); path != "" {
		return path
	}
	if path, err := exec.LookPath("registry"); err == nil {
		return path
	}
	return os.Getenv("HOME") + "/.local/bin/registry"
}

// ISOTool returns the argv prefix of the preferred ISO tool. xorriso needs the
// "-as mkisofs" prefix to behave like genisoimage/mkisofs.
func ISOTool() ([]string, error) {
	if commandExists("genisoimage") {
		return []string{"genisoimage"}, nil
	}
	if commandExists("mkisofs") {
		return []string{"mkisofs"}, nil
	}
	if commandExists("xorriso") {
		return []string{"xorriso", "-as", "mkisofs"}, nil
	}
	return nil, os.ErrNotExist
}

// EnsureStateDir makes sure the state directory exists with private perms.
func EnsureStateDir(stateDir string) error {
	return os.MkdirAll(filepath.Clean(stateDir), 0700)
}
