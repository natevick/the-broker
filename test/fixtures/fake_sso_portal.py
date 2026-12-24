import http.server
import json
import sys
import time
import urllib.parse

port_file, calls_file = sys.argv[1], sys.argv[2]


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        query = urllib.parse.parse_qs(urllib.parse.urlsplit(self.path).query)
        role = query.get("role_name", [""])[0]
        account = query.get("account_id", [""])[0]
        with open(calls_file, "a") as calls:
            calls.write("sso get-role-credentials --role-name %s --account-id %s\n" % (role, account))
        expiration = int((time.time() + 3600) * 1000)
        body = json.dumps({"roleCredentials": {
            "accessKeyId": "AKIA-TESTKEY-" + role,
            "secretAccessKey": "S",
            "sessionToken": "T",
            "expiration": expiration,
        }}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w") as f:
    f.write(str(server.server_address[1]))
server.serve_forever()
