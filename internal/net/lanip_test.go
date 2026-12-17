package net

import (
	"net"
	"testing"
)

// TestLANIPFromIPs pins the selection rule: the first non-loopback,
// non-link-local IPv4 in the list; nothing suitable yields the empty string
// (the notice then says so honestly rather than naming a wrong address).
func TestLANIPFromIPs(t *testing.T) {
	ip := net.ParseIP
	if got := lanIPFromIPs([]net.IP{ip("127.0.0.1"), ip("169.254.5.5"), ip("::1"), ip("192.168.1.50"), ip("10.0.0.5")}); got != "192.168.1.50" {
		t.Fatalf("lanIPFromIPs = %q, want 192.168.1.50", got)
	}
	if got := lanIPFromIPs(nil); got != "" {
		t.Fatalf("lanIPFromIPs(nil) = %q, want empty", got)
	}
	if got := lanIPFromIPs([]net.IP{ip("127.0.0.1"), ip("fe80::1"), ip("::1")}); got != "" {
		t.Fatalf("lanIPFromIPs(all unsuitable) = %q, want empty", got)
	}
}

// TestLANIPOnThisHost pins the contract on a real host: empty, or a parseable
// IPv4 — never a hostname, never an IPv6 literal leaking into the notice.
func TestLANIPOnThisHost(t *testing.T) {
	got := LANIP()
	if got == "" {
		return // host without a usable interface: the notice's honest line covers it
	}
	if ip := net.ParseIP(got); ip == nil || ip.To4() == nil {
		t.Fatalf("LANIP() = %q, want empty or an IPv4 literal", got)
	}
}
