package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DeployStamp records where and from which branch a dev deployment was built.
// install.sh --dev writes <stateDir>/deploy.stamp (the vm-image.stamp
// precedent: key=value lines) where it already computes ref+sha for its own
// narration; the panel's About card tracks it and the upgrade engine below
// acts on it. Release-channel installs write no stamp and keep the release
// flow untouched.
type DeployStamp struct {
	Branch   string
	Commit   string
	Checkout string
	Deployed string
}

// ReadDeployStamp parses a deploy stamp. branch/commit/checkout are required:
// a stamp missing one cannot track anything, and the error names the missing
// key so the card can say exactly what is wrong.
func ReadDeployStamp(path string) (DeployStamp, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return DeployStamp{}, err
	}
	var s DeployStamp
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if !ok {
			continue
		}
		switch key {
		case "branch":
			s.Branch = value
		case "commit":
			s.Commit = value
		case "checkout":
			s.Checkout = value
		case "deployed":
			s.Deployed = value
		}
	}
	switch {
	case s.Branch == "":
		return DeployStamp{}, errors.New("the deploy stamp has no branch= line")
	case s.Commit == "":
		return DeployStamp{}, errors.New("the deploy stamp has no commit= line")
	case s.Checkout == "":
		return DeployStamp{}, errors.New("the deploy stamp has no checkout= line")
	}
	return s, nil
}

// BranchVerdict is what origin/<branch> looks like from the deploy checkout:
// how many commits origin has that the deploy lacks (Behind), how many the
// checkout carries that origin has never seen (Ahead), whether the checkout
// holds uncommitted work (Dirty), and origin's head commit (RemoteCommit).
type BranchVerdict struct {
	Behind       int
	Ahead        int
	Dirty        bool
	RemoteCommit string
}

