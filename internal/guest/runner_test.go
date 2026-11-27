package guest

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type recordingRunner struct {
	calls []string
	err   error
}

func (r *recordingRunner) Exec(user, cmd string, quiet bool) (string, error) {
	r.calls = append(r.calls, user+"|"+cmd)
	if r.err != nil {
		return "", r.err
	}
	return "", nil
}
func (r *recordingRunner) StreamOut(user, cmd string, w io.Writer) error {
	r.calls = append(r.calls, user+"|"+cmd+"|stream")
	if r.err != nil {
		return r.err
	}
	return nil
}

func (r *recordingRunner) CopyToVM(src, dest, mode string) error {
	r.calls = append(r.calls, "copy|"+src+"|"+dest+"|"+mode)
	return nil
}

func captureSSH(t *testing.T) (*[]string, *[]string) {
	t.Helper()
	oldSSH, oldSCP := sshExec, scpExec
	var sshArgs, scpArgs []string
	t.Cleanup(func() { sshExec, scpExec = oldSSH, oldSCP })
	sshExec = func(args []string) (string, error) {
		sshArgs = append(sshArgs, args...)
		return "ok\n", nil
	}
	scpExec = func(args []string) (string, error) {
		scpArgs = append(scpArgs, args...)
		return "", nil
	}
	return &sshArgs, &scpArgs
}

// TestSSHRunnerMatchesBashRaw freezes the ssh argv against `_ssh_raw`,
// including -tt, the cd/exec wrapper and printf %q quoting.
func TestSSHRunnerMatchesBashRaw(t *testing.T) {
	sshArgs, _ := captureSSH(t)
	var logs []string
	r := &SSHRunner{Key: "/state/key", Port: 2222, Logf: func(s string) { logs = append(logs, s) }}

	out, err := r.Exec("agent", "echo ok", false)
	if err != nil || out != "ok\n" {
		t.Fatalf("Exec = %q, %v", out, err)
	}
	want := []string{
		"-tt", "-i", "/state/key", "-p", "2222",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"agent@127.0.0.1",
		"cd /home/agent/workdir 2>/dev/null || true; exec bash -lc echo\\ ok",
	}
	if !reflect.DeepEqual(*sshArgs, want) {
		t.Fatalf("ssh argv = %q, want %q", *sshArgs, want)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "echo ok") {
		t.Fatalf("log lines = %q", logs)
	}

	before := len(*sshArgs)
	if _, err := r.Exec("agent", "echo ok", true); err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 {
		t.Fatalf("quiet=true logged: %q", logs)
	}
	if !reflect.DeepEqual((*sshArgs)[before:], want) {
		t.Fatalf("quiet ssh argv = %q, want %q", (*sshArgs)[before:], want)
	}
}

// TestSSHStreamOutSeparatesStdoutFromStderr: stdout is streamed byte-for-byte
// to the writer while SSH warnings stay on stderr and only surface on error.
func TestSSHStreamOutSeparatesStdoutFromStderr(t *testing.T) {
	old := sshStream
	t.Cleanup(func() { sshStream = old })
	var argv []string
	sshStream = func(args []string, w io.Writer) error {
		argv = append(argv, args...)
		_, _ = w.Write([]byte("TAR\x00BYTES"))
		return errors.New("ssh: exit status 1: Warning: Permanently added 127.0.0.1")
	}
	var logs []string
	r := &SSHRunner{Key: "/key", Port: 2222, Logf: func(s string) { logs = append(logs, s) }}
	var buf bytes.Buffer
	err := r.StreamOut("agent", "tar -czf - .", &buf)
	if buf.String() != "TAR\x00BYTES" {
		t.Fatalf("streamed stdout = %q, want the payload verbatim", buf.String())
	}
	if err == nil || !strings.Contains(err.Error(), "Permanently added") {
		t.Fatalf("stderr error = %v, want the SSH warning", err)
	}
	if len(logs) != 0 {
		t.Fatalf("StreamOut logged %q; it must be quiet", logs)
	}
	want := []string{
		"-i", "/key", "-p", "2222",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"agent@127.0.0.1",
		"tar -czf - .",
	}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("stream ssh argv = %q, want %q", argv, want)
	}
}

