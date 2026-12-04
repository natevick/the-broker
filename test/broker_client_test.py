#!/usr/bin/env python3
"""Response-rendering tests for the broker-run client.

    python3 test/broker_client_test.py          # or: npm test
    BROKER_CLIENT=/path/to/variant python3 test/broker_client_test.py

broker-run is the client every credentialed command goes through, so a change to
how it renders a broker response can break far more than the case being fixed.
Each case stands up a throwaway unix socket serving one canned response and
asserts on what the client prints and what it exits with. Nothing here talks to
the real broker, so running it never triggers an approval.

`forbid` matters as much as `expect_out`: it is what catches a fix that leaks
into paths it had no business touching (e.g. printing a `detail:` line on
responses that carry no detail).

Provenance: added 2026-08-12 alongside the change that surfaces the broker's
`detail` field on a 502. Before that, "keys missing from the Environment" and
"the Environment would not read at all" rendered identically, which cost a
diagnostic round trip on a real credential failure.
"""
import json
import os
import socketserver
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler

CLIENT = os.environ.get("BROKER_CLIENT", "/home/agent/.local/bin/broker-run")

CASES = [
    {
        "name": "success (stdout present)",
        "status": 200,
        "body": {"stdout": "hello world\n", "stderr": "", "exitCode": 0},
        "expect_out": "hello world",
        "expect_exit": 0,
        "forbid": ["detail:"],
    },
    {
        "name": "success with nonzero exit code",
        "status": 200,
        "body": {"stdout": "boom\n", "stderr": "bad\n", "exitCode": 3},
        "expect_out": "boom",
        "expect_exit": 3,
        "forbid": ["detail:"],
    },
    {
        "name": "502 cred failure WITH detail",
        "status": 502,
        "body": {
            "error": "Credential fetch from 1Password failed. Command NOT executed.",
            "detail": "keys missing from profile 'initech' Environment: FOO, BAR",
            "requestId": 474,
        },
        "expect_out": "detail: keys missing from profile 'initech' Environment: FOO, BAR",
        "expect_exit": 1,
        "forbid": [],
    },
    {
        "name": "403 approval timeout (no detail field)",
        "status": 403,
        "body": {
            "error": "Approval timed out — the operator did not approve. Do NOT retry; tell the operator it wasn't approved.",
            "requestId": 475,
        },
        "expect_out": "Approval timed out",
        "expect_exit": 1,
        "forbid": ["detail:"],
    },
    {
        "name": "denied by the operator",
        "status": 403,
        "body": {"error": "Denied by the operator. Do NOT retry or work around it.", "requestId": 476},
        "expect_out": "Denied by the operator",
        "expect_exit": 1,
        "forbid": ["detail:"],
    },
    {
        "name": "queued (exit 0)",
        "status": 202,
        "body": {"queued": True, "message": "queued for approval"},
        "expect_out": "queued for approval",
        "expect_exit": 0,
        "forbid": ["detail:"],
    },
    {
        "name": "write path",
        "status": 200,
        "body": {"written": True, "path": "/srv/agent/x", "bytes": 12},
        "expect_out": "wrote /srv/agent/x",
        "expect_exit": 0,
        "forbid": ["detail:"],
    },
    {
        "name": "policy write path",
        "status": 200,
        "body": {"policyWritten": True, "path": "policy.yaml", "bytes": 900, "backup": "policy.yaml.prev"},
        "expect_out": "policy updated: policy.yaml",
        "expect_exit": 0,
        "forbid": ["detail:"],
    },
]


def client_env(sock):
    env = {k: v for k, v in os.environ.items() if k not in ("CLAUDE_CODE_SESSION_ID", "HERDR_PANE_ID", "REX_BLOCK")}
    return {**env, "BROKER_SOCKET": sock}


