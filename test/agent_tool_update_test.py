#!/usr/bin/env python3
import hashlib
import io
import os
import sys
import tarfile
import tempfile
import unittest
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader
from unittest import mock

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SCRIPT = os.path.join(REPO, "host", "agent-tool-update")
sys.dont_write_bytecode = True
loader = SourceFileLoader("agent_tool_update", SCRIPT)
tu = module_from_spec(spec_from_loader("agent_tool_update", loader))
loader.exec_module(tu)

SPEC = {"repo": "o/r", "asset": tu.re.compile(r"tool-linux"), "member": None}


def release(tag, assets=("tool-linux",), prerelease=False, draft=False):
    return {"tag_name": tag, "prerelease": prerelease, "draft": draft, "assets": [{"name": a, "digest": "sha256:" + "0" * 64, "browser_download_url": "https://x/" + a} for a in assets]}


def tgz(entries):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as archive:
        for name, data, kind in entries:
            info = tarfile.TarInfo(name)
            info.type = kind
            info.size = len(data) if kind == tarfile.REGTYPE else 0
            archive.addfile(info, io.BytesIO(data) if kind == tarfile.REGTYPE else None)
    return buf.getvalue()


class PickRelease(unittest.TestCase):
    def test_newest_in_same_major(self):
        rels = [release("v1.3.0"), release("v1.4.1"), release("v2.0.0"), release("v1.9.0", prerelease=True), release("v1.8.0", draft=True)]
        version, rel, _ = tu.pick_release(rels, (1, 2, 0), SPEC, allow_major=False)
        self.assertEqual(rel["tag_name"], "v1.4.1")
        self.assertEqual(tu.held_majors(rels, (1, 2, 0), SPEC), ["v2.0.0"])

    def test_major_only_when_allowed(self):
        rels = [release("v2.1.0"), release("v1.2.0")]
        self.assertIsNone(tu.pick_release(rels, (1, 2, 0), SPEC, allow_major=False))
        self.assertEqual(tu.pick_release(rels, (1, 2, 0), SPEC, allow_major=True)[1]["tag_name"], "v2.1.0")

    def test_never_downgrades_and_needs_exactly_one_asset(self):
        self.assertIsNone(tu.pick_release([release("v1.1.0")], (1, 2, 0), SPEC, False))
        self.assertIsNone(tu.pick_release([release("v1.3.0", assets=())], (1, 2, 0), SPEC, False))
        self.assertIsNone(tu.pick_release([release("v1.3.0", assets=("tool-linux", "tool-linux"))], (1, 2, 0), SPEC, False))
        self.assertIsNone(tu.pick_release([release("v1.3.0", assets=("tool-linux.sig",))], (1, 2, 0), SPEC, False))


class Verify(unittest.TestCase):
    def test_digest_must_exist_and_match(self):
        data = b"binary"
        good = {"name": "a", "digest": "sha256:" + hashlib.sha256(data).hexdigest(), "browser_download_url": "u"}
        with mock.patch.object(tu, "fetch", return_value=data):
            self.assertEqual(tu.verified_bytes(good), data)
            with self.assertRaises(tu.UpdateError):
                tu.verified_bytes({**good, "digest": "sha256:" + "f" * 64})
            with self.assertRaises(tu.UpdateError):
                tu.verified_bytes({**good, "digest": ""})
            with self.assertRaises(tu.UpdateError):
                tu.verified_bytes({**good, "digest": "md5:abc"})


class Extract(unittest.TestCase):
    def test_single_regular_member(self):
        self.assertEqual(tu.extract_binary(tgz([("./tool", b"x", tarfile.REGTYPE)]), "tool"), b"x")
        self.assertEqual(tu.extract_binary(b"raw", None), b"raw")

    def test_refuses_links_missing_and_duplicates(self):
        for entries in ([("tool", b"", tarfile.SYMTYPE)], [("other", b"x", tarfile.REGTYPE)], [("tool", b"a", tarfile.REGTYPE), ("./tool", b"b", tarfile.REGTYPE)], [("../tool", b"x", tarfile.REGTYPE), ("sub/tool", b"y", tarfile.REGTYPE)]):
            with self.subTest(entries=[e[0] for e in entries]):
                with self.assertRaises(tu.UpdateError):
                    tu.extract_binary(tgz(entries), "tool")


class Install(unittest.TestCase):
    def test_refuses_a_binary_reporting_the_wrong_version(self):
        with tempfile.TemporaryDirectory() as dest:
            script = b"#!/bin/sh\necho tool v9.9.9\n"
            with self.assertRaises(tu.UpdateError):
                tu.install("tool", script, (1, 3, 0), dest, chown=False)
            self.assertFalse(os.path.exists(os.path.join(dest, "tool")))
            tu.install("tool", b"#!/bin/sh\necho tool v1.3.0\n", (1, 3, 0), dest, chown=False)
            self.assertEqual(oct(os.stat(os.path.join(dest, "tool")).st_mode & 0o777), "0o755")
            self.assertEqual(tu.installed_version(os.path.join(dest, "tool")), (1, 3, 0))


