package orchestrator

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
	"github.com/adiffpirate/agent-sandbox/internal/guest"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

const (
	backupKeep = 3
	// restoreArchiveDest is the fixed in-guest staging path used by RestoreHome
	// and the temporary-boot restore job. No user input reaches the shell.
	restoreArchiveDest = "/tmp/agent-home-restore.tar.gz"
)

// Test seams: production timestamps are RFC3339-ish with colons replaced so
// the archive name is safe on every host filesystem and sorts chronologically.
var (
	backupStamp = func() string { return time.Now().UTC().Format("2006-01-02T15-04-05Z") }
	// instanceRunning is shadowed by tests that need a live-pidfile refusal
	// without spawning a daemon.
	instanceRunning = vm.InstanceRunning
)

// BackupHome streams /home/agent (minus the shared workdir) out through the
// quiet runner and stores it under <instance>/home-backups. The tar bytes
// never pass through a host shell or a log line.
func BackupHome(r guest.Runner, p Paths) (string, error) {
	const cmd = "tar -C /home/agent --exclude=./workdir -czf - ."
	if r == nil {
		return "", errors.New("no guest runner configured")
	}
	var data bytes.Buffer
	// StreamOut keeps SSH warnings and tar stderr out of the gzip bytes.
	if err := r.StreamOut("agent", cmd, &data); err != nil {
		return "", fmt.Errorf("back up agent home: %w", err)
	}
	if err := os.MkdirAll(p.HomeBackups, 0700); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	name := backupStamp()
	path := filepath.Join(p.HomeBackups, name+".tar.gz")
	// Two backups in the same second must not overwrite each other.
	for suffix := 2; ; suffix++ {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			break
		}
		path = filepath.Join(p.HomeBackups, fmt.Sprintf("%s-%d.tar.gz", name, suffix))
	}
	if err := fsutil.WriteFileAtomic(path, data.Bytes(), 0600); err != nil {
		return "", fmt.Errorf("write home backup: %w", err)
	}
	return path, nil
}

// PruneBackups keeps the newest three archives, matching the panel's promise.
func PruneBackups(p Paths) error {
	matches, err := filepath.Glob(filepath.Join(p.HomeBackups, "*.tar.gz"))
	if err != nil {
		return err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	for _, path := range matches[min(len(matches), backupKeep):] {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("prune backup %s: %w", filepath.Base(path), err)
		}
	}
	return nil
}

// RestoreHome refuses to write into a live VM: restoring under a running
// agent would mix two session states. The archive is staged with CopyToVM and
// extracted by a fixed quiet command, so a filename can never turn into shell
// syntax and stderr can never corrupt a payload (extraction has no stream
// back to the host).
func RestoreHome(r guest.Runner, p Paths, file string) error {
	if instanceRunning(p.Dir) {
		return errors.New("Stop the sandbox before restoring.")
	}
	return RestoreHomeInto(r, p, file)
}

// RestoreHomeInto installs a backup into whichever guest the caller has
// prepared; it deliberately skips RestoreHome's live-VM refusal. The restore
// route checks that refusal before booting, then uses this helper against its
// temporary guest.
func RestoreHomeInto(r guest.Runner, p Paths, file string) error {
	if r == nil {
		return errors.New("no guest runner configured")
	}
	if file == "" || file != filepath.Base(file) || strings.HasPrefix(file, ".") {
		return fmt.Errorf("invalid backup name %q", file)
	}
	path := filepath.Join(p.HomeBackups, file)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("read backup %s: %w", file, err)
	}
	if err := r.CopyToVM(path, restoreArchiveDest, "0600"); err != nil {
		return fmt.Errorf("stage agent home backup: %w", err)
	}
	cmd := fmt.Sprintf("tar -C /home/agent -xzf %s && rm -f %s", restoreArchiveDest, restoreArchiveDest)
	if _, err := r.Exec("root", cmd, true); err != nil {
		return fmt.Errorf("restore agent home: %w", err)
	}
	return nil
}
