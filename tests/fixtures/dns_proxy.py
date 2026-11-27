#!/usr/bin/env python3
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
