#!/usr/bin/env python3
import json
import os
import subprocess
import sys
import tempfile
import unittest
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WRAPPER = os.environ.get("BROKER_SUDO_EXEC", os.path.join(REPO, "host", "broker-sudo-exec"))
sys.dont_write_bytecode = True
loader = SourceFileLoader("broker_sudo_exec", WRAPPER)
wrapper = module_from_spec(spec_from_loader("broker_sudo_exec", loader))
loader.exec_module(wrapper)

ALLOWED = [
    ["id", "-u"],
    ["apt-get", "install", "-y", "weston"],
    ["usermod", "-aG", "render,video", "agent"],
    ["install", "-m", "0755", "/srv/agent/x", "/usr/local/bin/x"],
    ["chmod", "g+s", "/srv/agent/d"],
    ["chmod", "-R", "0755", "/srv/agent/d"],
    ["mkdir", "-pm", "2775", "/srv/agent/shared"],
    ["systemctl", "restart", "tailscaled"],
    ["tar", "-xzf", "/srv/agent/a.tgz", "-C", "/srv/agent/out"],
    ["find", "/srv/agent", "-name", "*.log"],
]

REFUSED = {
    "denied program": [["bash", "-c", "id"], ["sh"], ["python3", "-c", "1"], ["awk", "1"], ["env", "id"], ["sudo", "id"],
                       ["vi"], ["docker", "ps"], ["crontab", "-l"], ["git", "pull"], ["add-apt-repository", "ppa:x/y"], ["/usr/bin/vim.basic"]],
    "protected path": [["cat", "/etc/sudoers"], ["cp", "x", "/etc/sudoers.d/y"], ["cat", "--file=/etc/shadow"], ["ls", "~"], ["/root/bin/tool"],
                       ["ls", "~operator/the-broker"], ["cat", "/srv/agent/.ssh/id_ed25519"], ["cat", "/srv/agent/app/.env"],
                       ["cat", "/home/agent/.config/gh/hosts.yml"], ["dd", "of=/dev/nvme0n1"], ["tar", "-C/root", "-xf", "a"],
                       ["cat", "/srv/agent/policy.yaml"], ["/usr/local/bin/broker-umask-exec", "id"], ["cp", "/srv/agent/x", "/usr/local/lib/the-broker/runner.py"], ["cat", "/etc/the-broker/gitconfig"], ["cat", "/etc/ld.so.preload"]],
    "setuid mode": [["chmod", "4755", "x"], ["chmod", "04755", "x"], ["chmod", "u+s", "x"], ["chmod", "+s", "x"],
                    ["chmod", "a=rwxs", "x"], ["chmod", "go-w,u+s", "x"], ["install", "-m", "6755", "a", "b"],
                    ["install", "-Dm4755", "a", "b"], ["install", "--mode=u+s", "a", "b"], ["mkdir", "--mode", "7777", "d"]],
    "chmod --reference": [["chmod", "--reference=/usr/bin/sudo", "x"]],
    "protected account": [["usermod", "-aG", "sudo", "agent"], ["usermod", "-aG", "video,docker", "agent"],
                          ["usermod", "-aGsudo", "agent"], ["useradd", "-u", "0", "x"], ["gpasswd", "-a", "agent", "root"],
                          ["usermod", "--groups=disk", "agent"]],
    "non-unique uid": [["useradd", "-o", "-u", "1001", "x"], ["usermod", "--non-unique", "-u", "1000", "x"]],
    "local .deb": [["apt-get", "install", "/srv/agent/evil.deb"], ["apt", "install", "x.deb"], ["dpkg", "-x", "y.deb", "d"]],
    "denied option for apt": [["apt-get", "-o", "APT::Get::x=1", "install", "y"], ["apt-get", "-oDir=/srv", "install", "y"],
                              ["apt", "--option=x=1", "install", "y"], ["apt-get", "-yc", "/srv/agent/apt.conf", "update"]],
    "denied option for dpkg": [["dpkg", "-i", "x"], ["dpkg", "--root=/srv/agent/r", "-l"], ["dpkg", "--unpack", "x"]],
    "denied option for find": [["find", "/srv", "-exec", "id", ";"], ["find", "/srv", "-delete"], ["find", "/srv", "-fprint", "x"]],
    "denied option for tar": [["tar", "--to-command=id", "-xf", "a"], ["tar", "--to-com=id", "-xf", "a"], ["tar", "xIf", "zstd", "a"],
                              ["tar", "-xIzstd", "-f", "a"], ["tar", "--checkpoint-action=exec=id", "-cf", "a", "b"]],
    "denied option for rsync": [["rsync", "-e", "ssh", "a", "b"], ["rsync", "-avze", "ssh", "a", "b"], ["rsync", "--rsync-path=id", "a", "b"]],
    "relative command path": [["./run.sh"], ["bin/tool"]],
    "command not found": [["definitely-not-a-command"], ["/usr/bin/definitely-not-a-command"]],
    "non-printable or non-ASCII": [["echo", "a\nb"], ["echo", "a\x7fb"], ["echo", "a\x1bb"], ["cp", "/srv/agent/x", "/usr/local/bin/x\u202e\u200b"],
                                   ["echo", "\u0430pt"]],
    "relative path argument": [["cp", "/srv/agent/x", "etc/systemd/system/evil.service"], ["find", ".", "-name", "x"], ["cp", "../x", "/srv/agent/y"]],
}


