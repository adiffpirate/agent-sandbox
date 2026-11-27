package net

import (
	"fmt"
	stdnet "net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

func fixturePath(name string) string {
	return filepath.Join("..", "..", "tests", "fixtures", name)
}

// TestHAProxyConfFixture freezes the rendered config against the bash
// haproxy_config_text heredoc, including its explanatory comments.
func TestHAProxyConfFixture(t *testing.T) {
	want, err := os.ReadFile(fixturePath("haproxy.conf"))
	if err != nil {
		t.Fatal(err)
	}
	got := HAProxyConf(sandbox.PortsForSlot(0), "127.0.0.1", 8080)
	if got != string(want) {
		t.Fatalf("HAProxyConf differs from bash fixture:\n got:\n%s\nwant:\n%s", got, want)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := stdnet.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*stdnet.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func TestStartHAProxyRejectsBusyPort(t *testing.T) {
	busy, err := stdnet.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*stdnet.TCPAddr).Port

	old := haproxyStart
	t.Cleanup(func() { haproxyStart = old })
	spawned := false
	haproxyStart = func(string, string, string, ...string) error {
		spawned = true
		return nil
	}
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	ports := sandbox.Ports{LLMProxy: port, AgentWeb: freePort(t)}
	err = StartHAProxy(p, ports, "conf", nil)
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(port)) || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("busy port error = %v", err)
	}
	if spawned {
		t.Fatal("haproxy was spawned despite a busy port")
	}
}

func TestStartHAProxyArgsAndConfig(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	ports := sandbox.Ports{LLMProxy: freePort(t), AgentWeb: freePort(t)}
	conf := HAProxyConf(ports, "127.0.0.1", 8080)

	oldStart, oldPoll := haproxyStart, listenPoll
	t.Cleanup(func() { haproxyStart, listenPoll = oldStart, oldPoll })
	listenPoll = 5 * time.Millisecond
	var gotBin, gotLog, gotPid string
	var gotArgs []string
	var fake stdnet.Listener
	haproxyStart = func(bin, logPath, pidFile string, args ...string) error {
		gotBin, gotLog, gotPid, gotArgs = bin, logPath, pidFile, append([]string(nil), args...)
		var err error
		fake, err = stdnet.Listen("tcp", stdnet.JoinHostPort("127.0.0.1", strconv.Itoa(ports.LLMProxy)))
		if err != nil {
			return err
		}
		return os.WriteFile(pidFile, []byte("4242\n"), 0600)
	}
	t.Cleanup(func() {
		if fake != nil {
			fake.Close()
		}
	})

	if err := StartHAProxy(p, ports, conf, nil); err != nil {
		t.Fatal(err)
	}
	if gotBin != "haproxy" || gotLog != p.HAProxyLog || gotPid != p.HAProxyPID {
		t.Fatalf("spawn = %q, %q, %q", gotBin, gotLog, gotPid)
	}
	wantArgs := []string{"-f", p.HAProxyConf, "-db", "-d"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("haproxy args = %q, want %q", gotArgs, wantArgs)
	}
	data, err := os.ReadFile(p.HAProxyConf)
	if err != nil || string(data) != conf {
		t.Fatalf("haproxy config was not written byte-for-byte: %v", err)
	}
	if !strings.Contains(conf, fmt.Sprintf("bind 0.0.0.0:%d", ports.LLMProxy)) {
		t.Fatalf("config has the wrong LLM port: %q", conf)
	}
}

func TestStartRegistryWritesConfAndArgs(t *testing.T) {
	p := sandbox.PathsFor(t.TempDir(), "inst-1")
	port := freePort(t)
	ports := sandbox.Ports{Registry: port}

	oldStart, oldPoll := registryStart, listenPoll
	t.Cleanup(func() { registryStart, listenPoll = oldStart, oldPoll })
	listenPoll = 5 * time.Millisecond
	var gotBin, gotLog, gotPid string
	var gotArgs []string
	var fake stdnet.Listener
	registryStart = func(bin, logPath, pidFile string, args ...string) error {
		gotBin, gotLog, gotPid, gotArgs = bin, logPath, pidFile, append([]string(nil), args...)
		var err error
		fake, err = stdnet.Listen("tcp", stdnet.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return err
		}
		return os.WriteFile(pidFile, []byte("4243\n"), 0600)
	}
	t.Cleanup(func() {
		if fake != nil {
			fake.Close()
		}
	})

	if err := StartRegistry(p, ports, nil); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"serve", p.RegistryConf}
	if !reflect.DeepEqual(gotArgs, wantArgs) || gotLog != p.RegistryLog || gotPid != p.RegistryPID {
		t.Fatalf("registry spawn = %q, %q, %q, %q", gotBin, gotArgs, gotLog, gotPid)
	}
	data, err := os.ReadFile(p.RegistryConf)
	if err != nil || string(data) != RegistryConf(p, ports) {
		t.Fatalf("registry config not written: %v", err)
	}
}

func TestRegistryConfMatchesBashText(t *testing.T) {
	p := sandbox.PathsFor("/var/lib/agent-sandbox", "id")
	ports := sandbox.PortsForSlot(0)
	want := "version: 0.1\n" +
		"log:\n" +
		"  level: debug\n" +
		"storage:\n" +
		"  filesystem:\n" +
		"    rootdirectory: " + p.RegistryDir + "\n" +
		"http:\n" +
		"  addr: :5000\n"
	if got := RegistryConf(p, ports); got != want {
		t.Fatalf("RegistryConf = %q, want %q", got, want)
	}
}
