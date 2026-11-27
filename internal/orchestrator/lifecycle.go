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
	StopAll(p, logf)
	name := "sandbox"
	if sb != nil && sb.Name != "" {
		name = sb.Name
	}
	emitLog(logf, "Stopped "+name+" (host-side daemons; agent units stop with the VM).")
	return nil
}

// Reset stops the instance, optionally backs up the in-VM home, then wipes
// the session overlay and OVMF variables. The shared folder and .env survive.
func Reset(sb *sandbox.Sandbox, p Paths, backupFirst bool, logf func(string)) error {
	if err := Stop(sb, p, logf); err != nil {
		return err
	}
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
	if err := Stop(sb, p, nil); err != nil {
		return err
	}
	if err := reg.Remove(sb.ID); err != nil {
		return err
	}
	if err := os.RemoveAll(p.Dir); err != nil {
		return fmt.Errorf("delete instance directory: %w", err)
	}
	if !keepFolder && sb.Folder != "" {
		clean := filepath.Clean(sb.Folder)
		if clean == "/" || clean == "." || clean == os.Getenv("HOME") {
			return fmt.Errorf("refusing to delete unsafe folder %q", sb.Folder)
		}
		if err := os.RemoveAll(clean); err != nil {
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
