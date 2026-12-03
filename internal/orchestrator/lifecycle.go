package orchestrator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// instanceRunner builds the guest transport used by backup/restore. Tests
// replace it with a stub so no SSH connection or key generation is needed.
var instanceRunner = func(sb *sandbox.Sandbox, p Paths, logf func(string)) (guest.Runner, error) {
	stateDir := filepath.Dir(filepath.Dir(p.Dir))
	key, err := build.EnsureSSHKey(stateDir)
	if err != nil {
		return nil, err
	}
	r := guest.NewSSHRunner(key, sb.Ports.SSH)
	if ssh, ok := r.(*guest.SSHRunner); ok {
		ssh.SetLogf(logf)
	}
	return r, nil
}

func emitLog(logf func(string), line string) {
	if logf != nil {
		logf(line)
	}
}

// Stop tears down host daemons. The in-guest agent units are not contacted
// here: they disappear with the VM, and only a full Run re-installs them.
func Stop(sb *sandbox.Sandbox, p Paths, logf func(string)) error {
	var ports sandbox.Ports
	if sb != nil {
		ports = sb.Ports
	}
	StopAll(p, ports, logf)
	name := "sandbox"
	if sb != nil && sb.Name != "" {
		name = sb.Name
	}
	emitLog(logf, "Stopped "+name+" (host-side daemons; agent units stop with the VM).")
	return nil
}

// Reset optionally backs up the in-VM home, then stops the instance and wipes
// the session overlay and OVMF variables. The backup must happen while the VM
// is still running (SSH needs a live guest); a failed backup aborts BEFORE any
// state is destroyed. The shared folder and .env survive.
func Reset(sb *sandbox.Sandbox, p Paths, backupFirst bool, logf func(string)) error {
	if backupFirst {
		r, err := instanceRunner(sb, p, logf)
		if err != nil {
			return err
		}
		path, err := BackupHome(r, p)
		if err != nil {
			return err
		}
		emitLog(logf, "Home backup saved to "+filepath.Base(path))
		if err := PruneBackups(p); err != nil {
			return err
		}
	}
	if err := Stop(sb, p, logf); err != nil {
		return err
	}
	for _, path := range []string{p.SessionImage, p.OVMFVars} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove session file %s: %w", filepath.Base(path), err)
		}
	}
	emitLog(logf, "Clean state restored; shared folder and settings kept.")
	return nil
}

// Delete stops the instance, unregisters it and deletes its instance dir. The
// shared project folder is kept unless keepFolder is false (the "purge" body
// flag). Callers that know the state dir pass it as the optional paths arg;
// otherwise it is recovered from a default <stateDir>/projects/<id> folder.
func Delete(sb *sandbox.Sandbox, reg *sandbox.Registry, keepFolder bool, paths ...Paths) error {
	if sb == nil || reg == nil {
		return errors.New("sandbox and registry are required")
	}
	p, err := instancePaths(sb, paths)
	if err != nil {
		return err
	}
	// Resolve (and confine) the optional folder purge path before mutating
	// anything: a refused purge must leave the registry and instance intact.
	var folderToPurge string
	if !keepFolder && sb.Folder != "" {
		stateDir := filepath.Dir(filepath.Dir(p.Dir))
		clean, err := sandbox.ConfineFolder(stateDir, sb.Folder)
		if err != nil {
			return fmt.Errorf("refusing to delete unsafe folder %q: %w", sb.Folder, err)
		}
		folderToPurge = clean
	}
	if err := Stop(sb, p, nil); err != nil {
		return err
	}
	// Remove the instance dir before unregistering: a failed removal keeps the
	// name and port slot reserved so the operator can retry or investigate.
	if err := os.RemoveAll(p.Dir); err != nil {
		return fmt.Errorf("delete instance directory: %w", err)
	}
	if err := reg.Remove(sb.ID); err != nil {
		return err
	}
	if folderToPurge != "" {
		if err := os.RemoveAll(folderToPurge); err != nil {
			return fmt.Errorf("delete sandbox folder: %w", err)
		}
	}
	return nil
}

func instancePaths(sb *sandbox.Sandbox, provided []Paths) (Paths, error) {
	if len(provided) > 0 {
		return provided[0], nil
	}
	if folder := sb.Folder; folder != "" {
		parent := filepath.Base(filepath.Dir(folder))
		if parent == "projects" && filepath.Base(folder) == sb.ID {
			return sandbox.PathsFor(filepath.Dir(filepath.Dir(folder)), sb.ID), nil
		}
	}
	return Paths{}, errors.New("instance paths unavailable: pass the paths explicitly")
}