// Seams, replaced wholesale by tests: the git runner (exact argv vectors,
// Dir = the checkout — never a shell string) and the builder. See update.go's
// seam comment for why these are vars.
var (
	runGit = func(ctx context.Context, dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		if dir != "" {
			cmd.Dir = dir
		}
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	buildBinary = func(ctx context.Context, checkout, staging string) error {
		goBin, err := exec.LookPath("go")
		if err != nil {
			return fmt.Errorf("no Go toolchain on PATH — the upgrade cannot rebuild the daemon: %w", err)
		}
		cmd := exec.CommandContext(ctx, goBin, "build", "-C", checkout, "-o", staging, "./cmd/agentsandboxd")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("go build in %s failed: %w: %s", checkout, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
)

// CheckBranch fetches origin/<branch> in the deploy checkout and compares the
// deployed commit against origin/<branch>. It never mutates the checkout
// beyond the fetch, and it never merges: the verdict only reports.
func CheckBranch(ctx context.Context, stamp DeployStamp) (BranchVerdict, error) {
	var v BranchVerdict
	if fi, err := os.Stat(stamp.Checkout); err != nil || !fi.IsDir() {
		return v, fmt.Errorf("the deploy checkout %s is gone — re-run ./install.sh --dev from a fresh clone", stamp.Checkout)
	}
	if _, err := runGit(ctx, stamp.Checkout, "fetch", "origin", stamp.Branch); err != nil {
		return v, fmt.Errorf("git fetch origin %s in %s: %w", stamp.Branch, stamp.Checkout, err)
	}
	behind, err := revCount(ctx, stamp, stamp.Commit+"..origin/"+stamp.Branch)
	if err != nil {
		return v, err
	}
	ahead, err := revCount(ctx, stamp, "origin/"+stamp.Branch+"..HEAD")
	if err != nil {
		return v, err
	}
	status, err := runGit(ctx, stamp.Checkout, "status", "--porcelain")
	if err != nil {
		return v, fmt.Errorf("git status in %s: %w", stamp.Checkout, err)
	}
	remote, err := runGit(ctx, stamp.Checkout, "rev-parse", "origin/"+stamp.Branch)
	if err != nil {
		return v, fmt.Errorf("git rev-parse origin/%s in %s: %w", stamp.Branch, stamp.Checkout, err)
	}
	v.Behind, v.Ahead, v.Dirty, v.RemoteCommit = behind, ahead, status != "", remote
	return v, nil
}

// UpgradeBranch fast-forward-pulls the tracked branch in the deploy checkout,
// rebuilds the daemon there, and swaps it in through the same atomic
// staging+rename seam the release update uses, then restarts the user unit.
// Every refusal is a sentence an operator can act on: nothing merges, nothing
// touches uncommitted work, and a refusal never builds or swaps anything.
func UpgradeBranch(ctx context.Context, stamp DeployStamp, logf func(string)) error {
	if logf == nil {
		logf = func(string) {}
	}
	if !runningAsService() {
		return errors.New("Not running as a service — upgrade disabled. Start the daemon with: systemctl --user start agentsandboxd")
	}
	v, err := CheckBranch(ctx, stamp)
	if err != nil {
		return err
	}
	switch {
	case v.Dirty:
		return errors.New("the deploy checkout is not clean — commit or discard your uncommitted work first; the upgrade never touches it")
	case v.Ahead > 0:
		return fmt.Errorf("the checkout carries %d commit(s) origin has never seen — a fast-forward pull is not possible; reconcile the branch first", v.Ahead)
	case v.Behind == 0:
		return fmt.Errorf("the deploy checkout is already up to date with origin/%s", stamp.Branch)
	}

	logf("Pulling " + stamp.Branch + " fast-forward in " + stamp.Checkout + "…")
	if _, err := runGit(ctx, stamp.Checkout, "pull", "--ff-only", "origin", stamp.Branch); err != nil {
		return fmt.Errorf("git pull --ff-only origin %s in %s: %w (the checkout was left as it was)", stamp.Branch, stamp.Checkout, err)
	}
	// The "Installed" subject names the commit the NEW binary is built from
	// (post-pull HEAD), not the pre-upgrade stamp: an operator reading the
	// log must not misread which commit is now running.
	head, err := runGit(ctx, stamp.Checkout, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("read the post-pull head in %s: %w (the pull succeeded; the swap did not happen)", stamp.Checkout, err)
	}

	target, err := binaryPath()
	if err != nil {
		return err
	}
	// Staging lives in the target's directory: the rename is same-filesystem
	// and atomic, mirroring the release update — a crash leaves either the old
	// binary or the new one, never a half-written file.
	tmp, err := os.CreateTemp(filepath.Dir(target), BinaryName+".upgrade-")
	if err != nil {
		return fmt.Errorf("create a staging file beside %s: %w", target, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // a no-op once the rename succeeded
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}

	logf("Building the daemon from " + stamp.Checkout + "…")
	if err := buildBinary(ctx, stamp.Checkout, tmpName); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return fmt.Errorf("make %s executable: %w", tmpName, err)
	}
	logf("Swapping in the new binary…")
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("swap %s into place over %s: %w (the running binary is untouched)", tmpName, target, err)
	}

	logf("Installed " + short(head) + ". Restarting…")
	if err := spawnRestart(); err != nil {
		return fmt.Errorf("Upgraded, but the restart failed. Restart the server yourself: systemctl --user restart %s (%v)", UnitName, err)
	}
	// Bounded self-verify, copying the release update's: systemd-run starting
	// is not the same as the unit restarting, and this old process is the one
	// place that can still say so honestly if the restart never happens.
	delay := restartVerifyDelay
	go func() {
		time.Sleep(delay)
		logf("The restart has not happened. The upgrade is installed, but this old process is still serving: restart it now with: systemctl --user restart " + UnitName)
	}()
	return nil
}

// revCount runs one `git rev-list --count A..B` and parses its integer.
func revCount(ctx context.Context, stamp DeployStamp, revs string) (int, error) {
	out, err := runGit(ctx, stamp.Checkout, "rev-list", "--count", revs)
	if err != nil {
		return 0, fmt.Errorf("git rev-list --count %s in %s: %w", revs, stamp.Checkout, err)
	}
	n := 0
	if _, err := fmt.Sscanf(out, "%d", &n); err != nil {
		return 0, fmt.Errorf("parse rev-list output %q for %s: %w", out, revs, err)
	}
	return n, nil
}