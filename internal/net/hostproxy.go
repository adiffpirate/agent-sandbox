package net

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// HostProxyScript is the quoted PYEOF heredoc from start_host_proxy, hardened
// per Plan D Task 3: every tunnel target and every DNS answer is checked
// against addr_allowed so a whitelisted name cannot point the proxy (which
// runs on the host) at the private network. The tests/fixtures copy records
// this hardened form.
const HostProxyScript = `#!/usr/bin/env python3
"""Host-side whitelist proxy.
Handles:
  - HTTP/HTTPS: DNAT'd connections from VM. Reads SNI or Host header,
    checks whitelist, tunnels to real server.
  - DNS: connections prefixed with b"DNS" + length + query.
    Forwards to upstream DNS, returns response.
  - SSRF guard: never dials (or answers DNS with) a private, loopback,
    link-local, multicast, reserved or CGNAT address, even for a
    whitelisted name; resolves once and connects to the verified IP.
"""
import ipaddress, socket, struct, sys, threading

BIND_ADDR = "127.0.0.1"
BIND_PORT = int(sys.argv[1])
WHITELIST_FILE = sys.argv[2]
UPSTREAM_DNS = "8.8.8.8"

def load_whitelist():
    domains = set()
    try:
        with open(WHITELIST_FILE) as f:
            for line in f:
                line = line.strip().lower().rstrip('.')
                if line and not line.startswith('#'):
                    domains.add(line)
    except FileNotFoundError:
        pass
    return domains

def is_allowed(hostname):
    hostname = hostname.lower().rstrip('.')
    if not hostname:
        return False
    domains = load_whitelist()
    if hostname in domains:
        return True
    parts = hostname.split('.')
    for i in range(1, len(parts)):
        if '.'.join(parts[i:]) in domains:
            return True
    return False

CGNAT_NET = ipaddress.ip_network("100.64.0.0/10")

def addr_allowed(ip) -> bool:
    """False for every address the proxy must never dial. The proxy runs on
    the host, so a whitelisted name that resolves (or is written) as a
    private address would pivot the VM into the LAN. is_private no longer
    covers 100.64.0.0/10 (CGNAT) on recent Pythons, hence the explicit check."""
    try:
        addr = ipaddress.ip_address(ip)
    except ValueError:
        return False
    if (addr.is_private or addr.is_loopback or addr.is_link_local
            or addr.is_multicast or addr.is_reserved or addr.is_unspecified):
        return False
    if addr.version == 4 and addr in CGNAT_NET:
        return False
    return True

def refuse_private(host):
    print(f"refused private address {host}", file=sys.stderr, flush=True)

def allowed_targets(hostname, port):
    """Resolve once and return the public IPv4 addresses safe to dial.

    None means the name did not resolve at all; [] means every answer was
    refused. Callers connect to a returned IP, never to the hostname again,
    so no second resolution could swap in a private address (DNS rebinding).
    """
    try:
        infos = socket.getaddrinfo(hostname, port, socket.AF_INET, socket.SOCK_STREAM)
    except OSError:
        return None
    targets = []
    for _family, _type, _proto, _canon, sockaddr in infos:
        ip = sockaddr[0]
        if ip not in targets and addr_allowed(ip):
            targets.append(ip)
    return targets

def parse_sni(data):
    try:
        if len(data) < 5 or data[0] != 0x16:
            return None
        idx = 5
        if idx + 4 > len(data): return None
        idx += 4
        if idx + 2 > len(data): return None
        idx += 2
        if idx + 32 > len(data): return None
        idx += 32
        if idx >= len(data): return None
        sid_len = data[idx]
        idx += 1 + sid_len
        if idx + 2 > len(data): return None
        cs_len = struct.unpack('>H', data[idx:idx+2])[0]
        idx += 2 + cs_len
        if idx >= len(data): return None
        comp_len = data[idx]
        idx += 1 + comp_len
        if idx + 2 > len(data): return None
        ext_total = struct.unpack('>H', data[idx:idx+2])[0]
        idx += 2
        ext_end = idx + ext_total
        while idx + 4 <= ext_end:
            ext_type = struct.unpack('>H', data[idx:idx+2])[0]
            ext_len = struct.unpack('>H', data[idx+2:idx+4])[0]
            idx += 4
            if ext_type == 0x0000 and ext_len >= 5:
                entry_idx = idx + 2
                if entry_idx + 3 > idx + ext_len:
                    return None
                if data[entry_idx] != 0:
                    return None
                name_len = struct.unpack('>H', data[entry_idx+1:entry_idx+3])[0]
                return data[entry_idx+3:entry_idx+3+name_len].decode('ascii', errors='ignore')
            idx += ext_len
        return None
    except Exception:
        return None

def parse_host(data):
    try:
        text = data.decode('utf-8', errors='ignore')
        for line in text.split('\r\n'):
            s = line.strip()
            if s.lower().startswith('host:'):
                val = s[5:].strip()
                if ':' in val:
                    val = val.rsplit(':', 1)[0]
                return val
        return None
    except Exception:
        return None

def udp_resolve(query):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(5)
    try:
        s.sendto(query, (UPSTREAM_DNS, 53))
        resp, _ = s.recvfrom(4096)
        return resp
    finally:
        s.close()

def pump(src, dst):
    try:
        while True:
            data = src.recv(65536)
            if not data:
                break
            dst.sendall(data)
    except (ConnectionResetError, BrokenPipeError, OSError):
        pass
    finally:
        try:
            dst.shutdown(socket.SHUT_WR)
        except OSError:
            pass

def qname(data):
    """Return (name, offset_after_qname) for the first question in a DNS packet."""
    labels = []
    i = 12
    while i < len(data):
        length = data[i]
        if length == 0:
            i += 1
            break
        if length & 0xC0:            # compression pointer: not expected in queries
            return None, None
        labels.append(data[i + 1:i + 1 + length].decode('ascii', errors='ignore'))
        i += 1 + length
    if not labels:
        return None, None
    return '.'.join(labels).lower(), i

def nxdomain_response(query):
    """Echo the question back with rcode 3 (NXDOMAIN) and no answers."""
    header = query[:2] + b'\x81\x83' + query[4:6] + b'\x00\x00\x00\x00\x00\x00'
    return header + query[12:]

def nodata_response(query):
    """Rcode 0 with no answers: the name exists but has no record of that type."""
    header = query[:2] + b'\x81\x80' + query[4:6] + b'\x00\x00\x00\x00\x00\x00'
    return header + query[12:]

def dns_read_name(data, i):
    """Decode a possibly-compressed DNS name: (labels, offset-after) or (None, None)."""
    labels = []
    jumped = False
    next_i = None
    for _ in range(16):
        if i >= len(data):
            return None, None
        length = data[i]
        if length == 0:
            return labels, (i + 1) if not jumped else next_i
        if length & 0xC0:
            if i + 1 >= len(data):
                return None, None
            if not jumped:
                next_i = i + 2
                jumped = True
            i = struct.unpack('>H', data[i:i + 2])[0] & 0x3FFF
            continue
        if i + 1 + length > len(data):
            return None, None
        labels.append(data[i + 1:i + 1 + length])
        i += 1 + length
    return None, None

def dns_encode_name(labels):
    return b''.join(bytes([len(l)]) + l for l in labels) + b'\x00'

def filter_dns_response(name, query, resp):
    """Strip A/AAAA answers that addr_allowed refuses, so the guest-direct
    DNS path cannot hand out a private address for a whitelisted name.

    The response is returned untouched when nothing was dropped. When some
    answers were dropped the rest are re-encoded uncompressed (dropping bytes
    would dangle every compression pointer) with authority/additional removed;
    when no address record survives, or the parser meets anything it cannot
    re-emit faithfully, the client gets NXDOMAIN instead of a guess.
    """
    if len(resp) < 12:
        return nxdomain_response(query)
    qd, an = struct.unpack('>HH', resp[4:8])
    i = 12
    for _ in range(qd):
        _, j = dns_read_name(resp, i)
        if j is None or j + 4 > len(resp):
            return nxdomain_response(query)
        i = j + 4
    question = resp[12:i]
    kept = []
    dropped = False
    opaque = False
    for _ in range(an):
        labels, j = dns_read_name(resp, i)
        if labels is None or j + 10 > len(resp):
            return nxdomain_response(query)
        rtype, rclass, ttl, rdlen = struct.unpack('>HHIH', resp[j:j + 10])
        end = j + 10 + rdlen
        if end > len(resp):
            return nxdomain_response(query)
        rdata = resp[j + 10:end]
        i = end
        if (rtype == 1 and rdlen == 4) or (rtype == 28 and rdlen == 16):
            if not addr_allowed(str(ipaddress.ip_address(rdata))):
                dropped = True
                continue
            rec = rdata
        elif rtype == 5:  # CNAME: re-encode so no kept answer points at bytes we may drop
            target, k = dns_read_name(resp, j + 10)
            if target is None or k != end:
                return nxdomain_response(query)
            rec = dns_encode_name(target)
        else:
            # Other types pass through, but their bytes are only safe to copy
            # verbatim if nothing else in the response is dropped below.
            rec = rdata
            opaque = True
        kept.append((labels, rtype, rclass, ttl, rec))
    if not dropped:
        return resp
    refuse_private(name)
    if opaque or not any(rtype in (1, 28) for _labels, rtype, _class, _ttl, _rdata in kept):
        return nxdomain_response(query)
    out = resp[:2] + resp[2:4] + struct.pack('>HHHH', qd, len(kept), 0, 0) + question
    for labels, rtype, rclass, ttl, rdata in kept:
        out += dns_encode_name(labels) + struct.pack('>HHIH', rtype, rclass, ttl, len(rdata)) + rdata
    return out

def handle_dns(conn, data):
    """DNS: data = b'DNS' + 2-byte-len + query (may need more reads)."""
    try:
        payload = data[3:]
        if len(payload) < 2:
            return
        msg_len = struct.unpack('>H', payload[:2])[0]
        query = payload[2:2+msg_len]
        while len(query) < msg_len:
            chunk = conn.recv(msg_len - len(query))
            if not chunk:
                break
            query += chunk

        name, qoff = qname(query) if len(query) >= 12 else (None, None)
        if name and not is_allowed(name):
            # Fail fast instead of letting the client dial a connection the
            # HTTP/HTTPS proxy will drop anyway.
            conn.sendall(struct.pack('>H', len(nxdomain_response(query))) + nxdomain_response(query))
            return

        # Only IPv4 gets DNAT'ed to this proxy inside the VM, so an IPv6 address
        # would be a dead end: answer AAAA with NODATA and let the client use A.
        if name and qoff is not None and len(query) >= qoff + 2:
            if struct.unpack('>H', query[qoff:qoff + 2])[0] == 28:  # AAAA
                nod = nodata_response(query)
                conn.sendall(struct.pack('>H', len(nod)) + nod)
                return

        resp = filter_dns_response(name, query, udp_resolve(query))
        conn.sendall(struct.pack('>H', len(resp)) + resp)
    except Exception:
        pass
    finally:
        conn.close()

def handle_http_https(conn, data):
    """HTTP/HTTPS: DNAT'd raw connection from VM."""
    try:
        # Read only until the first complete request unit is buffered. Reading a
        # fixed number of bytes would block on the client's reply and drop the
        # connection (short curl/npm requests are under 512 bytes).
        while True:
            if data[0] == 0x16:
                if len(data) >= 5:
                    rl = struct.unpack('>H', data[3:5])[0]
                    if len(data) >= 5 + rl:
                        break
            else:
                if b'\r\n\r\n' in data:
                    break
            if len(data) >= 16384:
                break
            chunk = conn.recv(4096)
            if not chunk:
                return
            data += chunk

        if data[0] == 0x16:
            hostname = parse_sni(data)
            port = 443
        else:
            hostname = parse_host(data)
            port = 80

        if not hostname:
            conn.close()
            return

        if not is_allowed(hostname):
            conn.close()
            return

        # Resolve once and dial only the verified IP: a second getaddrinfo
        # here would reopen the DNS-rebinding window the whitelist closes,
        # and IP-literal whitelist entries take the same addr_allowed guard.
        targets = allowed_targets(hostname, port)
        if targets is None:
            print(f"cannot resolve {hostname}", file=sys.stderr, flush=True)
            conn.close()
            return
        if not targets:
            refuse_private(hostname)
            conn.close()
            return

        upstream = None
        for ip in targets:
            candidate = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            candidate.settimeout(15)
            try:
                candidate.connect((ip, port))
                upstream = candidate
                break
            except OSError:
                candidate.close()
        if upstream is None:
            conn.close()
            return
        upstream.settimeout(None)

        # Forward original bytes to real server
        upstream.sendall(data)

        t = threading.Thread(target=pump, args=(conn, upstream), daemon=True)
        t.start()
        pump(upstream, conn)
        t.join()
        conn.close()
        upstream.close()
    except Exception:
        try:
            conn.close()
        except OSError:
            pass

def handle_client(conn, addr):
    try:
        conn.settimeout(15)
        data = conn.recv(4096)
        if not data:
            conn.close()
            return
        if data.startswith(b"DNS"):
            handle_dns(conn, data)
        else:
            handle_http_https(conn, data)
    except Exception:
        try:
            conn.close()
        except OSError:
            pass

def main():
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.bind((BIND_ADDR, BIND_PORT))
    sock.listen(128)
    n = len(load_whitelist())
    print(f"Host proxy on {BIND_ADDR}:{BIND_PORT} | {n} domains | HTTP/HTTPS+DNS", flush=True)
    while True:
        conn, addr = sock.accept()
        threading.Thread(target=handle_client, args=(conn, addr), daemon=True).start()

if __name__ == '__main__':
    main()
`

