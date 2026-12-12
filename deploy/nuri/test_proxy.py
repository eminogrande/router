"""Reproduce the nginx 502 from #37 without submitting a payment or using customer data."""
import http.client
from http.server import BaseHTTPRequestHandler, HTTPServer
import pathlib
import shutil
import socket
import subprocess
import tempfile
import threading
import time
import unittest


class Stub(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        self.send_response(200)
        self.send_header("X-Routing-Details", "x" * 9500)
        self.send_header("X-Request-ID", "local-test")
        self.send_header("X-Payment-Rail", "x402")
        self.send_header("Payment-Response", "synthetic")
        self.end_headers()
        self.wfile.write(b"OK")


@unittest.skipUnless(shutil.which("nginx"), "requires nginx")
class ProxyTest(unittest.TestCase):
    def test_receipt_headers(self):
        with tempfile.TemporaryDirectory() as tmp, HTTPServer(("127.0.0.1", 0), Stub) as source:
            threading.Thread(target=source.serve_forever, daemon=True).start()
            self.addCleanup(source.shutdown)
            for limit, status in (("4k", 502), ("32k", 200)):
                with socket.socket() as sock:
                    sock.bind(("127.0.0.1", 0))
                    port = sock.getsockname()[1]
                cfg = pathlib.Path(tmp, "nginx.conf")
                cfg.write_text(f"""daemon off; master_process off;
pid {tmp}/pid;
error_log {tmp}/errors;
events {{}}
http {{
    access_log off;
    server {{
        listen 127.0.0.1:{port};
        location / {{
            proxy_pass http://127.0.0.1:{source.server_port};
            proxy_buffering off;
            proxy_buffer_size {limit};
            proxy_buffers 8 16k;
            proxy_busy_buffers_size 64k;
            proxy_intercept_errors off;
            proxy_next_upstream off;
        }}
    }}
}}
""")
                with subprocess.Popen(["nginx", "-p", tmp, "-c", str(cfg)]) as nginx:
                    try:
                        for _ in range(50):
                            conn = http.client.HTTPConnection("127.0.0.1", port, timeout=2)
                            try:
                                conn.request("POST", "/v1/chat/completions")
                                break
                            except ConnectionRefusedError:
                                conn.close()
                                time.sleep(.04)
                        res = conn.getresponse()
                        self.assertEqual(res.status, status)
                        if status == 200:
                            self.assertEqual(res.read(), b"OK")
                            self.assertEqual(res.getheader("X-Request-ID"), "local-test")
                            self.assertEqual(res.getheader("X-Payment-Rail"), "x402")
                            self.assertEqual(res.getheader("Payment-Response"), "synthetic")
                        else:
                            self.assertIn("too big header", pathlib.Path(tmp, "errors").read_text())
                        conn.close()
                    finally:
                        nginx.terminate()


if __name__ == "__main__":
    unittest.main()
