// Package guest drives commands and files inside a running sandbox VM.
package guest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Runner is the transport used by every in-VM step. Exec returns the command's
// combined output (fine for text commands); StreamOut is the binary-safe form:
// only stdout reaches w, so SSH warnings and command stderr can never corrupt
// a tar/gzip stream. Both suppress host-side logs when quiet / by design.
type Runner interface {
	Exec(user, cmd string, quiet bool) (string, error)
	StreamOut(user, cmd string, w io.Writer) error
	CopyToVM(src, dest, mode string) error
}

// GuestWorkdir is VM_AGENT_WORKDIR in the bash implementation.
const GuestWorkdir = "/home/agent/workdir"

// SSHRunner mirrors the bash `_ssh_raw` transport.
type SSHRunner struct {
	Key  string
	Port int
	Logf func(string)
}

// NewSSHRunner returns a runner over the instance's SSH key and forwarded port.
func NewSSHRunner(sshKey string, sshPort int) Runner {
	return &SSHRunner{Key: sshKey, Port: sshPort}
}

// SetLogf attaches the host-side logger; Task 13 calls it from RunState.Logf.
func (r *SSHRunner) SetLogf(logf func(string)) {
	if r != nil {
		r.Logf = logf
	}
}

// sshExec and scpExec are seams: tests record argv instead of contacting a VM.
var (
	sshExec = func(args []string) (string, error) {
		cmd := exec.Command("ssh", args...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// sshStream keeps stderr out of the writer: OpenSSH's "Permanently added"
	// warning (and tar diagnostics) must never land in a backup archive. On a
	// non-zero exit, stderr is attached to the error for logging only.
	sshStream = func(args []string, w io.Writer) error {
		cmd := exec.Command("ssh", args...)
		cmd.Stdout = w
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("ssh: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	scpExec = func(args []string) (string, error) {
		cmd := exec.Command("scp", args...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	guestSleep = time.Sleep
)

// parsedValue extracts the single meaningful line from a quiet SSH Exec. The
// transport deliberately returns combined stdout+stderr, so OpenSSH's
// "Permanently added ... to the list of known hosts" banner and the PTY's
// "Connection to ... closed." footer can surround the real value. Returning
// them verbatim used to turn a build-info path into a multi-line command and
// break the agent install with exit 127.
func parsedValue(out string) string {
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "Permanently added") ||
			strings.HasPrefix(line, "Connection to ") {
			continue
		}
		return line
	}
	return ""
}

// bashQuote reproduces `printf '%q' "$cmd"` from the bash transport: shell-safe
// characters are left alone, everything else is backslash-escaped, and strings
// containing control characters use bash's $'...' form.
func bashQuote(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			var b strings.Builder
			b.WriteString("$'")
			for _, c := range s {
				switch c {
				case '\a':
					b.WriteString(`\a`)
				case '\b':
					b.WriteString(`\b`)
				case '\t':
					b.WriteString(`\t`)
				case '\n':
					b.WriteString(`\n`)
				case '\v':
					b.WriteString(`\v`)
				case '\f':
					b.WriteString(`\f`)
				case '\r':
					b.WriteString(`\r`)
				case '\'':
					b.WriteString(`\'`)
				case '\\':
					b.WriteString(`\\`)
				default:
					if c < 0x20 || c == 0x7f {
						b.WriteString(fmt.Sprintf(`\x%02x`, c))
					} else {
						b.WriteRune(c)
					}
				}
			}
			b.WriteString("'")
			return b.String()
		}
	}
	var b strings.Builder
	for _, r := range s {
		if isShellSafe(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('\\')
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isShellSafe is bash's printf %q "no quoting needed" alphabet.
func isShellSafe(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune("_@%+=:./-", r)
}

// sshArgs builds Exec's argv: newlines are stripped as `tr -d '\n'` does in
// bash's ssh_into_vm and the command is wrapped in the same cd/exec prefix.
// StreamOut deliberately uses streamSSHArgs instead (no PTY, no wrapper).
func (r *SSHRunner) sshArgs(user, cmd string) []string {
	cmd = strings.ReplaceAll(cmd, "\n", "")
	return []string{
		"-tt",
		"-i", r.Key,
		"-p", strconv.Itoa(r.Port),
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		user + "@127.0.0.1",
		"cd " + GuestWorkdir + " 2>/dev/null || true; exec bash -lc " + bashQuote(cmd),
	}
}

// Exec runs cmd inside the VM and returns its combined output.
func (r *SSHRunner) Exec(user, cmd string, quiet bool) (string, error) {
	clean := strings.ReplaceAll(cmd, "\n", "")
	if !quiet && r.Logf != nil {
		r.Logf(fmt.Sprintf("Running `%s` inside VM as `%s` on port %d", clean, user, r.Port))
	}
	return sshExec(r.sshArgs(user, cmd))
}

// streamSSHArgs builds StreamOut's binary-safe argv. Unlike sshArgs it has no
// -tt and no cd/exec bash wrapper: a remote PTY's line discipline translates
// LF to CRLF (ONLCR) on output and CRLF to LF (ICRNL) on input, which corrupts
// tar/gzip payloads. ssh runs the bare command in the user's remote shell
// without allocating a PTY. The identity and strict-host-key options are
// identical to Exec's (keep both lists in sync).
func (r *SSHRunner) streamSSHArgs(user, cmd string) []string {
	return []string{
		"-i", r.Key,
		"-p", strconv.Itoa(r.Port),
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		user + "@127.0.0.1",
		cmd,
	}
}

// StreamOut runs cmd inside the VM and writes only its stdout to w. It never
// logs the command (the payload may be binary), never merges stderr into the
// stream, and never allocates a PTY.
func (r *SSHRunner) StreamOut(user, cmd string, w io.Writer) error {
	if r == nil {
		return errors.New("nil SSH runner")
	}
	if w == nil {
		return errors.New("nil output writer")
	}
	return sshStream(r.streamSSHArgs(user, cmd), w)
}

// CopyToVM mirrors bash's copy_to_vm: scp the file, then set its mode with a
// remote chmod (scp does not preserve the local mode).
func (r *SSHRunner) CopyToVM(src, dest, mode string) error {
	if _, err := scpExec([]string{
		"-i", r.Key,
		"-P", strconv.Itoa(r.Port),
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		src, "root@127.0.0.1:" + dest,
	}); err != nil {
		return fmt.Errorf("ERROR: could not copy %s into the VM: %w", filepath.Base(src), err)
	}
	if _, err := r.Exec("root", fmt.Sprintf("chmod %s '%s'", mode, dest), false); err != nil {
		return fmt.Errorf("ERROR: could not set permissions on %s in the VM: %w", dest, err)
	}
	return nil
}

// WaitSSH waits for a usable SSH connection: 20 attempts, five seconds apart,
// as in bash's wait_for_ssh.
func WaitSSH(r Runner, logf func(string)) error {
	for tries := 20; tries > 0; tries-- {
		if _, err := r.Exec("agent", "echo ok", true); err == nil {
			if logf != nil {
				logf("VM SSH is alive")
			}
			return nil
		}
		if logf != nil {
			logf("Waiting for VM SSH...")
		}
		guestSleep(5 * time.Second)
	}
	return errors.New("VM SSH did not come up.")
}
