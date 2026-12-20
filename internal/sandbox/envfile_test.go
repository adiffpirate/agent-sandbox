package sandbox

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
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
		"# Values the appliance writes carry an asb64: marker (base64) so any character\n" +
		"# round-trips; a plaintext edit is read with the legacy rules (matching\n" +
		"# surrounding quotes stripped, trailing spaces trimmed). Rerun the box to apply.\n" +
		"OPENCODE_PASSWORD=asb64:" + base64.StdEncoding.EncodeToString([]byte(env.OpenCodePassword)) + "\n" +
		"\n" +
		"# Password for the Hermes web UI sign-in (username 'admin').\n" +
		"# Same asb64: marker rule as the line above. Rerun the box to apply it.\n" +
		"HERMES_PASSWORD=asb64:" + base64.StdEncoding.EncodeToString([]byte(env.HermesPassword)) + "\n"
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

// TestEnvPasswordRoundTripExotic pins the operator-chosen password's storage
// contract: whatever the user sets — surrounding quotes, leading/trailing
// spaces, backslashes, UTF-8 — comes back byte-identical through WriteEnv and
// LoadEnv, because the plaintext parser strips matching surrounding quotes and
// trims trailing whitespace. New writes therefore carry the asb64: marker.
// Legacy plaintext files keep loading with the old semantics, and a corrupted
// marker degrades to the raw value instead of bricking the box.
func TestEnvPasswordRoundTripExotic(t *testing.T) {
	path := envPath(t)
	oc := ` pa"ss wör\d-1 `
	hm := `hé"\\'x`
	if err := WriteEnv(path, &Env{LLMAPIKey: "", OpenCodePassword: oc, HermesPassword: hm}); err != nil {
		t.Fatalf("WriteEnv: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "OPENCODE_PASSWORD=asb64:") {
		t.Errorf("written env file lacks the asb64 marker:\n%s", raw)
	}
	env, err := LoadEnv(path)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	if env.OpenCodePassword != oc {
		t.Errorf("OpenCode password round-trip = %q, want %q", env.OpenCodePassword, oc)
	}
	if env.HermesPassword != hm {
		t.Errorf("Hermes password round-trip = %q, want %q", env.HermesPassword, hm)
	}

	// Legacy plaintext: old semantics untouched (quote strip + trailing trim).
	writeTestEnv(t, path, "LLM_API_KEY=\nOPENCODE_PASSWORD=\"legacy-pw\"\nHERMES_PASSWORD=trim-me   \n", 0600)
	env, err = LoadEnv(path)
	if err != nil {
		t.Fatalf("LoadEnv legacy: %v", err)
	}
	if env.OpenCodePassword != "legacy-pw" || env.HermesPassword != "trim-me" {
		t.Errorf("legacy load = %q / %q, want legacy-pw / trim-me", env.OpenCodePassword, env.HermesPassword)
	}

	// A corrupted marker degrades to the raw value, never an error.
	writeTestEnv(t, path, "LLM_API_KEY=\nOPENCODE_PASSWORD=asb64:!!not-base64!!\n", 0600)
	env, err = LoadEnv(path)
	if err != nil {
		t.Fatalf("LoadEnv corrupted marker: %v", err)
	}
	if env.OpenCodePassword != "asb64:!!not-base64!!" {
		t.Errorf("corrupted marker loaded as %q, want the raw value", env.OpenCodePassword)
	}
}

// TestSystemdEnvValue pins the guest-channel escaping: the value is double
// quoted and only backslash and double-quote are escaped, so systemd's
// EnvironmentFile unescapes it to the exact bytes (the reference unescaper
// below mirrors man systemd.exec's double-quote rules).
func TestSystemdEnvValue(t *testing.T) {
	cases := []string{
		`plain`,
		`pa"ss`,
		`back\slash`,
		`both"\chars`,
		`wör-d1`,
		` leading and trailing `,
	}
	for _, in := range cases {
		got := SystemdEnvValue(in)
		if got[0] != '"' || got[len(got)-1] != '"' {
			t.Errorf("SystemdEnvValue(%q) = %q, want double-quoted", in, got)
			continue
		}
		if back := systemdUnescape(t, got[1:len(got)-1]); back != in {
			t.Errorf("systemd round-trip %q = %q, want %q", in, back, in)
		}
	}
}

// systemdUnescape mirrors systemd's double-quote C escapes for the subset the
// escaper emits: \\ -> \ and \" -> ".
func systemdUnescape(t *testing.T, s string) string {
	t.Helper()
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '\\', '"':
				out.WriteByte(s[i+1])
				i++
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

// TestReadEnvParsesExistingFile pins the read-only credential source: ReadEnv
// parses an existing settings file with exactly the LoadEnv semantics — the
// asb64: marker decodes byte-for-byte, legacy plaintext keeps the quote-strip
// and trailing-trim rules, and the API key is validated — while never
// generating anything and never touching the file.
func TestReadEnvParsesExistingFile(t *testing.T) {
	path := envPath(t)
	exotic := ` pa"ss wör\d-1 `
	writeTestEnv(t, path,
		"# existing settings\n"+
			"LLM_API_KEY=abc._:+/=-\n"+
			"OPENCODE_PASSWORD=asb64:"+base64.StdEncoding.EncodeToString([]byte(exotic))+"\n"+
			" \tHERMES_PASSWORD=\"legacy trim\"  \n", 0600)

	env, err := ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv(%q): %v", path, err)
	}
	if env == nil {
		t.Fatal("ReadEnv returned a nil Env")
	}
	if env.LLMAPIKey != "abc._:+/=-" {
		t.Errorf("LLMAPIKey = %q, want abc._:+/=-", env.LLMAPIKey)
	}
	if env.OpenCodePassword != exotic {
		t.Errorf("OpenCodePassword = %q, want the decoded %q", env.OpenCodePassword, exotic)
	}
	if env.HermesPassword != "legacy trim" {
		t.Errorf("HermesPassword = %q, want legacy plaintext %q (quotes stripped, trailing space trimmed)", env.HermesPassword, "legacy trim")
	}
}

// TestReadEnvMissingFile pins that a missing settings file is an error that
// wraps os.ErrNotExist and that ReadEnv creates nothing — not the file, not
// even its parent directories.
func TestReadEnvMissingFile(t *testing.T) {
	missing := envPath(t) // <tmp>/instances/test-id/.env, nothing created
	_, err := ReadEnv(missing)
	if err == nil {
		t.Fatal("ReadEnv on a missing file: want error, got nil")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadEnv error = %v, want it to wrap os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(missing); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("ReadEnv created the env file %q: %v", missing, statErr)
	}
	if _, statErr := os.Stat(filepath.Dir(filepath.Dir(missing))); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("ReadEnv created parent directories for %q: %v", missing, statErr)
	}
}

