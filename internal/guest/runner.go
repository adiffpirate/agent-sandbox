// Package guest drives commands and files inside a running sandbox VM.
package guest

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Runner is the transport used by every in-VM step. Exec returns the command's
// combined output; quiet=true only suppresses the host-side log line, never
// the command itself.
type Runner interface {
	Exec(user, cmd string, quiet bool) (string, error)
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
	scpExec = func(args []string) (string, error) {
		cmd := exec.Command("scp", args...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	guestSleep = time.Sleep
)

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

// Exec runs cmd inside the VM. Newlines are stripped as `tr -d '\n'` does in
// bash's ssh_into_vm, and the command is wrapped in the same cd/exec prefix.
func (r *SSHRunner) Exec(user, cmd string, quiet bool) (string, error) {
	cmd = strings.ReplaceAll(cmd, "\n", "")
	if !quiet && r.Logf != nil {
		r.Logf(fmt.Sprintf("Running `%s` inside VM as `%s` on port %d", cmd, user, r.Port))
	}
	args := []string{
		"-tt",
		"-i", r.Key,
		"-p", strconv.Itoa(r.Port),
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		user + "@127.0.0.1",
		"cd " + GuestWorkdir + " 2>/dev/null || true; exec bash -lc " + bashQuote(cmd),
	}
	return sshExec(args)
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
