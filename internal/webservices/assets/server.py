import http.server, json, io
import trafilatura
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get('Content-Length', '0'))
        body = self.rfile.read(n)
        out = trafilatura.extract(body.decode('utf-8', 'ignore'), include_title=True) or ''
        data = out.encode('utf-8')
        self.send_response(200); self.send_header('Content-Type','text/plain; charset=utf-8')
        self.send_header('Content-Length', str(len(data))); self.end_headers(); self.wfile.write(data)
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(b'ok')
http.server.HTTPServer(('0.0.0.0', 8081), H).serve_forever()
