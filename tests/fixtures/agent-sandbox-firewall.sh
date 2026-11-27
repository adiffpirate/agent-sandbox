#!/bin/sh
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