// startDaemon seams for tests; production uses the shared daemon spawner.
var (
	hostProxyStart = startDaemon
	hostProxySleep = time.Sleep
)

// proxyRunning reports whether a live host proxy owns the pidfile. It used to
// mirror bash is_running's bare kill -0, but a recycled PID would keep the
// 'sites' firewall DNATing guest egress to a port nothing listens on —
// silently broken whitelist access. vm.Running instead validates
// /proc/<pid>/cmdline for the host_proxy fragment, and deletes stale pidfiles
// exactly like bash's rm after ESRCH. (internal/net → internal/vm is acyclic.)
func proxyRunning(pidFile string) bool {
	return vm.Running("host_proxy", pidFile)
}

// StartHostProxy writes the captured host CONNECT/DNS proxy and starts it as a
// detached python3 process with a pidfile, exactly as bash start_host_proxy
// does (including the 0.5 s kill -0 liveness probe and the busy-port guard).
func StartHostProxy(p Paths, ports sandbox.Ports, logf func(string)) error {
	emit := func(line string) {
		if logf != nil {
			logf(line)
		}
	}
	if proxyRunning(p.HostProxyPID) {
		emit("Host proxy already running, skipping")
		return nil
	}
	if portInUse(ports.HostProxy) {
		return fmt.Errorf("ERROR: Port %d already in use", ports.HostProxy)
	}
	emit(fmt.Sprintf("Starting host proxy on 127.0.0.1:%d (HTTP/HTTPS + DNS)...", ports.HostProxy))
	if err := os.MkdirAll(filepath.Dir(p.HostProxyScript), 0700); err != nil {
		return fmt.Errorf("create host proxy directory: %w", err)
	}
	// The bash heredoc creates the file with the default umask; the proxy is
	// launched via python3, so no executable bit is needed.
	if err := os.WriteFile(p.HostProxyScript, []byte(HostProxyScript), 0644); err != nil {
		return fmt.Errorf("write host proxy script %s: %w", p.HostProxyScript, err)
	}
	if err := hostProxyStart("python3", p.HostProxyLog, p.HostProxyPID,
		p.HostProxyScript, strconv.Itoa(ports.HostProxy), p.WhitelistFile); err != nil {
		return err
	}
	hostProxySleep(500 * time.Millisecond)
	data, err := os.ReadFile(p.HostProxyPID)
	if err != nil {
		return fmt.Errorf("ERROR: Host proxy failed to start. See %s", p.HostProxyLog)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 || syscall.Kill(pid, 0) != nil {
		if log, readErr := os.ReadFile(p.HostProxyLog); readErr == nil && len(log) > 0 {
			emit(strings.TrimRight(string(log), "\n"))
		}
		return fmt.Errorf("ERROR: Host proxy failed to start. See %s", p.HostProxyLog)
	}
	emit(fmt.Sprintf("Host proxy ready on 127.0.0.1:%d", ports.HostProxy))
	return nil
}
