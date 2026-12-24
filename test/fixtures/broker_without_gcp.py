import http.server
import json
import os
import socketserver
import subprocess
import sys

sock_path, approve_path, audit_path = sys.argv[1:4]


class Handler(http.server.BaseHTTPRequestHandler):
    def address_string(self):
        return "local"

    def answer(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.answer(404, {"error": "Not found"})

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
        if self.path != "/exec":
            return self.answer(404, {"error": "Not found"})
        command = body.get("command")
        argv = [command, *body.get("args", [])]
        allowed = command == "touch"
        with open(audit_path, "a") as audit:
            audit.write(json.dumps({"action": " ".join(map(str, argv)), "decision": "allow" if allowed else "deny"}) + "\n")
        if not allowed:
            return self.answer(400, {"error": "command must be a string"})
        done = subprocess.run(argv, capture_output=True, text=True)
        self.answer(200, {"exitCode": done.returncode, "stdout": done.stdout, "stderr": done.stderr})

    def log_message(self, *args):
        pass


class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


approve = Server(approve_path, Handler)
os.chmod(approve_path, 0o600)
Server(sock_path, Handler).serve_forever()
