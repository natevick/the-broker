write_umask_shim() {
cat > "$1" <<'SH'
#!/bin/sh
umask 0077
while [ $# -gt 0 ]; do
  case "$1" in
    --setenv) export "$2"; shift 2 ;;
    --fresh-dir) shift 2 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
exec "$@"
SH
chmod 755 "$1"
}

write_fake_gcloud() {
cat > "$1/bin/gcloud" <<SH
#!/bin/sh
root="$1"
echo "\$CLOUDSDK_CONFIG" >> "\$root/fixture/gcloud-config-dirs"
echo "\$*" >> "\$root/fixture/gcloud-calls.log"
case "\$1 \$2" in
  "auth print-access-token") cat "\$root/fixture/operator-token" ;;
  "auth login")
    echo "Go to the following link in your browser:" >&2
    echo "" >&2
    echo "    \$(cat "\$root/fixture/login-url")" >&2
    printf 'Enter authorization code: ' >&2
    read code
    printf '%s' "\$code" > "\$root/fixture/got-code"
    ;;
  *) exit 9 ;;
esac
SH
chmod 755 "$1/bin/gcloud"
}

write_fake_iam() {
cat > "$1/fixture/iam.py" <<'PY'
import datetime, http.server, json, os, sys, threading

fixture = sys.argv[1]
operator = open(os.path.join(fixture, "operator-token")).read()
minted = open(os.path.join(fixture, "minted")).read()
lock = threading.Lock()


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode()
        auth = self.headers.get("Authorization", "")
        row = {
            "method": "POST",
            "path": self.path,
            "authOK": auth == "Bearer " + operator,
            "tokenInURL": operator in self.path,
            "tokenInBody": operator in body,
            "contentType": self.headers.get("Content-Type"),
            "body": body,
        }
        with lock:
            with open(os.path.join(fixture, "iam-requests.jsonl"), "a") as f:
                f.write(json.dumps(row) + "\n")
        mode = open(os.path.join(fixture, "iam-mode")).read().strip()
        if mode == "403":
            payload = {"error": {"code": 403, "message": "caller %s may not act as %s" % (operator, minted)}}
            status = 403
        else:
            expire = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ")
            payload = {"accessToken": minted, "expireTime": expire}
            status = 200
        data = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(os.path.join(fixture, "iam-port"), "w") as f:
    f.write(str(server.server_address[1]))


def watch():
    while not os.path.exists(os.path.join(fixture, "iam-stop")):
        threading.Event().wait(0.2)
    server.shutdown()


threading.Thread(target=watch, daemon=True).start()
server.serve_forever()
PY
}
