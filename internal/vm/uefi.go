package vm

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// Paths is the host-side file layout of one instance. It is an alias so the
// run helpers can be called with sandbox.Paths directly.
type Paths = sandbox.Paths

const ovmfCodeName = "OVMF_CODE.fd"

// FindUEFICode and FindUEFIVars delegate to the single set of lookup helpers in
// internal/build, which already match the bash candidate order and honour the
// OVMF_CODE_SOURCE / OVMF_VARS_SOURCE overrides.
func FindUEFICode() (string, bool) {
	path, err := build.FindOVMFCode()
	return path, err == nil
}

func FindUEFIVars() (string, bool) {
	path, err := build.FindOVMFVars()
	return path, err == nil
}

// findUEFIVars is a seam for tests that need to exercise the combined-firmware
// branch on hosts where system variable-store files exist.
var findUEFIVars = FindUEFIVars

// UEFICodeCopy is the private, writable-by-the-host code image in stateDir.
func UEFICodeCopy(stateDir string) string {
	return filepath.Join(stateDir, ovmfCodeName)
}

// EnsureUEFICopies refreshes the private firmware copies from their sources.
// A live qemu has these files mmap'd into the guest, so rewriting them would
// corrupt its firmware and variable store; in that case nothing is touched.
func EnsureUEFICopies(stateDir string, p Paths, logf func(string)) error {
	if Running("qemu", p.QEMUPID) {
		return nil
	}

	code, ok := FindUEFICode()
	if !ok {
		return errors.New("ERROR: no UEFI firmware found. Debian/Ubuntu's 'ovmf' package provides\n" +
			"       /usr/share/OVMF/OVMF_CODE_4M.fd + OVMF_VARS_4M.fd, or set\n" +
			"       OVMF_CODE_SOURCE/OVMF_VARS_SOURCE to firmware files of your choice.")
	}
	if err := syncFirmware(code, UEFICodeCopy(stateDir)); err != nil {
		return err
	}

	vars, ok := findUEFIVars()
	if !ok {
		// Only a combined image is available: it becomes the single writable
		// drive, and a stale variable-store copy must not create a split pair.
		if err := os.Remove(p.OVMFVars); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale UEFI variable store %s: %w", p.OVMFVars, err)
		}
		return nil
	}
	return syncFirmware(vars, p.OVMFVars)
}

// syncFirmware copies src to dest only when their bytes actually differ, so a
// rerun does not churn file timestamps or race a guest that is booting.
func syncFirmware(src, dest string) error {
	from, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read firmware source %s: %w", src, err)
	}
	if to, err := os.ReadFile(dest); err == nil && bytes.Equal(from, to) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return fmt.Errorf("create firmware copy directory: %w", err)
	}
	if err := fsutil.WriteFileAtomic(dest, from, 0600); err != nil {
		return fmt.Errorf("copy firmware %s to %s: %w", src, dest, err)
	}
	return nil
}

// PFlashArgs returns one -drive pair per argument, as bash's uefi_pflash_args
// does. A split firmware needs a readonly code image plus a writable variable
// store; a combined image must be attached as a single writable drive, or EDK2
// falls back to an NvVars file in the shared workdir.
func PFlashArgs(p Paths) []string {
	code := UEFICodeCopy(filepath.Dir(filepath.Dir(p.Dir)))
	if info, err := os.Stat(p.OVMFVars); err == nil && !info.IsDir() {
		return []string{
			"-drive", "if=pflash,format=raw,readonly=on,file=" + code,
			"-drive", "if=pflash,format=raw,file=" + p.OVMFVars,
		}
	}
	return []string{"-drive", "if=pflash,format=raw,file=" + code}
}