class CheckTest(unittest.TestCase):
    def test_allowed(self):
        for argv in ALLOWED:
            with self.subTest(argv=argv):
                real, final = wrapper.check(argv, "/")
                self.assertEqual(final[1:], argv[1:])
                self.assertTrue(os.path.isabs(final[0]) and os.path.isabs(real))

    def test_refused(self):
        for reason, cases in REFUSED.items():
            for argv in cases:
                with self.subTest(argv=argv):
                    with self.assertRaises(wrapper.Refused) as ctx:
                        wrapper.check(argv, "/")
                    self.assertIn(reason, str(ctx.exception))

    def test_cwd_must_be_root(self):
        for cwd in ("/home/operator/the-broker", "/etc", "/srv/agent"):
            with self.subTest(cwd=cwd), self.assertRaisesRegex(wrapper.Refused, "working directory must be /"):
                wrapper.check(["id"], cwd)

    def test_symlink_into_protected_path(self):
        with tempfile.TemporaryDirectory() as tmp:
            os.symlink("/etc/sudoers.d", os.path.join(tmp, "innocent"))
            with self.assertRaisesRegex(wrapper.Refused, "protected path: /etc/sudoers.d/x"):
                wrapper.check(["cp", "/srv/agent/a", os.path.join(tmp, "innocent", "x")], "/")

    def test_agent_written_binary_fails_provenance(self):
        with tempfile.TemporaryDirectory() as tmp:
            tool = os.path.join(tmp, "tool")
            with open(tool, "w") as f:
                f.write("#!/bin/true\n")
            os.chmod(tool, 0o755)
            with self.assertRaisesRegex(wrapper.Refused, "untrusted path"):
                wrapper.check([tool], "/")

    def test_symlinked_argv0_in_agent_dir_fails_provenance(self):
        with tempfile.TemporaryDirectory() as tmp:
            link = os.path.join(tmp, "cp")
            os.symlink("/usr/bin/cp", link)
            with self.assertRaisesRegex(wrapper.Refused, "untrusted path"):
                wrapper.check([link, "/srv/agent/a", "/usr/local/bin/a"], "/")

    def test_resolved_argv0_kept_but_realpath_execed(self):
        real, final = wrapper.check(["/usr/bin/id"], "/")
        self.assertEqual(final[0], "/usr/bin/id")
        self.assertEqual(real, os.path.realpath("/usr/bin/id"))

def run(*args):
    return subprocess.run([WRAPPER, *args], capture_output=True, text=True, cwd="/")

class CliTest(unittest.TestCase):
    def test_check_allowed_prints_one_json_line(self):
        proc = run("--check", "--", "id", "-u")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(proc.stdout.count("\n"), 1)
        self.assertEqual(json.loads(proc.stdout), ["/usr/bin/id", "-u"])

    def test_check_refused_exits_3(self):
        proc = run("--check", "--", "bash", "-c", "id")
        self.assertEqual(proc.returncode, 3)
        self.assertEqual(proc.stderr, "broker-sudo-exec: refused: denied program: bash\n")
        self.assertEqual(proc.stdout, "")

    def test_usage_errors_exit_2(self):
        for args in (["--check", "id"], ["--check", "--"], [], ["id"]):
            with self.subTest(args=args):
                self.assertEqual(run(*args).returncode, 2)

    def test_exec_as_non_root_exits_2(self):
        if os.geteuid() == 0:
            self.skipTest("must run as non-root")
        proc = run("--", "id", "-u")
        self.assertEqual(proc.returncode, 2)
        self.assertIn("must run as root", proc.stderr)


if __name__ == "__main__":
    unittest.main()
