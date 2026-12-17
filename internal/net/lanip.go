package net

import "net"

// LANIP is the host's primary LAN IPv4 address: the local address the kernel
// would source the default route from. The guest notice injects it so the
// agent can tell the user which address their forwarded apps sit behind; it
// is not a secret (the guest already sees the slirp gateway), but it is a
// guess about the network, so an empty result is honest and expected on a
// host with no usable interface — the notice then says so instead of naming
// a wrong address.
func LANIP() string {
	// A UDP dial sends no packet: asking the kernel which local address it
	// would source the default route from is instant and side-effect free.
	c, err := net.Dial("udp4", "10.255.255.255:1")
	if err == nil {
		defer c.Close()
		if ua, ok := c.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil {
			return ua.IP.String()
		}
	}
	var ips []net.IP
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				ips = append(ips, n.IP)
			}
		}
	}
	return lanIPFromIPs(ips)
}

// lanIPFromIPs picks the first non-loopback, non-link-local IPv4.
func lanIPFromIPs(ips []net.IP) string {
	for _, ip := range ips {
		if ip == nil || ip.To4() == nil {
			continue
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		return ip.String()
	}
	return ""
}
