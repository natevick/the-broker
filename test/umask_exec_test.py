#!/usr/bin/env python3
import os
import signal
import stat
import subprocess
import tempfile
import time
import unittest

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
FRONT_END = os.path.join(REPO, "host", "broker-umask-exec")
RUNNER = os.path.join(REPO, "host", "runner.py")
INSTALLED_RUNNER = "/usr/local/lib/the-broker/runner.py"
PIPE_AND_XFSZ = (1 << (signal.SIGPIPE - 1)) | (1 << (signal.SIGXFSZ - 1))
IGNORED_SIGNAL_MASK = (
    "use Config; no warnings; @n = split ' ', $Config{sig_name}; @v = split ' ', $Config{sig_num}; $m = 0; "
    "for $i (1 .. $#n) { $m |= 1 << ($v[$i] - 1) if $v[$i] > 0 && $SIG{$n[$i]} eq 'IGNORE' } printf qq(%x\\n), $m"
)
MODE_OF = r"""perl -e 'printf "%o\n", (stat $ARGV[0])[2] & 07777'"""


def pid_exists(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    return True


class UmaskExecTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.bin = os.path.join(self.tmp.name, "bin")
        os.mkdir(self.bin)
        self.work = os.path.join(self.tmp.name, "work")
        os.mkdir(self.work)
        self.env = {"PATH": self.bin + ":/usr/bin:/bin", "TMPDIR": self.work}
        with open(FRONT_END) as f:
            text = f.read()
        self.assertIn(INSTALLED_RUNNER, text)
        WRAPPER_PATH = os.path.join(self.bin, "broker-umask-exec")
        with open(WRAPPER_PATH, "w") as f:
            f.write(text.replace(INSTALLED_RUNNER, RUNNER))
        os.chmod(WRAPPER_PATH, 0o755)
        self.wrapper = WRAPPER_PATH

    def add_command(self, name, body):
        path = os.path.join(self.bin, name)
        with open(path, "w") as f:
            f.write("#!/bin/sh\n" + body)
        os.chmod(path, 0o755)

    def run_wrapper(self, *args, **kwargs):
        return subprocess.run([self.wrapper, *args], env=self.env, capture_output=True, text=True, timeout=30, **kwargs)

    def leftovers(self):
        return os.listdir(self.work)

    def start(self, *args):
        proc = subprocess.Popen([self.wrapper, *args], env=self.env, stdout=subprocess.PIPE, text=True)
        self.addCleanup(proc.kill)
        self.addCleanup(proc.stdout.close)
        return proc

    def wait_ready(self, proc):
        self.assertEqual(proc.stdout.readline().strip(), "ready")

    def test_without_the_flag_it_sets_umask_002_and_passes_the_exit_code_through(self):
        result = self.run_wrapper("sh", "-c", "umask; exit 5")
        self.assertEqual(result.stdout.strip(), "0002")
        self.assertEqual(result.returncode, 5)
        self.assertEqual(self.leftovers(), [])

    def test_without_the_flag_the_command_replaces_the_wrapper(self):
        proc = subprocess.Popen([self.wrapper, "sh", "-c", "echo $$"], env=self.env, stdout=subprocess.PIPE, text=True)
        out, _ = proc.communicate(timeout=30)
        self.assertEqual(int(out), proc.pid)

    def test_fresh_dir_is_a_private_writable_dir_set_in_every_listed_variable(self):
        script = f'test "$A" = "$B" && echo "$A" && {MODE_OF} "$A" && touch "$A/x" && umask'
        result = self.run_wrapper("--fresh-dir", "A,B", "--", "sh", "-c", script)
        self.assertEqual(result.returncode, 0, result.stderr)
        path, mode, umask = result.stdout.split()
        self.assertTrue(path.startswith(self.work + "/"))
        self.assertEqual(mode, "700")
        self.assertEqual(umask, "0002")

    def test_fresh_dir_is_removed_with_its_contents_and_the_exit_code_survives(self):
        result = self.run_wrapper("--fresh-dir", "A", "--", "sh", "-c", 'mkdir "$A/d" && touch "$A/d/f"; exit 7')
        self.assertEqual(result.returncode, 7)
        self.assertEqual(self.leftovers(), [])

    def test_each_run_gets_a_different_dir(self):
        first = self.run_wrapper("--fresh-dir", "A", "--", "sh", "-c", 'echo "$A"').stdout
        second = self.run_wrapper("--fresh-dir", "A", "--", "sh", "-c", 'echo "$A"').stdout
        self.assertNotEqual(first, second)

    def test_sigterm_is_forwarded_and_the_childs_exit_code_wins(self):
        proc = self.start("--fresh-dir", "A", "--", "sh", "-c", 'trap "exit 3" TERM; echo ready; while :; do sleep 0.05; done')
        self.wait_ready(proc)
        proc.send_signal(signal.SIGTERM)
        self.assertEqual(proc.wait(timeout=10), 3)
        self.assertEqual(self.leftovers(), [])

    def test_sigint_is_forwarded(self):
        proc = self.start("--fresh-dir", "A", "--", "sh", "-c", 'trap "exit 4" INT; echo ready; while :; do sleep 0.05; done')
        self.wait_ready(proc)
        proc.send_signal(signal.SIGINT)
        self.assertEqual(proc.wait(timeout=10), 4)
        self.assertEqual(self.leftovers(), [])

    def test_a_child_killed_by_a_signal_makes_the_wrapper_die_by_the_same_signal(self):
        proc = self.start("--fresh-dir", "A", "--", "sh", "-c", "echo ready; exec sleep 30")
        self.wait_ready(proc)
        proc.send_signal(signal.SIGTERM)
        self.assertEqual(proc.wait(timeout=10), -signal.SIGTERM)
        self.assertEqual(self.leftovers(), [])

    def test_a_child_that_kills_itself_with_sigkill_still_gets_its_dir_removed(self):
        result = self.run_wrapper("--fresh-dir", "A", "--", "sh", "-c", "kill -KILL $$")
        self.assertEqual(result.returncode, -signal.SIGKILL)
        self.assertEqual(self.leftovers(), [])

    def test_the_forwarded_signal_does_not_orphan_the_child(self):
        pidfile = os.path.join(self.work, "pid")
        proc = self.start("--fresh-dir", "A", "--", "sh", "-c", f"echo $$ > {pidfile}; echo ready; exec sleep 30")
        self.wait_ready(proc)
        with open(pidfile) as f:
            pid = int(f.read())
        proc.send_signal(signal.SIGTERM)
        proc.wait(timeout=10)
        deadline = time.time() + 5
        while time.time() < deadline and pid_exists(pid):
            time.sleep(0.05)
        self.assertFalse(pid_exists(pid))

    def test_a_missing_command_is_127_and_leaves_no_dir(self):
        result = self.run_wrapper("--fresh-dir", "A", "--", "definitely-not-a-command")
        self.assertEqual(result.returncode, 127)
        self.assertEqual(self.leftovers(), [])

    def test_a_non_executable_command_is_126(self):
        path = os.path.join(self.work, "plain")
        open(path, "w").close()
        os.chmod(path, stat.S_IRUSR | stat.S_IWUSR)
        self.assertEqual(self.run_wrapper("--fresh-dir", "A", "--", path).returncode, 126)
        self.assertEqual(self.run_wrapper(path).returncode, 126)

    def test_bad_flag_usage_runs_nothing(self):
        marker = os.path.join(self.work, "ran")
        touch = ["--", "touch", marker]
        for args in (["--fresh-dir"], ["--fresh-dir", "A"], ["--fresh-dir", "A"] + touch[:1], ["--fresh-dir", "A B", *touch],
                     ["--fresh-dir", "A;B", *touch], ["--fresh-dir", "", *touch], ["--setenv"], ["--setenv", "A=1"],
                     ["--setenv", "A", *touch], ["--setenv", "1A=x", *touch], ["--setenv", "A B=x", *touch],
                     ["--setenv", "A=1", "touch", marker], ["--setenv", "A=1", "--bogus", "x", *touch]):
            with self.subTest(args=args):
                self.assertEqual(self.run_wrapper(*args).returncode, 2)
        self.assertFalse(os.path.exists(marker))

    def test_setenv_sets_every_variable_verbatim_and_overrides_the_inherited_value(self):
        self.env["HOME"] = "/home/real"
        result = self.run_wrapper("--setenv", "HOME=/srv/empty", "--setenv", "B=x=y z", "--", "sh", "-c", 'echo "$HOME|$B"')
        self.assertEqual(result.stdout.strip(), "/srv/empty|x=y z")

    def test_setenv_alone_replaces_the_wrapper_and_keeps_umask_002(self):
        proc = subprocess.Popen([self.wrapper, "--setenv", "A=1", "--", "sh", "-c", "echo $$; umask"], env=self.env, stdout=subprocess.PIPE, text=True)
        out, _ = proc.communicate(timeout=30)
        pid, umask = out.split()
        self.assertEqual(int(pid), proc.pid)
        self.assertEqual(umask, "0002")

    def test_a_command_that_looks_like_an_assignment_or_a_flag_is_the_command(self):
        for name in ("HOME=x", "--fresh-dir", "--setenv"):
            with self.subTest(name=name):
                self.add_command(name, 'echo "ran:$HOME"\n')
                for flags in (["--setenv", "HOME=/srv/empty"], ["--fresh-dir", "A"], ["--setenv", "HOME=/srv/empty", "--fresh-dir", "A"]):
                    result = self.run_wrapper(*flags, "--", name, "badger")
                    self.assertEqual(result.stdout.strip(), "ran:/srv/empty" if "--setenv" in flags else "ran:")

    def sigign(self, *argv):
        if os.path.exists("/proc/self/status"):
            out = subprocess.run([*argv, "sh", "-c", "grep -E '^SigIgn:' /proc/self/status"], env=self.env, capture_output=True, text=True, timeout=30).stdout
            return int(out.split()[1], 16)
        out = subprocess.run([*argv, "perl", "-e", IGNORED_SIGNAL_MASK], env=self.env, capture_output=True, text=True, timeout=30).stdout
        return int(out.split()[0], 16)

    def test_the_no_flag_path_is_the_old_behaviour(self):
        self.assertEqual(self.sigign(self.wrapper), self.sigign())
        self.assertEqual(self.sigign(self.wrapper) & PIPE_AND_XFSZ, 0)
        pipe = self.run_wrapper("bash", "-c", "set -o pipefail; yes | head -1 >/dev/null; exit $?")
        self.assertEqual(pipe.returncode, 141)

    def test_the_no_flag_path_runs_a_script_without_a_shebang_under_sh(self):
        path = os.path.join(self.work, "noshebang")
        with open(path, "w") as f:
            f.write("echo ran-under-sh\n")
        os.chmod(path, 0o755)
        result = self.run_wrapper(path)
        self.assertEqual((result.returncode, result.stdout.strip()), (0, "ran-under-sh"))

    def test_the_flag_paths_reset_sigpipe_and_sigxfsz_for_the_command(self):
        for flags in (["--setenv", "A=1", "--"], ["--fresh-dir", "A", "--"]):
            with self.subTest(flags=flags):
                self.assertEqual(self.sigign(self.wrapper, *flags) & PIPE_AND_XFSZ, 0)
                pipe = self.run_wrapper(*flags, "bash", "-c", "set -o pipefail; yes | head -1 >/dev/null; exit $?")
                self.assertEqual(pipe.returncode, 141)

    def test_a_signal_during_startup_still_gets_the_fresh_dir_removed(self):
        proc = self.start("--fresh-dir", "A", "--", "sh", "-c", "echo ready; exec sleep 30")
        self.wait_ready(proc)
        proc.send_signal(signal.SIGHUP)
        proc.wait(timeout=10)
        self.assertEqual(self.leftovers(), [])


if __name__ == "__main__":
    unittest.main(verbosity=0)
