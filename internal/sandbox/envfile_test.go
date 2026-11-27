package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var secretPattern = regexp.MustCompile(`^[0-9a-f]{48}$`)

// envPath puts the settings file where PathsFor puts it, so the header's id is
// derived from the instance directory name.
func envPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "instances", "test-id", ".env")
}

func writeTestEnv(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestLoadEnvGeneratesBlankPasswords(t *testing.T) {
	path := envPath(t)
	writeTestEnv(t, path, "# existing settings\nLLM_API_KEY=\nOPENCODE_PASSWORD=\n", 0600)

	env, err := LoadEnv(path)
	if err != nil {
		t.Fatalf("LoadEnv(%q): %v", path, err)
	}
	if env == nil {
		t.Fatal("LoadEnv returned a nil Env")
	}
	if env.LLMAPIKey != "" {
		t.Errorf("LLMAPIKey = %q, want blank", env.LLMAPIKey)
	}
	for name, value := range map[string]string{
		"OpenCodePassword": env.OpenCodePassword,
		"HermesPassword":   env.HermesPassword,
	} {
		if !secretPattern.MatchString(value) {
			t.Errorf("%s = %q, want 48 lowercase hex chars", name, value)
		}
	}
	if env.OpenCodePassword == env.HermesPassword {
		t.Error("the two generated passwords are identical")
	}

	// The whole file, including the bash-compatible header, is rewritten.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "# agent-sandbox settings for test-id - edit these values, then rerun\n" +
		"# 'agent-sandbox run' in the project directory this instance belongs to.\n" +
		"# This file stays on the host: the VM cannot see it.\n" +
		"\n" +
		"# API key sent to the LLM at --local-llm-host. Leave empty for an LLM that needs no key.\n" +
		"LLM_API_KEY=\n" +
		"\n" +
		"# Password for the OpenCode UI and API (Basic auth user 'opencode').\n" +
		"# Change it here and rerun 'agent-sandbox run' to apply it.\n" +
		"OPENCODE_PASSWORD=" + env.OpenCodePassword + "\n" +
		"\n" +
		"# Password for the Hermes web UI sign-in (username 'admin').\n" +
		"# Change it here and rerun 'agent-sandbox run --agent hermes' to apply it.\n" +
		"HERMES_PASSWORD=" + env.HermesPassword + "\n"
	if string(data) != want {
		t.Errorf("rewritten file =\n%s\nwant\n%s", data, want)
	}

	// A second load reuses the stored secrets rather than regenerating them.
	again, err := LoadEnv(path)
	if err != nil {
		t.Fatalf("second LoadEnv: %v", err)
	}
	if again.OpenCodePassword != env.OpenCodePassword || again.HermesPassword != env.HermesPassword {
		t.Errorf("second load changed passwords: %+v, want %+v", again, env)
	}

	// An absent file is created (with its parent directories) on load.
	missing := envPath(t)
	created, err := LoadEnv(missing)
	if err != nil {
		t.Fatalf("LoadEnv on missing file: %v", err)
	}
	if !secretPattern.MatchString(created.OpenCodePassword) || !secretPattern.MatchString(created.HermesPassword) {
		t.Errorf("missing file generated passwords %+v, want 48 lowercase hex", created)
	}
	if _, err := os.Stat(missing); err != nil {
		t.Errorf("LoadEnv did not create %q: %v", missing, err)
	}
}

func TestLoadEnvLastAssignmentWins(t *testing.T) {
	path := envPath(t)
	// Each load rewrites the file, so give every phase the same original input
	// plus one final assignment to test.
	content := func(last string) string {
		return "# ignored comment\n" +
			"OPENCODE_PASSWORD=one\n" +
			"OPENCODE_PASSWORD=first-ignored\n" +
			" \tOPENCODE_PASSWORD=two  \t\n" +
			last
	}
	load := func(last string) *Env {
		t.Helper()
		writeTestEnv(t, path, content(last), 0600)
		env, err := LoadEnv(path)
		if err != nil {
			t.Fatalf("LoadEnv(%q): %v", last, err)
		}
		return env
	}

	env := load("")
	if env.OpenCodePassword != "two" {
		t.Errorf("OpenCodePassword = %q, want %q (last assignment, trailing whitespace trimmed)", env.OpenCodePassword, "two")
	}
	if env.HermesPassword == "" || !secretPattern.MatchString(env.HermesPassword) {
		t.Errorf("HermesPassword = %q, want generated secret", env.HermesPassword)
	}

	// Surrounding quotes are stripped; trailing whitespace is trimmed first.
	env = load("OPENCODE_PASSWORD=\"three four\"  \n")
	if env.OpenCodePassword != "three four" {
		t.Errorf("OpenCodePassword = %q, want %q", env.OpenCodePassword, "three four")
	}

	// Leading whitespace before the key and before '=' is ignored, but the
	// value itself starts immediately after '=' (as in the awk reference).
	env = load("\tOPENCODE_PASSWORD\t='five six'\r\n")
	if env.OpenCodePassword != "five six" {
		t.Errorf("OpenCodePassword = %q, want %q", env.OpenCodePassword, "five six")
	}

	// A blank final assignment beats an earlier value and triggers generation.
	env = load("OPENCODE_PASSWORD=   \n")
	if !secretPattern.MatchString(env.OpenCodePassword) || env.OpenCodePassword == "five six" {
		t.Errorf("OpenCodePassword = %q, want freshly generated secret", env.OpenCodePassword)
	}
}

func TestValidateAPIKey(t *testing.T) {
	for _, key := range []string{"", "abc._:+/=-", "sk-ABC123._:+/=-", strings.Repeat("z", 200)} {
		if err := ValidateAPIKey(key); err != nil {
			t.Errorf("ValidateAPIKey(%q) = %v, want nil", key, err)
		}
	}
	for _, key := range []string{"bad key!", "a\nb", "key#1", "é"} {
		err := ValidateAPIKey(key)
		if !errors.Is(err, ErrAPIKeyChars) {
			t.Errorf("ValidateAPIKey(%q) = %v, want ErrAPIKeyChars", key, err)
		}
		if err != nil && !strings.Contains(err.Error(), ". _ : + / = -") {
			t.Errorf("ErrAPIKeyChars message %q does not list the allowed characters", err)
		}
	}

	// LoadEnv applies the same validation to the value it reads.
	path := envPath(t)
	writeTestEnv(t, path, "LLM_API_KEY=bad key!\nOPENCODE_PASSWORD=fixed\n", 0600)
	if _, err := LoadEnv(path); !errors.Is(err, ErrAPIKeyChars) {
		t.Errorf("LoadEnv with a bad key = %v, want ErrAPIKeyChars", err)
	}
}

func TestEnvFileNeverWorldReadable(t *testing.T) {
	path := envPath(t)
	writeTestEnv(t, path, "OPENCODE_PASSWORD=fixed\nHERMES_PASSWORD=fixed\n", 0644)

	if _, err := LoadEnv(path); err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("mode after LoadEnv = %04o, want 0600", mode)
	}

	want := &Env{LLMAPIKey: "abc._:+/=-", OpenCodePassword: "one", HermesPassword: "two"}
	if err := WriteEnv(path, want); err != nil {
		t.Fatalf("WriteEnv: %v", err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("mode after WriteEnv = %04o, want 0600", mode)
	}
	got, err := LoadEnv(path)
	if err != nil {
		t.Fatalf("LoadEnv after WriteEnv: %v", err)
	}
	if *got != *want {
		t.Errorf("round trip = %+v, want %+v", got, want)
	}
}
