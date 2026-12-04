#!/usr/bin/env python3
"""Tests for deploy/migrate-herdr-to-rex.

    python3 test/migrate_herdr_to_rex_test.py

herdr is a stub that answers from a JSON file and logs every call. The "Claude
in herdr" processes are real processes named claude, so the script's /proc
checks and SIGTERM are real. The rex side is a real, isolated rex server with
the real broker-rex adapter and the fake agent from test/fixtures/fakeagent.
Nothing here talks to the live herdr or the live rex server.

Needs rex (BROKER_REXLIVE_REX or /usr/bin/rex) and go.
"""
import fcntl
import importlib.machinery
import importlib.util
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import uuid

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SCRIPT = os.path.join(ROOT, "deploy", "migrate-herdr-to-rex")
REX = os.environ.get("BROKER_REXLIVE_REX", "/usr/bin/rex")

# The stub herdr. A pane's foreground is whichever of its processes are still
# alive, or a shell when none are, the way a real pane looks after Claude exits.
# `pane run` starts a process whose command line carries the typed --resume id,
# unless the world says the pane is busy, that nothing starts, or that it
# starts and exits a second later ("flash").
HERDR_STUB = r'''#!/usr/bin/env python3
import json, os, shlex, subprocess, sys
world_path = os.environ["FAKE_HERDR_WORLD"]
world = json.load(open(world_path))
args = sys.argv[1:]
with open(os.environ["FAKE_HERDR_LOG"]) as log:
    earlier_lists = sum(1 for line in log if json.loads(line) == ["agent", "list"])
with open(os.environ["FAKE_HERDR_LOG"], "a") as log:
    log.write(json.dumps(args) + "\n")
def reply(result):
    print(json.dumps({"id": "stub", "result": result}))
def cmdline(pid):
    try:
        with open(f"/proc/{pid}/stat") as f:
            if f.read().rsplit(")", 1)[1].split()[0] == "Z":
                return []
        with open(f"/proc/{pid}/cmdline", "rb") as f:
            return [a.decode() for a in f.read().split(b"\0") if a]
    except OSError:
        return []
if args == ["agent", "list"]:
    rows = [dict(r, agent_status="working") if earlier_lists and r["pane_id"] in world["then_working"] else r for r in world["agents"]]
    reply({"type": "agent_list", "agents": rows})
elif args == ["workspace", "list"]:
    reply({"type": "workspace_list", "workspaces": world["workspaces"]})
elif args[:3] == ["pane", "process-info", "--pane"] and args[3] in world["procs"]:
    live = [{"pid": pid, "name": os.path.basename(argv[0]), "argv": argv} for pid in world["procs"][args[3]] for argv in [cmdline(pid)] if argv]
    if not live:
        live = [{"pid": 1, "name": "vim", "argv": ["vim"]}] if world["resume"] == "busy" else [{"pid": os.getppid(), "name": "-zsh", "argv": ["-zsh"]}]
    reply({"type": "pane_process_info", "process_info": {"pane_id": args[3], "foreground_processes": live}})
elif args[:2] == ["pane", "run"]:
    words = shlex.split(args[3])
    if world["resume"] in ("start", "flash") and "--resume" in words:
        life = "sleep 600; :" if world["resume"] == "start" else "sleep 1; :"
        child = subprocess.Popen(["claude", "-c", life, "--resume", words[words.index("--resume") + 1]], executable="/bin/bash",
                                 stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        world["procs"][args[2]].append(child.pid)
        json.dump(world, open(world_path, "w"))
        with open(os.environ["FAKE_HERDR_SPAWNED"], "a") as out:
            out.write(f"{child.pid}\n")
    reply({"type": "ok"})
elif args[:2] == ["pane", "close"]:
    reply({"type": "ok"})
else:
    sys.stderr.write(json.dumps({"error": {"code": "stub_unknown", "message": " ".join(args)}}) + "\n")
    sys.exit(1)
'''

# A rex that loses the directory just before it is asked for a new window.
REX_LOSES_DIR = '''#!/bin/sh
case " $* " in *" window new "*) rmdir "$LOSE_DIR" 2>/dev/null ;; esac
exec "$REAL_REX" "$@"
'''

# A rex that fails or lies for one kind of command: $REX_BREAK is "remove" or "ls".
REX_BROKEN = '''#!/bin/sh
case "$REX_BREAK: $* " in
"remove: "*" kill "*|"remove: "*" block close "*) echo "Error: refused" >&2; exit 1 ;;
"ls: "*" ls --json "*) echo '{"sessions":[]}'; exit 0 ;;
esac
exec "$REAL_REX" "$@"
'''

# A broker-rex whose agent list fails once $BREAK_LIST exists.
ADAPTER_LOSES_LIST = '''#!/bin/sh
if [ "$1 $2" = "agent list" ] && [ -e "$BREAK_LIST" ]; then echo '{"error":{"code":"server_unreachable","message":"gone"}}' >&2; exit 1; fi
exec "$REAL_ADAPTER" "$@"
'''

failures = 0


def check(name, ok, detail=""):
    global failures
    print(("PASS  " if ok else "FAIL  ") + name)
    if not ok:
        failures += 1
        print("       " + str(detail)[:1800])


def load_script():
    loader = importlib.machinery.SourceFileLoader("migrate_herdr_to_rex", SCRIPT)
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    sys.dont_write_bytecode = True
    sys.modules[loader.name] = module
    loader.exec_module(module)
    return module