class NeverRoot(unittest.TestCase):
    def test_version_checks_drop_to_nobody_when_root(self):
        with mock.patch.object(tu.os, "geteuid", return_value=0), mock.patch.object(tu.subprocess, "run") as run:
            run.return_value = mock.Mock(stdout="tool v1.2.3\n")
            with tempfile.NamedTemporaryFile() as f:
                self.assertEqual(tu.installed_version(f.name), (1, 2, 3))
            kwargs = run.call_args.kwargs
            self.assertEqual((kwargs["user"], kwargs["group"], kwargs["extra_groups"]), ("nobody", "nogroup", []))
            self.assertEqual(kwargs["env"]["HOME"], "/nonexistent")
            self.assertEqual(kwargs["stdin"], tu.subprocess.DEVNULL)
            self.assertTrue(kwargs["start_new_session"])


class Tags(unittest.TestCase):
    def test_suffixed_tags_are_not_versions(self):
        rels = [release("v1.3.0-rc1"), release("v1.3.0-beta"), release("v1.2.1")]
        self.assertEqual(tu.pick_release(rels, (1, 2, 0), SPEC, False)[1]["tag_name"], "v1.2.1")
        self.assertIsNone(tu.tag_version("v2.3.0-rc1"))


def fake_bin(path, version):
    with open(path, "w") as handle:
        handle.write(f"#!/bin/sh\necho tool v{version}\n")
    os.chmod(path, 0o755)


class Flow(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dest = self.tmp.name
        self.state = {}
        self.spec = {"repo": "o/r", "asset": tu.re.compile(r"tool-linux"), "member": None}
        self.good = b"#!/bin/sh\necho tool v1.2.0\n"
        self.rels = [{"tag_name": "v1.2.0", "assets": [{"name": "tool-linux", "digest": "sha256:" + hashlib.sha256(self.good).hexdigest(), "browser_download_url": "u12"}]},
                     {"tag_name": "v2.0.0", "assets": [{"name": "tool-linux", "digest": "sha256:" + "1" * 64, "browser_download_url": "u20"}]}]

    def run_tool(self, **kw):
        def fetch(url, **_):
            return tu.json.dumps(self.rels).encode() if "api.github.com" in url else self.good
        with mock.patch.object(tu, "fetch", side_effect=fetch):
            tu.update_tool("tool", self.spec, self.dest, kw.get("allow_major", False), kw.get("dry_run", False), kw.get("reinstall", False), False, self.state, kw.get("pin"))

    def test_unreadable_version_never_guesses_a_major(self):
        with open(os.path.join(self.dest, "tool"), "w") as handle:
            handle.write("#!/bin/sh\necho broken\n")
        os.chmod(os.path.join(self.dest, "tool"), 0o755)
        with self.assertRaises(tu.UpdateError):
            self.run_tool()

    def test_missing_binary_needs_allow_major(self):
        with self.assertRaises(tu.UpdateError):
            self.run_tool()

    def test_tampered_binary_is_replaced_with_the_release_copy(self):
        path = os.path.join(self.dest, "tool")
        with open(path, "w") as handle:
            handle.write("#!/bin/sh\necho tool v1.2.0\n# planted\n")
        os.chmod(path, 0o755)
        held = open(path, "r+b")
        self.addCleanup(held.close)
        if sys.platform == "darwin":
            self.run_tool()
        else:
            with self.assertRaises(tu.UpdateError, msg="PLATFORM: needs Linux ETXTBSY, a file held open for writing can still be executed here"):
                self.run_tool()
            self.run_tool(pin=(1, 2, 0))
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), self.good)
        held.seek(0, 2)
        held.write(b"# written through an old handle\n")
        held.flush()
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), self.good)
        self.assertEqual(self.state["tool"]["sha256"], hashlib.sha256(self.good).hexdigest())

    def test_tampered_file_without_a_write_handle_is_replaced_by_the_daily_verify(self):
        path = os.path.join(self.dest, "tool")
        with open(path, "w") as handle:
            handle.write("#!/bin/sh\necho tool v1.2.0\n# planted\n")
        os.chmod(path, 0o755)
        self.run_tool()
        with open(path, "rb") as handle:
            self.assertEqual(handle.read(), self.good)

    def test_matching_binary_is_recorded_then_skipped(self):
        path = os.path.join(self.dest, "tool")
        with open(path, "wb") as handle:
            handle.write(self.good)
        os.chmod(path, 0o755)
        self.run_tool()
        self.assertEqual(self.state["tool"]["version"], "1.2.0")
        with mock.patch.object(tu, "verified_bytes", side_effect=AssertionError("should not download")):
            self.run_tool()

    def test_reinstall_replaces_even_a_matching_file(self):
        path = os.path.join(self.dest, "tool")
        with open(path, "wb") as handle:
            handle.write(self.good)
        os.chmod(path, 0o755)
        inode = os.stat(path).st_ino
        self.run_tool(reinstall=True)
        self.assertNotEqual(os.stat(path).st_ino, inode)


if __name__ == "__main__":
    unittest.main()
