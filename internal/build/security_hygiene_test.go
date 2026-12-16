package build

// Security-hygiene pins (AGENTS.md core principles 1 and 2). These scan
// the shipped source for the patterns whose ABSENCE the appliance's
// security model depends on. They are deliberately dumb substring/regex
// sweeps over whole trees: a future shortcut that reintroduces a banned
// pattern anywhere — even in a package that does not run in production —
// fails the suite with a named file and line, not aCVE report.
//
// If a change legitimately needs to touch one of these rules, the rule
// itself must be edited and reviewed — the test comment explains why the
// rule exists so the reviewer sees the reasoning, not just the failure.

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func walkSources(t *testing.T, root string, wantExt string, fn func(path, text string)) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			// Test trees carry fakes (a fake docker CLI prints "sudo"-style
			// guidance on purpose); only shipped code is under the ban.
			if info.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != wantExt {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fn(path, string(data))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

// bannedExecPatterns: host-side Go may never exec a privilege lifter or
// interpolate a shell. Exact argv vectors only — the same rule
// hostdocker's "never through a shell" comment pins for docker calls.
var bannedExecPatterns = []*regexp.Regexp{
	regexp.MustCompile(`Command(Context\([^)]*\))?\(\s*"(sudo|su|pkexec)"`),
	regexp.MustCompile(`"(sh|bash|zsh)",\s*"-c"`),
	regexp.MustCompile(`"(sh|bash|zsh)", "-c",`),
}

func TestGoSourcesNeverExecPrivilegeLiftersOrShells(t *testing.T) {
	for _, root := range []string{"../../cmd", "../../internal"} {
		walkSources(t, root, ".go", func(path, text string) {
			for _, re := range bannedExecPatterns {
				for _, line := range strings.Split(text, "\n") {
					// Comments may DISCUSS the ban (this test included);
					// only live code trips it. Trim a leading // probe:
					// string content before // still counts, so match the
					// regex first and only then skip pure comment lines.
					if !re.MatchString(line) {
						continue
					}
					if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "//") {
						continue
					}
					t.Errorf("%s: banned exec pattern %q in: %s — the app is user-level only: exact argv, never a shell, never a privilege lifter (AGENTS.md principle 1)",
						path, re.String(), strings.TrimSpace(line))
				}
			}
		})
	}
}

// xssPatterns: the web UI builds DOM only through el()/textContent. The
// browser suite's dialog tripwire catches XSS at runtime; this pin makes
// the technique itself absent at compile-commit time. The jsHelpers-free
// production files carry ZERO real assignments today (their "innerHTML"
// hits are comments promising the rule).
var xssPatterns = []*regexp.Regexp{
	regexp.MustCompile(`innerHTML\s*[+]?:?=`),
	regexp.MustCompile(`insertAdjacentHTML\s*\(`),
	regexp.MustCompile(`outerHTML\s*[+]?:?=`),
	regexp.MustCompile(`document\.write\s*\(`),
}

func TestWebUIHasNoHTMLInjectionSurfaces(t *testing.T) {
	walkSources(t, filepath.Join("..", "..", "internal", "webui", "web"), ".js", func(path, text string) {
		for _, re := range xssPatterns {
			for i, line := range strings.Split(text, "\n") {
				if !re.MatchString(line) {
					continue
				}
				t.Errorf("%s:%d: banned DOM-injection pattern %q in: %s — build DOM with el()/textContent only (AGENTS.md principle 2)",
					path, i+1, re.String(), strings.TrimSpace(line))
			}
		}
	})
}

// portFloor: every default port the appliance itself binds or publishes
// must be >= 1024 — binding below needs privilege, which the app must
// never ask for (AGENTS.md principle 1). The regexes pin the LITERAL
// defaults in their config sources; a moved or lowered default trips.
func TestDefaultPortsAreUnprivileged(t *testing.T) {
	type pin struct {
		path string
		re   *regexp.Regexp // capture group 1: the port number
	}
	pins := []pin{
		{"../../internal/config/config.go", regexp.MustCompile(`PanelPort:\s*(\d+)`)},
		{"../../internal/config/config.go", regexp.MustCompile(`SearxngPort:\s*(\d+)`)},
		{"../../internal/config/config.go", regexp.MustCompile(`TorSocksPort:\s*(\d+)`)},
		{"../../internal/config/config.go", regexp.MustCompile(`ReaderPort:\s*(\d+)`)},
		{"../../internal/sandbox/paths.go", regexp.MustCompile(`WebPipe:\s*(\d+)`)},
		// The declared-forward host family (20000 + slot*10 + index) is a
		// published port too: QEMU hostfwd binds it on the host.
		{"../../internal/sandbox/paths.go", regexp.MustCompile(`forwardHostBase\s*=\s*(\d+)`)},
	}
	for _, p := range pins {
		data, err := os.ReadFile(p.path)
		if err != nil {
			t.Fatalf("read %s: %v (the port-default pins key off this file — update the pin in lockstep)", p.path, err)
		}
		m := p.re.FindStringSubmatch(string(data))
		if m == nil {
			t.Errorf("%s no longer matches %q — a default port moved; re-audit and update in lockstep", p.path, p.re)
			continue
		}
		port, err := strconv.Atoi(m[1])
		if err != nil {
			t.Errorf("%s: unparseable port %q: %v", p.path, m[1], err)
			continue
		}
		if port < 1024 {
			t.Errorf("%s: default port %d < 1024 — binding it needs privilege; the app is user-level only", p.path, port)
		}
	}
}
