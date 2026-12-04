#!/usr/bin/python3 -I
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile

FORWARDED = (signal.SIGTERM, signal.SIGINT, signal.SIGHUP, signal.SIGQUIT)
VAR_NAME = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
NOT_EXECUTABLE = 126
NOT_FOUND = 127
USAGE = 2


class UsageError(Exception):
    pass


def fail(code, message):
    print(f"runner: {message}", file=sys.stderr)
    return code


def var_name(name):
    if not VAR_NAME.match(name):
        raise UsageError(f"invalid variable name {name!r}")
    return name


def parse(argv):
    setenv = {}
    fresh = []
    i = 0
    while i < len(argv) and argv[i] != "--":
        flag = argv[i]
        if flag not in ("--setenv", "--fresh-dir"):
            raise UsageError(f"unknown option {flag!r}")
        if i + 1 >= len(argv):
            raise UsageError(f"{flag} needs a value")
        value = argv[i + 1]
        if flag == "--setenv":
            name, sep, text = value.partition("=")
            if not sep:
                raise UsageError("--setenv needs NAME=VALUE")
            setenv[var_name(name)] = text
        else:
            fresh.extend(var_name(name) for name in value.split(","))
        i += 2
    if i >= len(argv):
        raise UsageError("missing -- before the command")
    command = argv[i + 1:]
    if not command:
        raise UsageError("no command given")
    return setenv, fresh, command


def exec_error(exc):
    code = NOT_FOUND if isinstance(exc, FileNotFoundError) else NOT_EXECUTABLE
    return fail(code, f"{exc.strerror}: {exc.filename}")


def run_child(command, env, fresh_names):
    child = None
    pending = []
    fresh = None

    def forward(signum, _frame):
        if child is None:
            pending.append(signum)
        else:
            child.send_signal(signum)

    for signum in FORWARDED:
        signal.signal(signum, forward)
    try:
        if fresh_names:
            fresh = tempfile.mkdtemp(prefix="agent-fresh-")
            env = {**env, **{name: fresh for name in fresh_names}}
        started = subprocess.Popen(command, env=env, restore_signals=True)
        child = started
        for signum in pending:
            child.send_signal(signum)
        return child.wait()
    except OSError as exc:
        return exec_error(exc)
    finally:
        if fresh:
            shutil.rmtree(fresh, ignore_errors=True)


def die_by_signal(signum):
    try:
        signal.signal(signum, signal.SIG_DFL)
    except (OSError, ValueError):
        pass
    os.kill(os.getpid(), signum)
    return 128 + signum


def main(argv):
    signal.signal(signal.SIGPIPE, signal.SIG_DFL)
    signal.signal(signal.SIGXFSZ, signal.SIG_DFL)
    os.umask(0o002)
    try:
        setenv, fresh_names, command = parse(argv)
    except UsageError as exc:
        return fail(USAGE, str(exc))
    env = {**os.environ, **setenv}
    if not fresh_names:
        try:
            os.execvpe(command[0], command, env)
        except OSError as exc:
            return exec_error(exc)
    code = run_child(command, env, fresh_names)
    return die_by_signal(-code) if code < 0 else code


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
