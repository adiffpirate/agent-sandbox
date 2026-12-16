package net

import (
	"strconv"
	"strings"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
)

// The constants below are the bash heredocs captured byte-for-byte from
// agent-sandbox (start_host_proxy / setup_vm_firewall / guest_firewall_script).
// Go raw strings keep the python/sh backslashes and $ escapes exactly as bash
// emitted them; changing any character changes the guest-side behaviour.

// guestFirewallScript is the expanded GUESTFW heredoc.
const guestFirewallScript = `#!/bin/sh
# Installed by agent-sandbox. apply | remove | status
set -eu

NFT_FILE=/etc/sandbox/firewall.nft
DNS_UNIT=dns-proxy
FW_UNIT=sandbox-firewall

flush() {
  nft delete table ip sandbox_proxy >/dev/null 2>&1 || true
  nft delete table ip sandbox_filter >/dev/null 2>&1 || true
}

apply() {
  # QEMU's user-net lease hands out an address but no IPv4 router, and without a
  # default route the kernel's routing check fails before the DNAT below can
  # rewrite the destination, so every whitelisted connection would die. slirp
  # runs with restrict=on, so this route cannot reach the internet by itself.
  IFACE=
  [ -n "$IFACE" ] || IFACE=ens3
  ip route replace default via 10.0.2.2 dev "$IFACE" || {
    echo "agent-sandbox-firewall: cannot set a default route via 10.0.2.2 on $IFACE" >&2
    exit 1
  }

  # Fail closed: a partially loaded ruleset is no policy at all.
  flush
  nft -f "$NFT_FILE"
  nft list table ip sandbox_filter >/dev/null
  nft list table ip sandbox_proxy >/dev/null

  systemctl enable "$DNS_UNIT" "$FW_UNIT"

  # Take DNS away from systemd-resolved so nothing can reopen a path around the
  # whitelist proxy by rewriting the resolver config.
  systemctl stop systemd-resolved >/dev/null 2>&1 || true
  systemctl mask systemd-resolved >/dev/null 2>&1 || true
  chattr -i /etc/resolv.conf >/dev/null 2>&1 || true
  rm -f /etc/resolv.conf
  printf 'nameserver 127.0.0.1\n' > /etc/resolv.conf
  chmod 0644 /etc/resolv.conf
  chattr +i /etc/resolv.conf >/dev/null 2>&1 || true
  lsattr /etc/resolv.conf
}

remove() {
  IFACE=
  [ -n "$IFACE" ] || IFACE=ens3
  ip route replace default via 10.0.2.2 dev "$IFACE" 2>/dev/null || true
  systemctl disable --now "$DNS_UNIT" "$FW_UNIT" >/dev/null 2>&1 || true
  flush
  systemctl unmask systemd-resolved >/dev/null 2>&1 || true
  systemctl daemon-reload
  systemctl restart systemd-resolved >/dev/null 2>&1 || true
  chattr -i /etc/resolv.conf >/dev/null 2>&1 || true
  rm -f /etc/resolv.conf

  # Hand the VM back a resolver config instead of leaving /etc/resolv.conf
  # missing. QEMU's user-mode stack only answers name queries when its own host
  # side resolver is reachable from slirp, which a systemd-resolved stub on the
  # host is not, so without a whitelist this file is a placeholder: outbound DNS
  # is only guaranteed through the whitelist proxy.
  DNS=$(sed -n 's/^DNS=\([^ ]*\).*/\1/p' /run/systemd/netif/leases/* 2>/dev/null | head -1)
  [ -n "$DNS" ] || DNS=10.0.2.3
  printf 'nameserver %s\n' "$DNS" > /etc/resolv.conf
  chmod 0644 /etc/resolv.conf
  lsattr /etc/resolv.conf 2>/dev/null || true
}

status() {
  nft list ruleset
  lsattr /etc/resolv.conf 2>/dev/null || true
  systemctl is-active "$DNS_UNIT" "$FW_UNIT"
}

case "${1:-apply}" in
  apply)  apply ;;
  remove) remove ;;
  status) status ;;
  *) echo "usage: $0 apply|remove|status" >&2; exit 2 ;;
esac
`

