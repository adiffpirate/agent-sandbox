package main

import (
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
)

// freePortTCP grabs an ephemeral loopback port and releases it again — the
// internal/net freePort pattern.
func freePortTCP(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// TestCheckWebPipePortsRefusesBusyPort: serve must refuse boot when any of
// the three host-global web pipe ports is already owned, with the
// "Port %d already in use" family message internal/net uses — the panel
// starts before the containers, so the daemon would only hit the clash later.
func TestCheckWebPipePortsRefusesBusyPort(t *testing.T) {
	tests := []struct {
		name string
		set  func(cfg *config.ServerConfig, port int)
	}{
		{"searxng", func(c *config.ServerConfig, p int) { c.SearxngPort = p }},
		{"tor socks", func(c *config.ServerConfig, p int) { c.TorSocksPort = p }},
		{"reader", func(c *config.ServerConfig, p int) { c.ReaderPort = p }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			busy, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer busy.Close()
			port := busy.Addr().(*net.TCPAddr).Port

			cfg := &config.ServerConfig{
				SearxngPort:  freePortTCP(t),
				TorSocksPort: freePortTCP(t),
				ReaderPort:   freePortTCP(t),
			}
			tc.set(cfg, port)

			err = checkWebPipePorts(cfg)
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(port)) ||
				!strings.Contains(err.Error(), "already in use") {
				t.Fatalf("checkWebPipePorts with busy %d = %v, want the busy-port family", port, err)
			}
		})
	}
}

func TestCheckWebPipePortsPassesWhenFree(t *testing.T) {
	cfg := &config.ServerConfig{
		SearxngPort:  freePortTCP(t),
		TorSocksPort: freePortTCP(t),
		ReaderPort:   freePortTCP(t),
	}
	if err := checkWebPipePorts(cfg); err != nil {
		t.Errorf("checkWebPipePorts with free ports = %v, want nil", err)
	}
}
