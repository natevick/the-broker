#!/usr/bin/env python3
import os
import subprocess
import tempfile
import unittest

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

FAKE_CURL = """#!/bin/sh
{ printf '%s\\n' "$@"; printf '%s\\n' '---'; } >> "$CURL_ARGV_LOG"
{ cat; printf '%s\\n' '---'; } >> "$CURL_STDIN_LOG"
echo '{"access_token":"tok-SECRET-ACCESS"}'
"""

WRAPPERS = {
    "perplexity-api": (["{}"], {"PERPLEXITY_API_KEY": "SECRET-PPLX"}, 1),
    "tailscale-api": (["GET", "acl"], {"TS_OAUTH_CLIENT_ID": "SECRET-TSID", "TS_OAUTH_SECRET": "SECRET-TSSECRET"}, 2),
    "gemini-image": (["{}"], {"GEMINI_API_KEY": "SECRET-GEMINI"}, 1),
}


class CurlWrapperTest(unittest.TestCase):
    def run_wrapper(self, name, env_override=None, args=None):
        default_args, env, _ = WRAPPERS[name]
        args = args or default_args
        env = {**env, **(env_override or {})}
        with tempfile.TemporaryDirectory() as tmp:
            curl = os.path.join(tmp, "curl")
            with open(curl, "w") as f:
                f.write(FAKE_CURL)
            os.chmod(curl, 0o755)
            logs = {"CURL_ARGV_LOG": os.path.join(tmp, "argv.log"), "CURL_STDIN_LOG": os.path.join(tmp, "stdin.log")}
            full_env = {"PATH": tmp + ":/usr/bin:/bin", "HOME": tmp, **logs, **env}
            result = subprocess.run([os.path.join(REPO, "host", name), *args], env=full_env, capture_output=True, text=True, timeout=30, stdin=subprocess.DEVNULL)
            return result, {k: self.read(v) for k, v in logs.items()}

    @staticmethod
    def read(path):
        try:
            with open(path) as f:
                return [chunk.strip("\n").split("\n") for chunk in f.read().split("---\n")[:-1]]
        except FileNotFoundError:
            return []

    def test_every_curl_call_starts_with_q(self):
        for name, (_, _, calls) in WRAPPERS.items():
            with self.subTest(wrapper=name):
                _, logs = self.run_wrapper(name)
                argvs = logs["CURL_ARGV_LOG"]
                self.assertEqual(len(argvs), calls)
                self.assertTrue(all(argv[0] == "-q" for argv in argvs))

    def test_no_secret_appears_in_any_curl_argv(self):
        for name, (_, env, _) in WRAPPERS.items():
            with self.subTest(wrapper=name):
                _, logs = self.run_wrapper(name)
                flat = "\n".join("\n".join(argv) for argv in logs["CURL_ARGV_LOG"])
                for secret in list(env.values()) + ["tok-SECRET-ACCESS"]:
                    self.assertNotIn(secret, flat)

    def test_the_secret_reaches_curl_as_a_config_on_stdin(self):
        for name, (_, env, _) in WRAPPERS.items():
            with self.subTest(wrapper=name):
                _, logs = self.run_wrapper(name)
                argvs = logs["CURL_ARGV_LOG"]
                stdin = "\n".join("\n".join(chunk) for chunk in logs["CURL_STDIN_LOG"])
                self.assertTrue(all("-K" in argv and argv[argv.index("-K") + 1] == "-" for argv in argvs))
                for secret in env.values():
                    self.assertIn(secret, stdin)
                if name == "tailscale-api":
                    self.assertIn("tok-SECRET-ACCESS", stdin)

    def test_a_body_that_starts_with_an_at_sign_is_sent_as_text(self):
        for name in ("perplexity-api", "gemini-image"):
            with self.subTest(wrapper=name):
                _, logs = self.run_wrapper(name, args=["@/etc/hosts"])
                argv = logs["CURL_ARGV_LOG"][0]
                self.assertEqual(argv[argv.index("@/etc/hosts") - 1], "--data-raw")

    def test_a_key_that_cannot_be_written_into_a_curl_config_is_refused_before_curl_runs(self):
        for name, (_, env, _) in WRAPPERS.items():
            for bad in ('a"b', "a\\b", "a\nb"):
                with self.subTest(wrapper=name, bad=bad):
                    key = sorted(env)[-1]
                    result, logs = self.run_wrapper(name, {key: bad})
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(logs["CURL_ARGV_LOG"], [])


if __name__ == "__main__":
    unittest.main(verbosity=0)