// TestStreamOutArgvHasNoPTYOrWrapper catches the corruption that stub-seamed
// tests cannot see: a remote PTY applies ONLCR/ICRNL to the tar.gz bytes.
// StreamOut must pass the command bare over a non-PTY ssh; Exec keeps -tt and
// the cd/exec bash wrapper for text-command parity.
func TestStreamOutArgvHasNoPTYOrWrapper(t *testing.T) {
	old := sshStream
	t.Cleanup(func() { sshStream = old })
	var argv []string
	sshStream = func(args []string, w io.Writer) error {
		argv = append([]string(nil), args...)
		return nil
	}
	r := &SSHRunner{Key: "/key", Port: 2222}
	if err := r.StreamOut("agent", "tar -czf - .", io.Discard); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-i", "/key", "-p", "2222",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"agent@127.0.0.1",
		"tar -czf - .",
	}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("stream ssh argv = %q, want %q", argv, want)
	}
	for _, a := range argv {
		if a == "-tt" || strings.Contains(a, "exec bash") || strings.Contains(a, GuestWorkdir) {
			t.Fatalf("stream ssh argv has a PTY or bash wrapper: %q", argv)
		}
	}

	// Exec must remain byte-for-byte identical to the bash transport.
	sshArgs, _ := captureSSH(t)
	if _, err := r.Exec("agent", "echo ok", false); err != nil {
		t.Fatal(err)
	}
	execArgv := *sshArgs
	if len(execArgv) != len(want)+1 || execArgv[0] != "-tt" {
		t.Fatalf("Exec argv changed: %q", execArgv)
	}
	// Same identity/strict options and target; only Exec adds -tt + wrapper.
	if !reflect.DeepEqual(execArgv[1:9], want[:8]) || execArgv[9] != want[8] {
		t.Fatalf("Exec ssh options differ from StreamOut: %q vs %q", execArgv, want)
	}
	if !strings.Contains(execArgv[len(execArgv)-1], "exec bash -lc") {
		t.Fatalf("Exec lost its bash wrapper: %q", execArgv)
	}
}

// TestStreamOutRoundTripsBinaryThroughSSHSeam exercises the real streaming
// plumbing with a fake ssh executable: CRLF/NUL/high bytes survive verbatim
// and stderr never lands in the writer, the way a tar.gz backup must.
func TestStreamOutRoundTripsBinaryThroughSSHSeam(t *testing.T) {
	payload := []byte{0x1f, 0x8b, '\n', '\r', '\n', 0x00, 0xff, '\n', 0x80}
	dir := t.TempDir()
	payloadPath := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(payloadPath, payload, 0600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "ssh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat \"$FAKE_SSH_PAYLOAD\"\nprintf 'Permanently added 127.0.0.1\\n' >&2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_SSH_PAYLOAD", payloadPath)

	r := &SSHRunner{Key: "/key", Port: 2222}
	var buf bytes.Buffer
	if err := r.StreamOut("agent", "cat payload.bin", &buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), payload) {
		t.Fatalf("streamed % x, want % x", buf.Bytes(), payload)
	}
}

func TestSSHStripsNewlinesAndQuotes(t *testing.T) {
	sshArgs, _ := captureSSH(t)
	r := NewSSHRunner("/key", 2222)
	if _, err := r.Exec("root", "mkdir -p /tmp\n; echo 'hi'", false); err != nil {
		t.Fatal(err)
	}
	last := (*sshArgs)[len(*sshArgs)-1]
	want := `cd /home/agent/workdir 2>/dev/null || true; exec bash -lc mkdir\ -p\ /tmp\;\ echo\ \'hi\'`
	if last != want {
		t.Fatalf("remote command = %q, want %q", last, want)
	}
}

func TestCopyToVMUsesSCPThenRemoteChmod(t *testing.T) {
	sshArgs, scpArgs := captureSSH(t)
	r := NewSSHRunner("/key", 2222)
	if err := r.CopyToVM("/state/firewall.nft", "/etc/sandbox/firewall.nft", "0644"); err != nil {
		t.Fatal(err)
	}
	wantSCP := []string{
		"-i", "/key", "-P", "2222",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"/state/firewall.nft", "root@127.0.0.1:/etc/sandbox/firewall.nft",
	}
	if !reflect.DeepEqual(*scpArgs, wantSCP) {
		t.Fatalf("scp argv = %q, want %q", *scpArgs, wantSCP)
	}
	last := (*sshArgs)[len(*sshArgs)-1]
	if !strings.Contains(last, `chmod\ 0644\ \'/etc/sandbox/firewall.nft\'`) {
		t.Fatalf("remote command = %q", last)
	}
}