def proc_start(pid):
    with open(f"/proc/{pid}/stat") as f:
        return f.read().rsplit(")", 1)[1].split()[19]


def cmdline(pid):
    with open(f"/proc/{pid}/cmdline", "rb") as f:
        return [a.decode() for a in f.read().split(b"\0") if a]


def running(pid):
    try:
        with open(f"/proc/{pid}/stat") as f:
            return f.read().rsplit(")", 1)[1].split()[0] != "Z"
    except OSError:
        return False


class World:
    def __init__(self):
        self.dir = tempfile.mkdtemp(prefix="brxm", dir="/var/tmp")
        self.sock = os.path.join(self.dir, "s.sock")
        self.home = os.path.join(self.dir, "home")
        self.tools = os.path.join(self.dir, "tools")
        self.claude_dir = os.path.join(self.dir, "claude")
        self.work = os.path.join(self.dir, "work")
        for d in (self.home, self.tools, os.path.join(self.dir, "state"), os.path.join(self.claude_dir, "sessions"), self.work):
            os.makedirs(d, mode=0o700)
        open(os.path.join(self.home, ".zshrc"), "w").close()
        self.herdr = self.script("herdr", HERDR_STUB)
        self.rex_loses_dir = self.script("rex-loses-dir", REX_LOSES_DIR)
        self.rex_broken = self.script("rex-broken", REX_BROKEN)
        self.adapter_loses_list = self.script("broker-rex-loses-list", ADAPTER_LOSES_LIST)
        self.world_path = os.path.join(self.dir, "herdr.json")
        self.log_path = os.path.join(self.dir, "herdr.log")
        self.spawned_path = os.path.join(self.dir, "spawned")
        self.state_path = os.path.join(self.dir, "xdg-state", "broker-rex", "herdr-migration.json")
        self.adapter = os.path.join(self.tools, "broker-rex")
        prebuilt = os.environ.get("BROKER_REXLIVE_ADAPTER")
        if prebuilt:
            shutil.copy(prebuilt, self.adapter)
            os.chmod(self.adapter, 0o755)
        else:
            subprocess.run(["go", "build", "-o", self.adapter, "."], cwd=os.path.join(ROOT, "rex"), check=True)
        self.agent = os.path.join(self.tools, "claude")
        subprocess.run(["go", "build", "-o", self.agent, "test/fixtures/fakeagent/main.go"], cwd=ROOT, check=True)
        self.config = os.path.join(self.dir, "adapter.json")
        with open(os.open(self.config, os.O_WRONLY | os.O_CREAT, 0o600), "w") as f:
            json.dump({"shell": "/bin/sh"}, f)
        self.procs = []
        self.server = None
        self.reset([])

    def script(self, name, text):
        path = os.path.join(self.tools, name)
        with open(path, "w") as f:
            f.write(text)
        os.chmod(path, 0o755)
        return path

    def env(self):
        return {
            "PATH": "/usr/local/bin:/usr/bin:/bin",
            "HOME": self.home,
            "LANG": "C.UTF-8",
            "USER": os.environ.get("USER", ""),
            "CLAUDE_CONFIG_DIR": self.claude_dir,
            "XDG_STATE_HOME": os.path.join(self.dir, "xdg-state"),
            "XDG_RUNTIME_DIR": self.dir,
            "BROKER_REX_SOCKET": self.sock,
            "BROKER_REX_CONFIG": self.config,
            "FAKE_HERDR_WORLD": self.world_path,
            "FAKE_HERDR_LOG": self.log_path,
            "FAKE_HERDR_SPAWNED": self.spawned_path,
            "REAL_REX": REX,
            "REAL_ADAPTER": os.path.join(self.tools, "broker-rex"),
        }

    def start_server(self):
        init = os.path.join(self.dir, "init.lua")
        open(init, "w").close()
        env = {"HOME": self.home, "PATH": "/usr/local/bin:/usr/bin:/bin", "LANG": "C.UTF-8", "USER": os.environ.get("USER", "")}
        self.server_log = open(os.path.join(self.dir, "server.log"), "w")
        self.server = subprocess.Popen(
            [REX, "server", "run", "--listen", "unix://" + self.sock, "--state-dir", os.path.join(self.dir, "state"), "--restore=false", "--config", init],
            env=env, stdout=self.server_log, stderr=subprocess.STDOUT, start_new_session=True)
        deadline = time.time() + 10
        while time.time() < deadline:
            if os.path.exists(self.sock) and self.rex("ls", "--json").returncode == 0:
                made = json.loads(self.rex("new", "bystander", "-c", self.work, "--json").stdout)
                self.bystander = made["session_id"]
                self.bystander_block = made["initial_windows"][0]["block_ids"][0]
                return
            time.sleep(0.1)
        raise SystemExit("the isolated rex server did not come up: " + open(self.server_log.name).read()[-800:])

    def rex(self, *args):
        return subprocess.run([REX, "--autostart=false", "-S", "unix://" + self.sock, *args], env=self.env(), capture_output=True, text=True, timeout=20)

    def adapter_json(self, *args):
        done = subprocess.run([self.adapter, *args], env=self.env(), capture_output=True, text=True, timeout=20)
        return json.loads(done.stdout)["result"] if done.returncode == 0 else {}

    def sessions(self):
        """The rex sessions the script made: everything but the bystander."""
        listed = json.loads(self.rex("ls", "--json").stdout).get("sessions") or []
        return [s for s in listed if s["session_id"] != self.bystander]

    def blocks(self, session):
        return [b["block_id"] for b in json.loads(self.rex("block", "ls", "-s", session, "--json").stdout).get("blocks") or []]

    def agents(self):
        return self.adapter_json("agent", "list").get("agents", [])

    def rex_argv(self, block):
        """The command line of the process in the foreground of a rex block."""
        info = self.adapter_json("pane", "process-info", "--pane", block).get("process_info", {})
        return [cmdline(p["pid"]) for p in info.get("foreground_processes", [])]

    def clear_rex(self):
        ids = [s["session_id"] for s in self.sessions()]
        if ids:
            self.rex("kill", *ids)

    def spawn(self, *args, stubborn=False, name="claude"):
        """A process whose argv[0] is claude, the way herdr's Claude panes look. With arguments it is the
        fake agent, which ignores them; without, cat."""
        program = [self.agent, *args] if args else ["cat"]
        trap = "trap '' TERM; " if stubborn else ""
        p = subprocess.Popen(["bash", "-c", trap + 'exec -a "$0" "$@"', name, *program], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL)
        threading.Thread(target=p.wait, daemon=True).start()
        deadline = time.time() + 5
        while time.time() < deadline and cmdline(p.pid)[:1] != [name]:
            time.sleep(0.02)
        self.procs.append(p)
        return p.pid

    def record(self, pid, cwd=None, status="idle", start=None):
        session = str(uuid.uuid4())
        with open(os.path.join(self.claude_dir, "sessions", f"{pid}.json"), "w") as f:
            json.dump({"pid": pid, "sessionId": session, "cwd": cwd or self.work, "status": status, "procStart": start or proc_start(pid), "kind": "interactive"}, f)
        return session

    def reset(self, panes, workspaces=None, resume="start", then_working=()):
        """panes: dicts with pane, workspace, pid (or pids), and optionally status, title, agent."""
        agents, procs = [], {}
        for p in panes:
            agents.append({"agent": p.get("agent", "claude"), "agent_status": p.get("status", "idle"), "pane_id": p["pane"], "workspace_id": p["workspace"],
                           "terminal_title_stripped": p.get("title", ""), "cwd": self.work})
            procs[p["pane"]] = p.get("pids") or [p["pid"]]
        with open(self.world_path, "w") as f:
            json.dump({"agents": agents, "procs": procs, "workspaces": workspaces or [], "resume": resume, "then_working": list(then_working)}, f)
        open(self.log_path, "w").close()
        shutil.rmtree(os.path.join(self.dir, "xdg-state"), ignore_errors=True)

    def write_state(self, state):
        os.makedirs(os.path.dirname(self.state_path), exist_ok=True)
        with open(self.state_path, "w") as f:
            f.write(state if isinstance(state, str) else json.dumps(state))

    def calls(self, kind=None):
        with open(self.log_path) as f:
            calls = [json.loads(line) for line in f if line.strip()]
        return [c for c in calls if c[:2] == ["pane", kind]] if kind else calls

    def argv(self, *args, claude=None, rex=None, adapter=None, server_flag=False):
        """The script as a person would run it: from a terminal that is itself a rex block of an
        unrelated session, with the server found through the environment. rex scopes a bare block id
        to the caller's session in that case, so every block the script names must carry its session."""
        claude = claude or f"REXFAKE_MODE=ready {self.agent}"
        argv = [sys.executable, "-B", SCRIPT, "--herdr", self.herdr, "--rex", rex or REX, "--adapter", adapter or self.adapter, "--claude", claude, *args]
        if not any(a == "--start-wait" for a in args):
            argv += ["--start-wait", "20"]
        env = dict(self.env(), REX_BLOCK=self.bystander_block)
        if server_flag:
            argv += ["--rex-server", "unix://" + self.sock]
        elif "--rex-server" not in args:
            env["REX_SERVER"] = "unix://" + self.sock
        return argv, env

    def migrate(self, *args, extra_env=None, **how):
        argv, env = self.argv(*args, **how)
        return subprocess.run(argv, env=dict(env, **(extra_env or {})), capture_output=True, text=True, timeout=180)

    def close(self):
        for p in self.procs:
            if p.poll() is None:
                p.kill()
        if os.path.exists(self.spawned_path):
            for line in open(self.spawned_path):
                try:
                    os.killpg(int(line), signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
        if self.server is not None:
            try:
                os.killpg(self.server.pid, signal.SIGTERM)
                self.server.wait(timeout=5)
            except (ProcessLookupError, subprocess.TimeoutExpired):
                try:
                    os.killpg(self.server.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            self.server_log.close()
        shutil.rmtree(self.dir, ignore_errors=True)


def unit_checks(mod):
    for argv, want in [
        (["claude"], []),
        (["claude", "-r"], []),
        (["claude", "--resume", "3e8258da-2c80-4fc9-b73f-0c2da80a0e23"], []),
        (["claude", "--resume=abc"], []),
        (["claude", "-c"], []),
        (["claude", "-r", "--model", "opus"], ["--model", "opus"]),
        (["claude", "remote-control", "--name", "x"], ["remote-control", "--name", "x"]),
    ]:
        got = mod.carried_args(argv)
        check(f"carried_args {argv[1:]} -> {want}", got == want, got)
    for extra, want in [
        ([], ""),
        (["--model", "opus", "--dangerously-skip-permissions", "--effort=high"], ""),
        (["fix the bug"], "fix the bug"),
        (["--model", "opus", "fix the bug"], "fix the bug"),
        (["--print"], "--print"),
        (["--session-id", "x"], "--session-id"),
        (["--fork-session"], "--fork-session"),
        (["remote-control"], "remote-control"),
        (["--model"], "--model"),
        (["--verbose=1"], "--verbose=1"),
        (["--model", "a\nb"], "an argument with a control character"),
    ]:
        got = mod.uncarried(extra)
        check(f"uncarried {extra} -> {want!r}", got == want, got)
    for title, label, want in [
        ("Fly.io agent-ready setup", "Workapp", "Fly.io agent-ready setup"),
        ("", "Workapp", "Workapp"),
        ("", "", "claude"),
        ("--help me\x1b[31m\tplease\x9c", "x", "help me [31m please"),
        ("x" * 300, "", "x" * 128),
    ]:
        got = mod.block_name(mod.Item(pane="p", workspace="w", label=label, title=title, status="idle"))
        check(f"block_name {title[:24]!r}/{label!r} -> {want[:24]!r}", got == want, got)
    asked_no = " Security guide\n ❯ No, exit\n   Yes, I trust this folder\n Enter to confirm · Esc to cancel\n"
    asked_yes = " Security guide\n   No, exit\n ❯ Yes, I trust this folder\n Enter to confirm · Esc to cancel\n"
    for name, screen, want in [
        ("No selected", asked_no, "no"),
        ("Yes selected", asked_yes, "yes"),
        ("an ordinary prompt", "● done\n❯ \n", ""),
        ("the question scrolled away", asked_no + "a\nb\nc\nd\ne\n", ""),
        ("some other question", " Do you want to proceed?\n ❯ 1. Yes\n   2. No, exit\n", ""),
    ]:
        got = mod.trust_choice(screen)
        check(f"trust_choice: {name} -> {want!r}", got == want, got)


def plan_checks(w):
    idle, busy, flagged, prompt, working, stale = w.spawn(), w.spawn(), w.spawn("--model", "o'p us"), w.spawn("fix the bug"), w.spawn(), w.spawn()
    other, pair_a, pair_b, codex, nostatus = w.spawn(name="node"), w.spawn(), w.spawn(), w.spawn(), w.spawn()
    ids = {"idle": w.record(idle), "busy": w.record(busy, status="busy"), "flagged": w.record(flagged), "prompt": w.record(prompt), "working": w.record(working)}
    w.record(stale, start="1")
    for pid in (other, pair_a, pair_b, codex):
        w.record(pid)
    w.record(nostatus, status="")
    everyone = (idle, busy, flagged, prompt, working, stale, other, pair_a, pair_b, codex, nostatus)
    w.reset([
        {"pane": "w1:p1", "workspace": "w1", "pid": idle, "title": "Idle one"},
        {"pane": "w1:p2", "workspace": "w1", "pid": busy, "title": "Busy by its own record"},
        {"pane": "w2:p1", "workspace": "w2", "pid": flagged, "title": "Started with a flag"},
        {"pane": "w2:p2", "workspace": "w2", "pid": prompt, "title": "Started with a prompt"},
        {"pane": "w3:p1", "workspace": "w3", "pid": working, "status": "working", "title": "Working"},
        {"pane": "w4:p1", "workspace": "w4", "pid": stale, "title": "Stale record"},
        {"pane": "w5:p1", "workspace": "w5", "pid": other, "title": "Not a claude process"},
        {"pane": "w5:p2", "workspace": "w5", "pids": [pair_a, pair_b], "title": "Two candidates"},
        {"pane": "w5:p3", "workspace": "w5", "pid": nostatus, "title": "Record without a status"},
        {"pane": "w6:p1", "workspace": "w6", "pid": codex, "agent": "codex", "title": "Some other agent"},
    ], [{"workspace_id": "w1", "label": "Alpha"}])
    done = w.migrate()
    out = done.stdout
    ready, _, skipped = out.partition("skipped:")
    check("plan: exits 0 and says nothing was changed", done.returncode == 0 and "nothing has been changed" in out, out + done.stderr)
    check("plan: the idle session is listed with its id and label", ids["idle"] in ready and "Alpha" in ready and "1 to move, 8 skipped" in out, out)
    check("plan: a session busy by Claude's own record is skipped", "Busy by its own record" in skipped and "records itself as busy" in skipped and ids["busy"] not in out, out)
    check("plan: a record without a status is skipped", "records itself as in an unknown state" in skipped, out)
    check("plan: a session started with a safe flag is skipped unless --allow-args", "extra arguments (--model " in skipped and "--allow-args" in skipped, out)
    check("plan: a session started with a prompt is skipped", "will not carry over ('fix the bug'" in skipped, out)
    check("plan: a working session is skipped", "herdr says it is working" in skipped, out)
    check("plan: a record from an earlier process with the same pid is skipped", "earlier process with the same pid" in skipped, out)
    check("plan: a process that is not claude is skipped", "is not a claude process" in skipped, out)
    check("plan: a pane with two candidate processes is skipped", "could not find exactly one Claude process" in skipped, out)
    check("plan: an agent that is not claude is not listed at all", "Some other agent" not in out, out)
    check("plan: no process was signalled", all(running(p) for p in everyone))
    check("plan: herdr was only read", all(c[:2] in (["agent", "list"], ["workspace", "list"], ["pane", "process-info"]) for c in w.calls()), w.calls())
    check("plan: nothing was created in rex", w.sessions() == [], w.sessions())
    done = w.migrate("--allow-args")
    ready = done.stdout.partition("skipped:")[0]
    check("plan --allow-args: the flag session joins the plan and the prompt session still does not",
          ids["flagged"] in ready and ids["prompt"] not in done.stdout and "2 to move, 7 skipped" in done.stdout, done.stdout)
    done = w.migrate("--pane", "w9:p9")
    check("plan: an unknown --pane is an error", done.returncode == 1 and "no claude agent in herdr pane w9:p9" in done.stderr, done.stderr)

    done = w.migrate("--run", "--allow-args", "--pane", "w2:p1")
    agents = w.agents()
    argvs = w.rex_argv(agents[0]["pane_id"]) if len(agents) == 1 else []
    check("run --allow-args: the flag and its value are carried over after --resume, quoted for the shell", done.returncode == 0 and argvs == [[w.agent, "--resume", ids["flagged"], "--model", "o'p us"]], done.stdout + done.stderr + json.dumps(argvs))
    w.clear_rex()


def run_checks(w):
    a1, a2, b1, skip = w.spawn(), w.spawn(), w.spawn(), w.spawn()
    s = {"a1": w.record(a1), "a2": w.record(a2), "b1": w.record(b1)}
    w.record(skip)
    w.reset([
        {"pane": "w1:p1", "workspace": "w1", "pid": a1, "title": "First in Alpha"},
        {"pane": "w1:p2", "workspace": "w1", "pid": a2, "title": "Second in Alpha"},
        {"pane": "w2:p1", "workspace": "w2", "pid": b1, "title": "Only in the other Alpha"},
        {"pane": "w3:p1", "workspace": "w3", "pid": skip, "status": "working", "title": "Left alone"},
    ], [{"workspace_id": "w1", "label": "Alpha"}, {"workspace_id": "w2", "label": "Alpha"}])
    done = w.migrate("--run", "--close")
    out = done.stdout
    check("run: exits 0 and reports three moved", done.returncode == 0 and "Moved 3 of 3" in out, out + done.stderr)
    check("run: the three Claude processes were stopped", not any(running(p) for p in (a1, a2, b1)))
    check("run: the working session was not touched", running(skip) and "Left alone" in out.partition("skipped:")[2], out)

    sessions = w.sessions()
    check("run: two rex sessions, both labelled like their herdr workspace", sorted(x.get("label") for x in sessions) == ["Alpha", "Alpha"], sessions)
    agents = w.agents()
    by_session = {}
    for row in agents:
        by_session.setdefault(row["workspace_id"], []).append(row)
    check("run: three claude agents listed, two sharing one rex session", len(agents) == 3 and sorted(len(v) for v in by_session.values()) == [1, 2] and all(r["agent"] == "claude" for r in agents), agents)
    check("run: every block started in the session's directory", all(row.get("cwd") == w.work for row in agents), agents)
    argvs = sorted(argv for row in agents for argv in w.rex_argv(row["pane_id"]))
    check("run: each rex block runs claude --resume with its own session id", argvs == sorted([w.agent, "--resume", sid] for sid in s.values()), argvs)

    check("run: --close closed exactly the migrated herdr panes", sorted(c[2] for c in w.calls("close")) == ["w1:p1", "w1:p2", "w2:p1"], w.calls("close"))
    check("run: nothing was typed into a herdr pane", w.calls("run") == [], w.calls("run"))
    with open(w.state_path) as f:
        state = json.load(f)
    check("run: the record names every pane, block, directory and Claude session",
          sorted(m["claude_session"] for m in state["migrated"]) == sorted(s.values()) and sorted(m["herdr_pane"] for m in state["migrated"]) == ["w1:p1", "w1:p2", "w2:p1"]
          and {m["rex_block"] for m in state["migrated"]} == {r["pane_id"] for r in agents} and all(m["cwd"] == w.work for m in state["migrated"]), state)

    later = w.spawn()
    w.record(later)
    w.reset([{"pane": "w1:p3", "workspace": "w1", "pid": later, "title": "Later pane in Alpha"}], [{"workspace_id": "w1", "label": "Alpha"}])
    w.write_state(state)
    done = w.migrate("--run", server_flag=True)
    check("re-run: a later pane of a migrated workspace joins its rex session", done.returncode == 0 and len(w.sessions()) == 2 and len(w.agents()) == 4, done.stdout + done.stderr)
    check("re-run: without --close the herdr pane is left open and the script says so", w.calls("close") == [] and "still open" in done.stdout, done.stdout)
    w.clear_rex()

    reused = w.spawn()
    w.record(reused)
    w.reset([{"pane": "w1:p1", "workspace": "w1", "pid": reused, "title": "herdr reused the id w1"}], [{"workspace_id": "w1", "label": "Beta"}])
    made = json.loads(w.rex("new", "Alpha", "-c", w.work, "--json").stdout)
    w.write_state({"workspaces": {"w1 Alpha": made["session_id"]}, "migrated": []})
    done = w.migrate("--run")
    check("re-run: a workspace id herdr reused under another label gets its own rex session",
          done.returncode == 0 and sorted(x.get("label") for x in w.sessions()) == ["Alpha", "Beta"] and len(w.blocks(made["session_id"])) == 1, done.stdout + done.stderr)
    w.clear_rex()


def before_stop_checks(w):
    """Everything here must fail before a Claude is signalled."""
    one = w.spawn()
    w.record(one)
    panes = [{"pane": "w1:p1", "workspace": "w1", "pid": one, "title": "Must survive"}]

    def untouched(done, text):
        return done.returncode == 1 and text in done.stdout + done.stderr and running(one) and w.sessions() == [] and w.calls("run") == []

    w.reset(panes)
    done = w.migrate("--run", rex="/bin/echo")
    check("not rex: stops before touching anything", untouched(done, "is not the rex terminal multiplexer"), done.stdout + done.stderr)
    for flags, text in [
        (["--start-wait", "0.5"], "--start-wait must be between 1 and 300"),
        (["--exit-wait", "0"], "--exit-wait must be more than 0"),
        (["--rex-server", "tcp://127.0.0.1:1"], "--rex-server must be a unix:// address"),
    ]:
        w.reset(panes)
        done = w.migrate("--run", *flags)
        check(f"{' '.join(flags)}: refused before touching anything", untouched(done, text), done.stdout + done.stderr)
    w.reset(panes)
    done = w.migrate("--run", claude="claude\nrm -rf x")
    check("--claude with a newline: refused before touching anything", untouched(done, "--claude must be one line"), done.stdout + done.stderr)
    w.reset(panes)
    w.write_state("{ not json")
    done = w.migrate("--run")
    check("an unreadable record of earlier runs: refused before touching anything, and the file is kept",
          untouched(done, "cannot read the record of earlier runs") and open(w.state_path).read() == "{ not json", done.stdout + done.stderr)
    for shape in ({"workspaces": {}, "migrated": {}}, {"workspaces": {"w2 L": {"session": "x"}}, "migrated": []}, ["not", "a", "record"]):
        w.reset(panes)
        w.write_state(shape)
        done = w.migrate("--run")
        check(f"a record of the wrong shape ({json.dumps(shape)[:38]}): refused before touching anything", untouched(done, "is not a migration record"), done.stdout + done.stderr)
    w.reset(panes)
    os.makedirs(os.path.dirname(w.state_path))
    with open(os.path.join(os.path.dirname(w.state_path), "herdr-migration.lock"), "w") as held:
        fcntl.flock(held, fcntl.LOCK_EX)
        done = w.migrate("--run")
    check("a second run while one is in progress: refused before touching anything", untouched(done, "another migrate-herdr-to-rex run is in progress"), done.stdout + done.stderr)
    w.reset(panes)
    done = w.migrate("--run", rex=w.rex_broken, extra_env={"REX_BREAK": "ls"})
    check("rex and broker-rex on different servers: refused before touching anything", untouched(done, "do not list the same sessions"), done.stdout + done.stderr)
    w.reset(panes, then_working=["w1:p1"])
    done = w.migrate("--run")
    check("the session starts working after the plan was printed: not stopped", untouched(done, "changed since the plan was made: herdr says it is working"), done.stdout + done.stderr)

    stubborn = w.spawn(stubborn=True)
    w.record(stubborn)
    w.reset([{"pane": "w5:p1", "workspace": "w5", "pid": stubborn, "title": "Ignores SIGTERM"}])
    done = w.migrate("--run", "--exit-wait", "1")
    check("claude does not exit: fails, starts nothing in rex, types nothing into herdr",
          done.returncode == 1 and "did not exit within 1s" in done.stdout and f"cd {w.work} && claude --resume" in done.stdout
          and running(stubborn) and w.sessions() == [] and w.calls("run") == [], done.stdout + done.stderr)


def failure_checks(w):
    missing = os.path.join(w.tools, "no-such-claude")
    first, second = w.spawn(), w.spawn()
    sid = w.record(first)
    w.record(second)
    panes = [{"pane": "w1:p1", "workspace": "w1", "pid": first, "title": "Will fail"}, {"pane": "w1:p2", "workspace": "w1", "pid": second, "title": "Never reached"}]
    w.reset(panes, [{"workspace_id": "w1", "label": "Alpha"}])
    done = w.migrate("--run", "--close", claude=missing)
    out = done.stdout
    by_hand = f"cd {w.work} && claude --resume {sid}"
    check("claude fails to start in rex: exits 1 and stops after the first", done.returncode == 1 and "FAILED" in out and "Stopped after 0 of 2" in out, out + done.stderr)
    check("claude fails to start in rex: the herdr pane gets the command the session was started with, not --claude",
          w.calls("run") == [["pane", "run", "w1:p1", by_hand]], w.calls("run"))
    check("claude fails to start in rex: reported as resumed in herdr only because it was seen running there", "resumed again in herdr pane w1:p1" in out and by_hand in out, out)
    check("claude fails to start in rex: the unused rex session is removed", w.sessions() == [], w.sessions())
    check("claude fails to start in rex: the second session was never stopped", running(second))
    check("claude fails to start in rex: nothing is recorded as migrated and no herdr pane is closed", not os.path.exists(w.state_path) and w.calls("close") == [])

    for resume, text, typed in [
        ("nothing", "typed the resume command into herdr pane w1:p1 but did not see Claude start there", 1),
        ("flash", "typed the resume command into herdr pane w1:p1; Claude started there and exited again", 1),
        ("busy", "herdr pane w1:p1 is not at a shell prompt (vim), so nothing was typed into it", 0),
    ]:
        again = w.spawn()
        again_id = w.record(again)
        w.reset([{"pane": "w1:p1", "workspace": "w1", "pid": again, "title": "Cannot be put back"}], resume=resume)
        done = w.migrate("--run", "--start-wait", "2", claude=missing)
        check(f"put-back, herdr pane {resume}: says so, does not claim a resume, and gives the command to type",
              done.returncode == 1 and text in done.stdout and "resumed again" not in done.stdout
              and f"Resume it by hand: cd {w.work} && claude --resume {again_id}" in done.stdout and len(w.calls("run")) == typed, done.stdout + done.stderr)

    stuck = w.spawn()
    stuck_id = w.record(stuck)
    w.reset([{"pane": "w1:p1", "workspace": "w1", "pid": stuck, "title": "rex terminal cannot be removed"}])
    done = w.migrate("--run", claude=missing, rex=w.rex_broken, extra_env={"REX_BREAK": "remove"})
    check("the unused rex terminal cannot be removed: nothing is typed into herdr, and the by-hand command is on screen",
          done.returncode == 1 and "could not be removed, so nothing was typed into herdr" in done.stdout and w.calls("run") == []
          and f"brings the session back by hand: cd {w.work} && claude --resume {stuck_id}" in done.stdout, done.stdout + done.stderr)
    w.clear_rex()

    unsure = w.spawn()
    w.record(unsure)
    flag = os.path.join(w.dir, "break-list")
    w.reset([{"pane": "w1:p1", "workspace": "w1", "pid": unsure, "title": "rex stops answering"}])
    done = w.migrate("--run", claude=f"touch {flag}; {missing}", adapter=w.adapter_loses_list, extra_env={"BREAK_LIST": flag})
    os.unlink(flag)
    check("rex stops answering after a failed start: says it cannot tell, and types nothing into herdr",
          done.returncode == 1 and "could not tell whether it started in rex" in done.stdout and w.calls("run") == [], done.stdout + done.stderr)
    w.clear_rex()

    made = json.loads(w.rex("new", "Alpha", "-c", w.work, "--json").stdout)
    kept, kept_blocks = made["session_id"], made["initial_windows"][0]["block_ids"]
    late = w.spawn()
    late_id = w.record(late)
    w.reset([{"pane": "w1:p9", "workspace": "w1", "pid": late, "title": "Later pane that fails"}], [{"workspace_id": "w1", "label": "Alpha"}])
    w.write_state({"workspaces": {"w1 Alpha": kept}, "migrated": []})
    done = w.migrate("--run", claude=missing)
    check("claude fails to start in a later pane's block: that block is closed and the session's other block stays",
          done.returncode == 1 and w.blocks(kept) == kept_blocks and "could not remove" not in done.stdout, done.stdout + done.stderr + json.dumps(w.blocks(kept)))
    check("claude fails to start in a later pane's block: the session is resumed in its herdr pane",
          w.calls("run") == [["pane", "run", "w1:p9", f"cd {w.work} && claude --resume {late_id}"]], w.calls("run"))

    lost = os.path.join(w.dir, "lost")
    os.mkdir(lost)
    gone = w.spawn()
    w.record(gone, cwd=lost)
    w.reset([{"pane": "w1:p8", "workspace": "w1", "pid": gone, "title": "Directory disappears"}], [{"workspace_id": "w1", "label": "Alpha"}])
    w.write_state({"workspaces": {"w1 Alpha": kept}, "migrated": []})
    done = w.migrate("--run", "--trust-folder", rex=w.rex_loses_dir, extra_env={"LOSE_DIR": lost})
    check("rex cannot open the session's directory: Claude is not started somewhere else",
          done.returncode == 1 and not os.path.exists(lost) and w.agents() == [] and w.blocks(kept) == kept_blocks and len(w.calls("run")) == 1, done.stdout + done.stderr + json.dumps(w.agents()))
    w.clear_rex()

    blocked = w.spawn()
    w.record(blocked)
    w.reset([{"pane": "w6:p1", "workspace": "w6", "pid": blocked, "title": "Asks on resume"}])
    done = w.migrate("--run", claude=f"REXFAKE_MODE=blocked {w.agent}")
    agents = w.agents()
    check("claude asks a question on resume: counted as moved, and the user is told to answer",
          done.returncode == 0 and len(agents) == 1 and agents[0]["agent_status"] == "blocked" and "waiting for an answer" in done.stdout, done.stdout + done.stderr + json.dumps(agents))
    w.clear_rex()


def interrupt_checks(w):
    held = w.spawn()
    sid = w.record(held)
    w.reset([{"pane": "w1:p1", "workspace": "w1", "pid": held, "title": "Interrupted mid-start"}])
    argv, env = w.argv("--run", "--close", claude=f"REXFAKE_MODE=silent {w.agent}")
    p = subprocess.Popen(argv, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    deadline = time.time() + 20
    while time.time() < deadline and not w.agents():
        time.sleep(0.2)
    p.send_signal(signal.SIGINT)
    out, err = p.communicate(timeout=60)
    agents = w.agents()
    state = json.load(open(w.state_path)) if os.path.exists(w.state_path) else {}
    check("Ctrl-C while Claude starts in rex: exits 130 without a traceback and prints the command that gets the session back",
          p.returncode == 130 and "Traceback" not in err and f"brings the session back by hand: cd {w.work} && claude --resume {sid}" in out, out + err)
    check("Ctrl-C while Claude starts in rex: the session is left running in rex, reported there, and recorded",
          len(agents) == 1 and f"it IS running in rex {agents[0]['pane_id']}" in out and [m["claude_session"] for m in state.get("migrated", [])] == [sid], out + err + json.dumps(state))
    check("Ctrl-C while Claude starts in rex: nothing is typed into herdr and its pane is not closed", w.calls("run") == [] and w.calls("close") == [], w.calls())
    w.clear_rex()

    early = w.spawn()
    sid = w.record(early)
    w.reset([{"pane": "w1:p1", "workspace": "w1", "pid": early, "title": "Interrupted before Claude runs"}])
    argv, env = w.argv("--run", "--close", claude=f"sleep 8; REXFAKE_MODE=ready {w.agent}")
    p = subprocess.Popen(argv, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True)
    deadline = time.time() + 20
    while time.time() < deadline and not w.sessions():
        time.sleep(0.2)
    time.sleep(1.5)
    os.killpg(p.pid, signal.SIGINT)  # the whole foreground job, as a terminal's Ctrl-C does
    out, err = p.communicate(timeout=90)
    check("Ctrl-C before Claude runs in rex: exits 130 without a traceback, and the rex terminal is removed",
          p.returncode == 130 and "Traceback" not in err and w.sessions() == [] and w.agents() == [], out + err + json.dumps(w.sessions()))
    check("Ctrl-C before Claude runs in rex: the session is resumed in its herdr pane, and nothing is recorded or closed",
          w.calls("run") == [["pane", "run", "w1:p1", f"cd {w.work} && claude --resume {sid}"]] and "resumed again in herdr pane w1:p1" in out
          and not os.path.exists(w.state_path) and w.calls("close") == [], out + err + json.dumps(w.calls()))


def trust_checks(w):
    keylog = os.path.join(w.dir, "keys")

    def one(title, mode, *flags):
        pid = w.spawn()
        sid = w.record(pid)
        w.reset([{"pane": "w7:p1", "workspace": "w7", "pid": pid, "title": title}])
        done = w.migrate("--run", *flags, claude=f"REXFAKE_MODE={mode} REXFAKE_KEYLOG={keylog} {w.agent}")
        return done, w.agents(), sid

    done, agents, _ = one("Asks about the folder", "trust")
    check("trust question without --trust-folder: left blocked, and the user is told what to select",
          done.returncode == 0 and len(agents) == 1 and agents[0]["agent_status"] == "blocked" and 'select "Yes, I trust this folder" and press Enter' in done.stdout
          and "answered Yes" not in done.stdout, done.stdout + done.stderr + json.dumps(agents))
    w.clear_rex()

    done, agents, _ = one("Asks about the folder", "trust", "--trust-folder")
    check("trust question with --trust-folder: answered Yes, and the agent ends idle",
          done.returncode == 0 and len(agents) == 1 and agents[0]["agent_status"] == "idle" and "answered Yes to the folder-trust question; now idle" in done.stdout,
          done.stdout + done.stderr + json.dumps(agents))
    w.clear_rex()

    done, agents, _ = one("Selection does not move", "trustdeaf", "--trust-folder")
    check("--trust-folder never presses Enter while \"No, exit\" is still selected",
          done.returncode == 0 and len(agents) == 1 and agents[0]["agent_status"] == "blocked" and "answered Yes" not in done.stdout and 'select "Yes, I trust this folder"' in done.stdout,
          done.stdout + done.stderr + json.dumps(agents))
    w.clear_rex()

    done, agents, _ = one("Asks something else", "blocked", "--trust-folder")
    check("--trust-folder answers nothing but the folder-trust question",
          done.returncode == 0 and len(agents) == 1 and agents[0]["agent_status"] == "blocked" and "answered Yes" not in done.stdout and "open it and reply" in done.stdout,
          done.stdout + done.stderr + json.dumps(agents))
    check("--trust-folder sends no key at all to another question", not os.path.exists(keylog), open(keylog, "rb").read() if os.path.exists(keylog) else "")
    w.rex("send", "-s", agents[0]["workspace_id"], "-b", agents[0]["pane_id"], "x")
    time.sleep(1)
    check("(the key log does record a key when one is sent)", os.path.exists(keylog) and open(keylog, "rb").read() == b"x")
    w.clear_rex()

    done, agents, sid = one("Exits after the answer", "trustexit", "--trust-folder", "--close")
    check("claude exits right after the trust answer: a failure, not a move",
          done.returncode == 1 and "Claude exited in rex right after the folder-trust question was answered" in done.stdout and "Moved" not in done.stdout, done.stdout + done.stderr)
    check("claude exits right after the trust answer: resumed in herdr, pane not closed, nothing recorded, rex terminal removed",
          w.calls("run") == [["pane", "run", "w7:p1", f"cd {w.work} && claude --resume {sid}"]] and w.calls("close") == [] and not os.path.exists(w.state_path)
          and agents == [] and w.sessions() == [], json.dumps(w.calls()) + json.dumps(w.sessions()))


def main():
    if not os.path.exists(REX):
        if os.environ.get("BROKER_REXLIVE_REX"):
            print(f"FAIL  BROKER_REXLIVE_REX: {REX} does not exist")
            return 1
        print("SKIP  rex is not installed")
        return 0
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))
    unit_checks(load_script())
    w = World()
    try:
        w.start_server()
        plan_checks(w)
        run_checks(w)
        before_stop_checks(w)
        failure_checks(w)
        interrupt_checks(w)
        trust_checks(w)
        check("the unrelated rex session the script ran from is untouched", w.blocks(w.bystander) == [w.bystander_block], w.blocks(w.bystander))
    finally:
        w.close()
    print()
    print("migrate-herdr-to-rex: %s" % ("all passed" if failures == 0 else "%d FAILED" % failures))
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