// dnsProxyPy is the quoted DNSPROXY heredoc.
const dnsProxyPy = `#!/usr/bin/env python3
"""In-VM DNS helper: UDP :53 -> TCP to the host whitelist proxy."""
import socket, struct, sys, threading

# Args: <host-proxy port> [host-proxy address] [listen port]
PORT = int(sys.argv[1]) if len(sys.argv) > 1 else 14000
HOST = sys.argv[2] if len(sys.argv) > 2 else "10.0.2.100"
LISTEN_PORT = int(sys.argv[3]) if len(sys.argv) > 3 else 53

def fwd(q):
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.settimeout(5)
        s.connect((HOST, PORT))
        s.sendall(b"DNS" + struct.pack(">H", len(q)) + q)
        hdr = b""
        while len(hdr) < 2:
            chunk = s.recv(2 - len(hdr))
            if not chunk:
                return b""
            hdr += chunk
        n = struct.unpack(">H", hdr)[0]
        r = b""
        while len(r) < n:
            chunk = s.recv(n - len(r))
            if not chunk:
                return b""
            r += chunk
        return r

def handle(sock, data, addr):
    try:
        answer = fwd(data)
        if answer:
            sock.sendto(answer, addr)
    except Exception:
        pass

s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", LISTEN_PORT))
while True:
    data, addr = s.recvfrom(4096)
    threading.Thread(target=handle, args=(s, data, addr), daemon=True).start()
`

// dnsProxyUnit is the UNIT heredoc with <HostProxyPort> fixed at 14000.
const dnsProxyUnit = `[Unit]
Description=agent-sandbox DNS forwarder (127.0.0.1:53 -> host proxy)

[Service]
Type=simple
ExecStart=/usr/bin/python3 /usr/local/bin/dns_proxy.py 14000
Restart=always
RestartSec=1
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=full
ProtectHome=yes
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
AmbientCapabilities=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
`

// firewallUnit is the second UNIT heredoc (no substitutions).
const firewallUnit = `[Unit]
Description=agent-sandbox network policy
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/bin/agent-sandbox-firewall.sh apply

[Install]
WantedBy=multi-user.target
`

// firewallNFTTemplate is the NFT heredoc with the per-instance ports marked.
const firewallNFTTemplate = `table ip sandbox_proxy {
  chain out {
    type nat hook output priority -1; policy accept;
    ip daddr 10.0.2.0/24 return
    ip daddr 127.0.0.1 return
    tcp dport 80 dnat to 10.0.2.100:<HostProxyPort>
    tcp dport 443 dnat to 10.0.2.100:<HostProxyPort>
  }
}

# Default-deny for anything arriving at the VM. Outbound connections (LLM proxy,
# registry, host proxy, Docker pulls through the local registry) are covered by
# "ct state established" replies, and container traffic leaving through
# FORWARD is untouched.
table ip sandbox_filter {
  chain input {
    type filter hook input priority 0; policy drop;

    iif lo accept
    ct state established,related accept
    ct state invalid drop

    # DHCP renew on the slirp interface (nft needs 'udp' twice here).
    udp sport 67 udp dport 68 accept

    # Docker bridge DNS helper only.
    ip saddr 172.16.0.0/12 udp dport 53 accept
    ip saddr 172.16.0.0/12 tcp dport 53 accept

    # QEMU user-mode forwarding arrives from the slirp gateway (10.0.2.2):
    # SSH, plus the OpenCode port that HAProxy on the host connects to.
    ip saddr 10.0.2.2 tcp dport 22 accept
    ip saddr 10.0.2.2 tcp dport <AgentVM> accept
<ForwardAccepts>  }
}
`

// GuestFirewallScript returns the in-VM apply/remove/status script verbatim.
func GuestFirewallScript() string { return guestFirewallScript }

// DnsProxyPy returns the in-VM DNS forwarder verbatim.
func DnsProxyPy() string { return dnsProxyPy }

// DnsProxyUnit returns the dns-proxy systemd unit verbatim.
func DnsProxyUnit() string { return dnsProxyUnit }

// FirewallUnit returns the sandbox-firewall systemd unit verbatim.
func FirewallUnit() string { return firewallUnit }

// FirewallNFT renders the nft ruleset for one port family plus the sandbox's
// declared forward guest ports. Only the host proxy destination, the guest
// agent's accepted port and the declared accepts vary per sandbox slot and
// settings; an empty forward list renders the fixture byte-identically (the
// placeholder line collapses to the chain close).
func FirewallNFT(ports sandbox.Ports, guestPorts []int) string {
	var accepts strings.Builder
	for _, port := range guestPorts {
		accepts.WriteString("    ip saddr 10.0.2.2 tcp dport " + strconv.Itoa(port) + " accept\n")
	}
	return strings.NewReplacer(
		"<HostProxyPort>", strconv.Itoa(ports.HostProxy),
		"<AgentVM>", strconv.Itoa(ports.AgentVM),
		"<ForwardAccepts>", accepts.String(),
	).Replace(firewallNFTTemplate)
}