func TestMountWorkdirAndConfigureVMEnv(t *testing.T) {
	old := VirtiofsdLog
	t.Cleanup(func() { VirtiofsdLog = old })
	SetVirtiofsdLog("/state/virtiofsd.log")

	r := &recordingRunner{}
	if err := MountWorkdir(r, true); err != nil {
		t.Fatal(err)
	}
	wantMount := "mkdir -p /home/agent/workdir ; modprobe virtiofs 2>/dev/null || true ; " +
		"if mountpoint -q /home/agent/workdir; then mount -o remount,ro -t virtiofs workdir /home/agent/workdir; " +
		"else mount -o ro -t virtiofs workdir /home/agent/workdir; fi"
	if r.calls[0] != "root|"+wantMount {
		t.Fatalf("mount command = %q, want %q", r.calls[0], wantMount)
	}

	r = &recordingRunner{}
	if err := MountWorkdir(r, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.calls[0], "mount -o  -t") || !strings.Contains(r.calls[0], "remount,rw") ||
		!strings.Contains(r.calls[0], "else mount -t virtiofs workdir") {
		t.Fatalf("rw mount command = %q", r.calls[0])
	}

	r = &recordingRunner{err: errors.New("mount failed")}
	if err := MountWorkdir(r, true); err == nil || !strings.Contains(err.Error(), "/state/virtiofsd.log") {
		t.Fatalf("mount error = %v, want the virtiofsd log path", err)
	}

	r = &recordingRunner{}
	if err := ConfigureVMEnv(r, "on"); err != nil {
		t.Fatal(err)
	}
	wantEnv := "printf '' > /etc/environment" +
		" && echo 'RESTRICT_NETWORK=on' >> /etc/environment" +
		" && echo 'QEMU_PROXY_IP=10.0.2.100' >> /etc/environment" +
		" && echo 'LOCAL_LLM_PORT=11434' >> /etc/environment" +
		" && echo 'LOCAL_LLM_URL_BASE=http://10.0.2.100:11434' >> /etc/environment" +
		" && echo 'LOCAL_LLM_URL_FULL=http://10.0.2.100:11434/v1' >> /etc/environment" +
		" && echo 'DOCKER_REGISTRY=10.0.2.100:5000' >> /etc/environment"
	if r.calls[0] != "root|"+wantEnv {
		t.Fatalf("environment command = %q, want %q", r.calls[0], wantEnv)
	}
}

func TestWaitSSH(t *testing.T) {
	old := guestSleep
	t.Cleanup(func() { guestSleep = old })
	sleeps := 0
	guestSleep = func(time.Duration) { sleeps++ }

	if err := WaitSSH(&recordingRunner{}, nil); err != nil {
		t.Fatal(err)
	}
	if sleeps != 0 {
		t.Fatalf("successful SSH wait slept %d times", sleeps)
	}
	r := &recordingRunner{err: errors.New("refused")}
	if err := WaitSSH(r, nil); err == nil || !strings.Contains(err.Error(), "VM SSH did not come up") {
		t.Fatalf("failed SSH wait = %v", err)
	}
	if sleeps != 20 || len(r.calls) != 20 {
		t.Fatalf("failed SSH wait: %d attempts, %d sleeps", len(r.calls), sleeps)
	}
}

func TestBashQuoteSafeAlphabet(t *testing.T) {
	cases := map[string]string{
		"":                   "''",
		"echo ok":            `echo\ ok`,
		"a,b":                `a\,b`,
		"remount,ro":         `remount\,ro`,
		"$HOME":              `\$HOME`,
		"abcABC019_@%+=:./-": "abcABC019_@%+=:./-",
	}
	for in, want := range cases {
		if got := bashQuote(in); got != want {
			t.Errorf("bashQuote(%q) = %q, want %q", in, got, want)
		}
	}
}
