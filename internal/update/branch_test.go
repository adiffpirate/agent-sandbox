package update

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitFixture is a local bare+clone pair so the branch engine's verdicts and
// argv vectors are exercised against REAL git with no network: the clone's
// origin is the bare repo on disk.
type gitFixture struct {
	Bare  string
	Clone string
	Head  string // the deployed commit: the clone's first commit
	Next  string // one commit beyond Head on origin (behind=1)
}

func (fx gitFixture) stamp() DeployStamp {
	return DeployStamp{Branch: "main", Commit: fx.Head, Checkout: fx.Clone, Deployed: "2026-12-27T00:00:00Z"}
}

// seedGitFixture builds bare.git + a clone with one commit on main, then
// pushes one more commit so the clone sits exactly one commit behind origin.
func seedGitFixture(t *testing.T) gitFixture {
	t.Helper()
	dir := t.TempDir()
	bare := filepath.Join(dir, "bare.git")
	clone := filepath.Join(dir, "clone")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	id := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=test@example.invalid", "-c", "user.name=Test"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(dir, "init", "--bare", "-b", "main", bare)
	git(dir, "clone", bare, clone)
	id(clone, "commit", "--allow-empty", "-m", "first")
	head := git(clone, "rev-parse", "HEAD")
	git(clone, "push", "-u", "origin", "main")
	id(clone, "commit", "--allow-empty", "-m", "second")
	git(clone, "push", "origin", "main")
	next := git(clone, "rev-parse", "HEAD")
	return gitFixture{Bare: bare, Clone: clone, Head: head, Next: next}
}

func writeStamp(t *testing.T, path, branch, commit, checkout string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("branch="+branch+"\ncommit="+commit+"\ncheckout="+checkout+"\ndeployed=2026-12-27T00:00:00Z\n"), 0o644); err != nil {
		t.Fatalf("write stamp: %v", err)
	}
}

func TestReadDeployStampParsesKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "deploy.stamp")
	writeStamp(t, path, "feat/x", "abc1234", "/srv/checkout")
	s, err := ReadDeployStamp(path)
	if err != nil {
		t.Fatalf("ReadDeployStamp: %v", err)
	}
	if s.Branch != "feat/x" || s.Commit != "abc1234" || s.Checkout != "/srv/checkout" || s.Deployed == "" {
		t.Errorf("stamp = %+v, want branch=feat/x commit=abc1234 checkout=/srv/checkout deployed set", s)
	}
}

func TestReadDeployStampRefusesMissingKeys(t *testing.T) {
	for _, missing := range []string{"branch", "commit", "checkout"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "deploy.stamp")
		var lines []string
		for _, kv := range [][2]string{{"branch", "b"}, {"commit", "c"}, {"checkout", "/k"}, {"deployed", "d"}} {
			if kv[0] != missing {
				lines = append(lines, kv[0]+"="+kv[1])
			}
		}
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write stamp: %v", err)
		}
		_, err := ReadDeployStamp(path)
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("stamp missing %q: err = %v, want an error naming %q", missing, err, missing)
		}
	}
}

func TestCheckBranchVerdicts(t *testing.T) {
	fx := seedGitFixture(t)
	v, err := CheckBranch(context.Background(), fx.stamp())
	if err != nil {
		t.Fatalf("CheckBranch: %v", err)
	}
	if v.Behind != 1 || v.Ahead != 0 || v.Dirty {
		t.Errorf("verdict = %+v, want behind=1 ahead=0 clean", v)
	}
	if v.RemoteCommit != fx.Next {
		t.Errorf("RemoteCommit = %s, want %s (origin head)", v.RemoteCommit, fx.Next)
	}
	// A dirty checkout is reported, never hidden.
	if err := os.WriteFile(filepath.Join(fx.Clone, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatalf("write wip: %v", err)
	}
	v, err = CheckBranch(context.Background(), fx.stamp())
	if err != nil {
		t.Fatalf("CheckBranch dirty: %v", err)
	}
	if !v.Dirty {
		t.Errorf("verdict = %+v, want dirty=true with an uncommitted file present", v)
	}
	// A local commit origin has never seen is ahead, not behind-only.
	cmd := exec.Command("git", "-c", "user.email=t@e.invalid", "-c", "user.name=T", "commit", "--allow-empty", "-m", "local")
	cmd.Dir = fx.Clone
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("local commit: %v %s", err, out)
	}
	v, err = CheckBranch(context.Background(), fx.stamp())
	if err != nil {
		t.Fatalf("CheckBranch diverged: %v", err)
	}
	if v.Ahead < 1 {
		t.Errorf("verdict = %+v, want ahead>=1 with a local unpushed commit", v)
	}
}