// TestReadEnvBlankPasswordsStayBlank pins the fail-closed contract: a blank
// password is reported blank (the manager/handler fail closed on it) instead
// of being replaced with a generated secret.
func TestReadEnvBlankPasswordsStayBlank(t *testing.T) {
	path := envPath(t)
	writeTestEnv(t, path, "LLM_API_KEY=\nOPENCODE_PASSWORD=\nHERMES_PASSWORD=   \n", 0600)

	env, err := ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if env.OpenCodePassword != "" {
		t.Errorf("OpenCodePassword = %q, want blank (ReadEnv must never generate)", env.OpenCodePassword)
	}
	if env.HermesPassword != "" {
		t.Errorf("HermesPassword = %q, want blank (ReadEnv must never generate)", env.HermesPassword)
	}
	if env.LLMAPIKey != "" {
		t.Errorf("LLMAPIKey = %q, want blank", env.LLMAPIKey)
	}
}

// TestReadEnvNeverWritesFile pins the read-only guarantee on the filesystem:
// repeated reads leave the bytes and the modification time exactly as they
// were, even when the file would tempt a rewrite (the mtime is pinned to a
// distinct past time so any write cannot hide behind clock resolution).
func TestReadEnvNeverWritesFile(t *testing.T) {
	path := envPath(t)
	content := "# operator edited\nLLM_API_KEY=\nOPENCODE_PASSWORD=one\nHERMES_PASSWORD=two\n"
	writeTestEnv(t, path, content, 0600)
	fixed := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, fixed, fixed); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ {
		if _, err := ReadEnv(path); err != nil {
			t.Fatalf("ReadEnv #%d: %v", i+1, err)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Errorf("env bytes changed by ReadEnv:\ngot  %q\nwant %q", data, content)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(fixed) {
		t.Errorf("env mtime changed by ReadEnv: %v, want %v", info.ModTime(), fixed)
	}
}

// TestReadEnvValidatesAPIKey pins that the shared parser's validation applies
// to the read-only path too: an unsafe key is an error, not a pass-through.
func TestReadEnvValidatesAPIKey(t *testing.T) {
	path := envPath(t)
	writeTestEnv(t, path, "LLM_API_KEY=bad key!\nOPENCODE_PASSWORD=one\n", 0600)
	if _, err := ReadEnv(path); !errors.Is(err, ErrAPIKeyChars) {
		t.Errorf("ReadEnv with a bad key = %v, want ErrAPIKeyChars", err)
	}
}

// TestReadEnvParsesLoadEnvOutput is the drift pin: whatever LoadEnv stores
// (marker-encoded passwords, generated or reused) ReadEnv must parse back to
// exactly the same Env, because the manager's credential cache reads the file
// through ReadEnv while the rest of the appliance writes it through LoadEnv.
func TestReadEnvParsesLoadEnvOutput(t *testing.T) {
	path := envPath(t)
	loaded, err := LoadEnv(path)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	read, err := ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv after LoadEnv: %v", err)
	}
	if *read != *loaded {
		t.Errorf("ReadEnv = %+v, want the LoadEnv values %+v", read, loaded)
	}
}
