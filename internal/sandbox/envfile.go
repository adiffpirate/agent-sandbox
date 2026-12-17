package sandbox

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
)

// passwordMarker prefixes the base64 form of an operator-chosen password in
// the host settings file. The plaintext parser (envValue) strips matching
// surrounding quotes and trims trailing whitespace, so a faithful store of an
// arbitrary value needs a marker. Legacy plaintext lines (no marker) keep the
// old semantics, and a corrupted marker degrades to the raw value instead of
// bricking the box.
const passwordMarker = "asb64:"

func encodePassword(v string) string {
	if v == "" {
		return ""
	}
	return passwordMarker + base64.StdEncoding.EncodeToString([]byte(v))
}

func decodePassword(v string) string {
	if !strings.HasPrefix(v, passwordMarker) {
		return v
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(v, passwordMarker))
	if err != nil {
		return v
	}
	return string(raw)
}

// SystemdEnvValue renders a secret for a systemd EnvironmentFile: double
// quoted, with backslash and double-quote escaped (plus the control escapes
// as a belt), so systemd unescapes it to the exact bytes. A newline cannot
// ride an env file at all; the route refuses those before a secret gets here.
func SystemdEnvValue(v string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range v {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Env is the set of secrets kept in a sandbox's host-side settings file.
type Env struct {
	LLMAPIKey        string
	OpenCodePassword string
	HermesPassword   string
}

// ErrAPIKeyChars is returned when an API key contains a character that cannot
// be embedded safely in the in-VM OpenCode JSON configuration.
var (
	ErrAPIKeyChars = errors.New("LLM_API_KEY uses unsupported characters: letters, digits and . _ : + / = - only")

	apiKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:+/=-]+$`)
	// POSIX [[:space:]], used by the reference awk parser for leading space.
	leadingSpace = " \t\r\n\v\f"
)

// RandomSecret returns a fresh 48-character lowercase hex password, the same
// shape as the bash implementation's 24 bytes from /dev/urandom.
func RandomSecret() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Errorf("generate random secret: %w", err))
	}
	return hex.EncodeToString(b)
}

// ValidateAPIKey checks the deliberately narrow API-key alphabet. A blank key
// is valid: some local LLMs need no key.
func ValidateAPIKey(key string) error {
	if key == "" || apiKeyPattern.MatchString(key) {
		return nil
	}
	return ErrAPIKeyChars
}

// LoadEnv reads a settings file, generating any missing password, and rewrites
// the complete file (mode 0600) so later runs reuse the same secrets. A missing
// file is created, including its parent directories.
func LoadEnv(envFile string) (*Env, error) {
	data, err := os.ReadFile(envFile)
	e := &Env{}
	if err == nil {
		parsed, perr := parseEnvFile(data)
		if perr != nil {
			return nil, perr
		}
		e = parsed
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read settings file %s: %w", envFile, err)
	}

	// A blank password means "generate one", never "run without a password".
	if e.OpenCodePassword == "" {
		e.OpenCodePassword = RandomSecret()
	}
	if e.HermesPassword == "" {
		e.HermesPassword = RandomSecret()
	}
	if err := WriteEnv(envFile, e); err != nil {
		return nil, err
	}
	return e, nil
}

// ReadEnv parses an existing settings file without generating passwords or
// rewriting the file: blank passwords stay blank (the manager and handler
// fail closed on a missing credential instead of inventing one), and the
// file is only ever read. A missing file returns an error wrapping
// os.ErrNotExist; nothing is created, not even the parent directories. The
// parsing rules are the shared parseEnvFile helper, so ReadEnv sees exactly
// what LoadEnv would store.
func ReadEnv(envFile string) (*Env, error) {
	data, err := os.ReadFile(envFile)
	if err != nil {
		return nil, fmt.Errorf("read settings file %s: %w", envFile, err)
	}
	return parseEnvFile(data)
}

// parseEnvFile is the one parser behind LoadEnv and ReadEnv: the awk
// reference value semantics (envValue), the asb64: marker decoding, and the
// API-key validation. Keeping a single parser is what guarantees the
// read-only credential path cannot drift from the write path.
func parseEnvFile(data []byte) (*Env, error) {
	e := &Env{
		LLMAPIKey:        envValue(data, "LLM_API_KEY"),
		OpenCodePassword: decodePassword(envValue(data, "OPENCODE_PASSWORD")),
		HermesPassword:   decodePassword(envValue(data, "HERMES_PASSWORD")),
	}
	if err := ValidateAPIKey(e.LLMAPIKey); err != nil {
		return nil, err
	}
	return e, nil
}

// WriteEnv writes the complete settings file, preserving the header comments,
// with permissions 0600.
func WriteEnv(envFile string, e *Env) error {
	if e == nil {
		return errors.New("nil settings")
	}
	if err := ValidateAPIKey(e.LLMAPIKey); err != nil {
		return err
	}
	data := fmt.Sprintf(`# agent-sandbox settings for %s - edit these values, then rerun
# 'agent-sandbox run' in the project directory this instance belongs to.
# This file stays on the host: the VM cannot see it.

# API key sent to the LLM at --local-llm-host. Leave empty for an LLM that needs no key.
LLM_API_KEY=%s

# Password for the OpenCode UI and API (Basic auth user 'opencode').
# Values the appliance writes carry an asb64: marker (base64) so any character
# round-trips; a plaintext edit is read with the legacy rules (matching
# surrounding quotes stripped, trailing spaces trimmed). Rerun the box to apply.
OPENCODE_PASSWORD=%s

# Password for the Hermes web UI sign-in (username 'admin').
# Same asb64: marker rule as the line above. Rerun the box to apply it.
HERMES_PASSWORD=%s
`, envID(envFile), e.LLMAPIKey, encodePassword(e.OpenCodePassword), encodePassword(e.HermesPassword))
	if err := fsutil.WriteFileAtomic(envFile, []byte(data), 0600); err != nil {
		return fmt.Errorf("write settings file %s: %w", envFile, err)
	}
	return nil
}

// envID recovers the instance id from the settings file's location: PathsFor
// puts the file at <stateDir>/instances/<id>/.env.
func envID(envFile string) string {
	return filepath.Base(filepath.Dir(envFile))
}

// envValue mirrors the reference awk parser: the last assignment to key wins,
// leading whitespace before the key and before '=' is ignored, trailing spaces,
// tabs and carriage returns are trimmed, and matching surrounding single or
// double quotes are removed. Whitespace immediately after '=' is part of the
// value, just as in the awk reference. An empty result is reported as absent.
func envValue(data []byte, key string) string {
	var value string
	for _, line := range strings.Split(string(data), "\n") {
		s := strings.TrimLeft(line, leadingSpace)
		if !strings.HasPrefix(s, key) {
			continue
		}
		rest := strings.TrimLeft(s[len(key):], leadingSpace)
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		value = strings.TrimRight(rest[1:], " \t\r")
	}
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		value = value[1 : len(value)-1]
	}
	return value
}