func TestCheckBranchRefusesMissingCheckout(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "nope")
	stamp := DeployStamp{Branch: "main", Commit: "abc", Checkout: gone}
	_, err := CheckBranch(context.Background(), stamp)
	if err == nil || !strings.Contains(err.Error(), gone) {
		t.Errorf("err = %v, want an error naming the gone checkout path %s", err, gone)
	}
}

func TestUpgradeBranchRefusals(t *testing.T) {
	type refusal struct {
		name   string
		setup  func(t *testing.T, fx *gitFixture)
		wantIn string
	}
	cases := []refusal{
		{"dirty", func(t *testing.T, fx *gitFixture) {
			if err := os.WriteFile(filepath.Join(fx.Clone, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatalf("wip: %v", err)
			}
		}, "clean"},
		{"diverged", func(t *testing.T, fx *gitFixture) {
			cmd := exec.Command("git", "-c", "user.email=t@e.invalid", "-c", "user.name=T", "commit", "--allow-empty", "-m", "local")
			cmd.Dir = fx.Clone
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("local commit: %v %s", err, out)
			}
		}, "fast-forward"},
		{"up-to-date", func(t *testing.T, fx *gitFixture) {
			// Deployed commit IS origin head: nothing to upgrade.
			fx.Head = fx.Next
		}, ""},
		{"not-service", nil, "service"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := seedGitFixture(t)
			if tc.setup != nil {
				tc.setup(t, &fx)
			}
			asService := tc.name != "not-service"
			target := filepath.Join(t.TempDir(), BinaryName)
			var builds, restarts int
			withSeams(t, target, asService, func() error { restarts++; return nil })
			oldBuild := buildBinary
			buildBinary = func(context.Context, string, string) error { builds++; return nil }
			t.Cleanup(func() { buildBinary = oldBuild })
			err := UpgradeBranch(context.Background(), fx.stamp(), func(string) {})
			if err == nil {
				t.Fatalf("%s: upgrade succeeded, want refusal", tc.name)
			}
			if builds != 0 || restarts != 0 {
				t.Errorf("%s: build fired %d times / restart %d times on a refusal", tc.name, builds, restarts)
			}
			if tc.wantIn != "" && !strings.Contains(err.Error(), tc.wantIn) {
				t.Errorf("%s: err = %q, want it to contain %q", tc.name, err.Error(), tc.wantIn)
			}
		})
	}
}