def serve(sock_path, status, body, received=None, requests=None):
    payload = json.dumps(body).encode()

    class H(BaseHTTPRequestHandler):
        def respond(self):
            self.send_response(status)
            self.send_header("content-type", "application/json")
            self.send_header("content-length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

        def do_POST(self):
            n = int(self.headers.get("content-length", 0))
            raw = self.rfile.read(n)
            if received is not None:
                received.append(json.loads(raw))
            if requests is not None:
                requests.append(("POST", self.path))
            self.respond()

        def do_GET(self):
            if requests is not None:
                requests.append(("GET", self.path))
            self.respond()

        def log_message(self, *a):
            pass

    class S(socketserver.UnixStreamServer):
        def get_request(self):
            r, _ = super().get_request()
            return r, ("localhost", 0)

    if os.path.exists(sock_path):
        os.unlink(sock_path)
    srv = S(sock_path, H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def main():
    if not os.path.exists(CLIENT):
        sys.stderr.write("client not found: %s\n" % CLIENT)
        return 2

    failures = 0
    for c in CASES:
        sock = os.path.join(tempfile.mkdtemp(), "s.sock")
        srv = serve(sock, c["status"], c["body"])
        try:
            p = subprocess.run(
                [CLIENT, "--profile", "initech", "--", "echo", "hi"],
                env=client_env(sock),
                capture_output=True, text=True, timeout=30,
            )
        finally:
            srv.shutdown()

        combined = p.stdout + p.stderr
        ok = c["expect_out"] in combined and p.returncode == c["expect_exit"]
        leaked = [b for b in c["forbid"] if b in combined]
        if leaked:
            ok = False

        print(("PASS  " if ok else "FAIL  ") + c["name"])
        if not ok:
            failures += 1
            print("       exit=%s (want %s)" % (p.returncode, c["expect_exit"]))
            if leaked:
                print("       leaked: %s" % leaked)
            print("       out=%r" % combined)

    sudo_failures = sudo_request_checks()
    pane_failures = pane_checks()
    ask_failures = ask_checks()
    queue_failures = queue_checks()
    aws_login_failures = aws_login_checks()
    print()
    print("%d/%d passed" % (len(CASES) - failures, len(CASES)))
    return 1 if failures or sudo_failures or pane_failures or ask_failures or queue_failures or aws_login_failures else 0


def aws_login_checks():
    ran = {"stdout": "", "stderr": "", "exitCode": 0, "message": "refreshed"}
    checks = [
        ("a named session is sent as awsLogin", ["--aws-login", "sess"], 0, "", [{"awsLogin": "sess"}]),
        ("no session prints usage and sends nothing", ["--aws-login"], 2, "usage: broker-run", []),
        ("a flag in place of the session prints usage and sends nothing", ["--aws-login", "--reason", "r"], 2, "usage: broker-run", []),
    ]
    failures = 0
    for name, argv, want_exit, want_err, want_bodies in checks:
        sock = os.path.join(tempfile.mkdtemp(), "s.sock")
        received = []
        srv = serve(sock, 200, ran, received)
        try:
            p = subprocess.run([CLIENT, *argv], env=client_env(sock),
                               capture_output=True, text=True, timeout=30)
        finally:
            srv.shutdown()
        ok = p.returncode == want_exit and want_err in p.stderr and received == want_bodies
        print(("PASS  " if ok else "FAIL  ") + "aws-login: " + name)
        if not ok:
            failures += 1
            print("       exit=%s (want %s) err=%r sent=%r" % (p.returncode, want_exit, p.stderr, received))
    return failures


def sudo_request_checks():
    checks = [
        (["--sudo", "--reason", "r", "--", "apt-get", "install", "-y", "weston"], 0,
         [{"command": "apt-get", "args": ["install", "-y", "weston"], "sudo": True, "reason": "r"}]),
        (["--sudo", "--profile", "initech", "--", "id"], 2, []),
        (["--sudo", "--aws", "corp-prd-ro", "--", "id"], 2, []),
        (["--sudo", "--cwd", "/etc", "--", "id"], 2, []),
    ]
    failures = 0
    for argv, want_exit, want_bodies in checks:
        sock = os.path.join(tempfile.mkdtemp(), "s.sock")
        received = []
        srv = serve(sock, 200, {"stdout": "", "stderr": "", "exitCode": 0}, received)
        try:
            p = subprocess.run([CLIENT, *argv], env=client_env(sock),
                               capture_output=True, text=True, timeout=30)
        finally:
            srv.shutdown()
        ok = p.returncode == want_exit and received == want_bodies
        print(("PASS  " if ok else "FAIL  ") + "sudo request: " + " ".join(argv))
        if not ok:
            failures += 1
            print("       exit=%s (want %s) sent=%r" % (p.returncode, want_exit, received))
    return failures


def pane_checks():
    rex_block = "block:" + "0123abcd-4567-89ab-cdef-0123456789ab"
    checks = [
        ("HERDR_PANE_ID is claimed as herdrPane", {"HERDR_PANE_ID": "w1:p1"}, "w1:p1"),
        ("REX_BLOCK is claimed as herdrPane when HERDR_PANE_ID is unset", {"REX_BLOCK": rex_block}, rex_block),
        ("HERDR_PANE_ID wins over REX_BLOCK", {"HERDR_PANE_ID": "w1:p1", "REX_BLOCK": rex_block}, "w1:p1"),
        ("an empty HERDR_PANE_ID falls back to REX_BLOCK", {"HERDR_PANE_ID": "", "REX_BLOCK": rex_block}, rex_block),
        ("neither variable leaves herdrPane off", {}, None),
    ]
    failures = 0
    for name, extra, want in checks:
        sock = os.path.join(tempfile.mkdtemp(), "s.sock")
        received = []
        srv = serve(sock, 200, {"stdout": "", "stderr": "", "exitCode": 0}, received)
        try:
            p = subprocess.run([CLIENT, "--profile", "initech", "--", "echo", "hi"],
                               env={**client_env(sock), **extra}, capture_output=True, text=True, timeout=30)
        finally:
            srv.shutdown()
        got = received[0].get("herdrPane") if received else "no request"
        ok = p.returncode == 0 and got == want
        print(("PASS  " if ok else "FAIL  ") + "pane: " + name)
        if not ok:
            failures += 1
            print("       exit=%s herdrPane=%r (want %r)" % (p.returncode, got, want))
    print("%d/%d pane checks passed" % (len(checks) - failures, len(checks)))
    return failures


def ask_checks():
    record = {"id": "AB23", "state": "pending", "title": "t", "body": "a\nb"}
    filed = json.dumps({"subject": "hb-fault:" + "0" * 16, "source": "hb-fault", "title": "t", "body": "a\nb"})
    checks = [
        ("--ask files stdin and prints the id", ["--ask"], filed, 201, {"id": "AB23"},
         0, "AB23\n", [("POST", "/ask")], [json.loads(filed)]),
        ("--ask relays a refusal and exits 1", ["--ask"], filed, 429, {"error": "25 asks are already open"},
         1, "", [("POST", "/ask")], [json.loads(filed)]),
        ("--ask-show prints the record as compact JSON", ["--ask-show", "AB23"], None, 200, record,
         0, json.dumps(record, separators=(",", ":")) + "\n", [("GET", "/ask/AB23")], []),
        ("--ask-show of an unknown id exits 1", ["--ask-show", "AB23"], None, 404, {"error": "ask not found"},
         1, "", [("GET", "/ask/AB23")], []),
        ("--ask-show refuses lowercase without a request", ["--ask-show", "ab23"], None, 200, record, 2, "", [], []),
        ("--ask-show refuses a letter outside the alphabet", ["--ask-show", "AB2O"], None, 200, record, 2, "", [], []),
        ("--ask-show refuses a path in the id", ["--ask-show", "../x"], None, 200, record, 2, "", [], []),
        ("--ask-show refuses a missing id", ["--ask-show"], None, 200, record, 2, "", [], []),
        ("--sudo cannot be combined with --ask", ["--sudo", "--ask"], filed, 200, record, 2, "", [], []),
        ("--ask refuses another mode flag", ["--ask", "--notify"], filed, 200, record, 2, "", [], []),
        ("--ask refuses a profile", ["--ask", "--profile", "initech"], filed, 200, record, 2, "", [], []),
        ("--ask refuses a trailing argument", ["--ask", "extra"], filed, 200, record, 2, "", [], []),
        ("--ask refuses a trailing command after --", ["--ask", "--", "echo", "hi"], filed, 200, record, 2, "", [], []),
        ("--ask-show refuses --ask", ["--ask-show", "AB23", "--ask"], filed, 200, record, 2, "", [], []),
        ("--ask-show refuses a trailing argument", ["--ask-show", "AB23", "extra"], None, 200, record, 2, "", [], []),
    ]
    failures = 0
    for name, argv, stdin, status, body, want_exit, want_out, want_requests, want_bodies in checks:
        sock = os.path.join(tempfile.mkdtemp(), "s.sock")
        received, requests = [], []
        srv = serve(sock, status, body, received, requests)
        try:
            p = subprocess.run([CLIENT, *argv], env=client_env(sock), input=stdin,
                               capture_output=True, text=True, timeout=30)
        finally:
            srv.shutdown()
        ok = p.returncode == want_exit and p.stdout == want_out and requests == want_requests and received == want_bodies
        print(("PASS  " if ok else "FAIL  ") + "ask: " + name)
        if not ok:
            failures += 1
            print("       exit=%s out=%r requests=%r sent=%r" % (p.returncode, p.stdout, requests, received))
    print("%d/%d ask checks passed" % (len(checks) - failures, len(checks)))
    return failures


def queue_checks():
    queued = {"queued": True, "requestId": 1793000000123, "message": "queued for review"}
    ran = {"stdout": "hi\n", "stderr": "", "exitCode": 0}
    cmd = ["--", "psql", "-c", "select 1"]
    base = {"command": "psql", "args": ["-c", "select 1"]}
    checks = [
        ("--queue sends autonomous and prints the queued id", ["--queue", "--reason", "B554 lock wait", *cmd], 202, queued,
         0, "1793000000123\n", [{**base, "reason": "B554 lock wait", "autonomous": True}]),
        ("--queue carries the profile and creds", ["--queue", "--profile", "workco", "--cred", "PGPASSWORD,PGUSER", *cmd], 202, queued,
         0, "1793000000123\n", [{**base, "profile": "workco", "credentials": ["PGPASSWORD", "PGUSER"], "autonomous": True}]),
        ("--queue prints the existing id for a duplicate", ["--queue", *cmd], 202, {**queued, "duplicate": True, "requestId": 1793000000001},
         0, "1793000000001\n", [{**base, "autonomous": True}]),
        ("--queue runs as today when policy allows the command", ["--queue", *cmd], 200, ran,
         0, "hi\n", [{**base, "autonomous": True}]),
        ("--queue relays a full queue as exit 1 with no id", ["--queue", *cmd], 429, {"error": "The approval queue is full (25 pending). NOT queued."},
         1, "", [{**base, "autonomous": True}]),
        ("--queue relays a policy deny as exit 1 with no id", ["--queue", *cmd], 403, {"error": "Action denied by policy"},
         1, "", [{**base, "autonomous": True}]),
        ("without --queue the request is not autonomous and no id is printed", cmd, 202, queued,
         0, "", [base]),
        ("--queue refuses --sudo", ["--queue", "--sudo", *cmd], 202, queued, 2, "", []),
        ("--queue refuses --write", ["--queue", "--write", "/tmp/x"], 202, queued, 2, "", []),
        ("--queue refuses --policy", ["--queue", "--policy"], 202, queued, 2, "", []),
        ("--queue refuses --notify", ["--queue", "--notify", "hi"], 202, queued, 2, "", []),
        ("--queue refuses --ask", ["--queue", "--ask"], 202, queued, 2, "", []),
        ("--queue refuses --aws-login", ["--queue", "--aws-login", "sess"], 202, queued, 2, "", []),
    ]
    failures = 0
    for name, argv, status, body, want_exit, want_out, want_bodies in checks:
        sock = os.path.join(tempfile.mkdtemp(), "s.sock")
        received = []
        srv = serve(sock, status, body, received)
        try:
            p = subprocess.run([CLIENT, *argv], env=client_env(sock), input="",
                               capture_output=True, text=True, timeout=30)
        finally:
            srv.shutdown()
        ok = p.returncode == want_exit and p.stdout == want_out and received == want_bodies
        print(("PASS  " if ok else "FAIL  ") + "queue: " + name)
        if not ok:
            failures += 1
            print("       exit=%s out=%r sent=%r" % (p.returncode, p.stdout, received))
    print("%d/%d queue checks passed" % (len(checks) - failures, len(checks)))
    return failures


if __name__ == "__main__":
    sys.exit(main())