func TestUpgradeBranchHappyPath(t *testing.T) {
	fx := seedGitFixture(t)
	dir := t.TempDir()
	target := filepath.Join(dir, BinaryName)
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	var argv [][]string
	var logLines []string
	oldGit, oldBuild := runGit, buildBinary
	runGit = func(ctx context.Context, d string, args ...string) (string, error) {
		argv = append(argv, args)
		joined := strings.Join(args, " ")
		switch {
		case args[0] == "fetch":
			return "", nil
		case strings.HasPrefix(joined, "rev-list --count "+fx.Head+"..origin/main"):
			return "1\n", nil // behind: origin has one commit the deploy lacks
		case strings.HasPrefix(joined, "rev-list"):
			return "0\n", nil // ahead: nothing local is unpushed in this fixture
		case args[0] == "status":
			return "", nil
		case args[0] == "rev-parse":
			return fx.Next, nil
		case args[0] == "pull":
			return "", nil
		}
		return "", nil
	}
	buildBinary = func(_ context.Context, _ string, staging string) error {
		return os.WriteFile(staging, []byte("NEWBYTES"), 0o755)
	}
	var restarts int
	withSeams(t, target, true, func() error { restarts++; return nil })
	t.Cleanup(func() { runGit, buildBinary = oldGit, oldBuild })
	err := UpgradeBranch(context.Background(), fx.stamp(), func(l string) { logLines = append(logLines, l) })
	if err != nil {
		t.Fatalf("UpgradeBranch: %v", err)
	}
	// argv order: fetch, behind, ahead, dirty, origin head, pull --ff-only,
	// post-pull head.
	want := [][]string{
		{"fetch", "origin", "main"},
		{"rev-list", "--count", fx.Head + "..origin/main"},
		{"rev-list", "--count", "origin/main..HEAD"},
		{"status", "--porcelain"},
		{"rev-parse", "origin/main"},
		{"pull", "--ff-only", "origin", "main"},
		{"rev-parse", "HEAD"},
	}
	if len(argv) != len(want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
	for i := range want {
		if strings.Join(argv[i], " ") != strings.Join(want[i], " ") {
			t.Errorf("argv[%d] = %v, want %v", i, argv[i], want[i])
		}
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "NEWBYTES" {
		t.Errorf("target = %q (%v), want NEWBYTES (the staged build swapped in)", got, err)
	}
	if restarts != 1 {
		t.Errorf("restart fired %d times, want 1", restarts)
	}
	joinedLog := strings.Join(logLines, "\n")
	for _, wantLine := range []string{"Pulling", "Building", "Installed"} {
		if !strings.Contains(joinedLog, wantLine) {
			t.Errorf("logf missing %q — the job's step captions ride these lines", wantLine)
		}
	}
	// The "Installed" subject must name the commit the NEW binary was built
	// from (post-pull HEAD), not the pre-upgrade stamp: an operator reading
	// the log must not misread which commit is now running.
	if !strings.Contains(joinedLog, short(fx.Next)) {
		t.Errorf("logf = %q, want the Installed line to name the post-pull head %s", joinedLog, short(fx.Next))
	}
}

func TestUpgradeBranchGitArgvVectors(t *testing.T) {
	fx := seedGitFixture(t)
	dir := t.TempDir()
	target := filepath.Join(dir, BinaryName)
	if err := os.WriteFile(target, []byte("OLD"), 0o755); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	var recorded []string
	oldGit, oldBuild := runGit, buildBinary
	realGit := runGit
	runGit = func(ctx context.Context, d string, args ...string) (string, error) {
		recorded = append(recorded, strings.Join(args, " "))
		return realGit(ctx, d, args...)
	}
	buildBinary = func(_ context.Context, _ string, staging string) error {
		return os.WriteFile(staging, []byte("NEWBYTES"), 0o755)
	}
	withSeams(t, target, true, func() error { return nil })
	t.Cleanup(func() { runGit, buildBinary = oldGit, oldBuild })
	if err := UpgradeBranch(context.Background(), fx.stamp(), func(string) {}); err != nil {
		t.Fatalf("UpgradeBranch against real git: %v", err)
	}
	want := []string{
		"fetch origin main",
		"rev-list --count " + fx.Head + "..origin/main",
		"rev-list --count origin/main..HEAD",
		"status --porcelain",
		"rev-parse origin/main",
		"pull --ff-only origin main",
		"rev-parse HEAD",
	}
	if strings.Join(recorded, " | ") != strings.Join(want, " | ") {
		t.Errorf("argv vectors = %v, want %v", recorded, want)
	}
}