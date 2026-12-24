#!/usr/bin/env python3
import os
import subprocess
import tempfile
import unittest

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

FAKE_CURL = """#!/bin/sh
{ printf '%s\\n' "$@"; printf '%s\\n' '---'; } >> "$CURL_ARGV_LOG"
{ cat; printf '%s\\n' '---'; } >> "$CURL_STDIN_LOG"
prev=""
for a in "$@"; do
  if [ "$prev" = "-D" ]; then printf 'HTTP/2 200\\r\\nETag: "etag-1"\\r\\n\\r\\n' > "$a"; fi
  prev="$a"
done
case "$*" in
  *oauth/token*) if [ -n "$FAKE_NO_TOKEN" ]; then echo '{}'; else echo '{"access_token":"tok-ACCESS"}'; fi ;;
  *) echo '{"ok":true}' ;;
esac
"""

KEYS = {
    "perplexity-api": {"PERPLEXITY_API_KEY": "k-pplx"},
    "tailscale-api": {"TS_OAUTH_CLIENT_ID": "id-ts", "TS_OAUTH_SECRET": "secret-ts"},
    "gemini-image": {"GEMINI_API_KEY": "k-gemini"},
}


class Run:
    def __init__(self, name, args, env=None, drop=()):
        self.tmp = tempfile.TemporaryDirectory()
        tmp = self.tmp.name
        curl = os.path.join(tmp, "curl")
        with open(curl, "w") as f:
            f.write(FAKE_CURL)
        os.chmod(curl, 0o755)
        self.argv_log = os.path.join(tmp, "argv.log")
        self.stdin_log = os.path.join(tmp, "stdin.log")
        keys = {k: v for k, v in KEYS[name].items() if k not in drop}
        full_env = {"PATH": tmp + ":/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "HOME": tmp, "CURL_ARGV_LOG": self.argv_log, "CURL_STDIN_LOG": self.stdin_log, **keys, **(env or {})}
        self.result = subprocess.run([os.path.join(REPO, "host", name), *args], env=full_env, capture_output=True, text=True, timeout=30, stdin=subprocess.DEVNULL)
        self.calls = self.read(self.argv_log)
        self.stdin = self.read(self.stdin_log)

    @staticmethod
    def read(path):
        try:
            with open(path) as f:
                return [chunk.strip("\n").split("\n") for chunk in f.read().split("---\n")[:-1]]
        except FileNotFoundError:
            return []

    def close(self):
        self.tmp.cleanup()


class WrapperCase(unittest.TestCase):
    def run_wrapper(self, name, args, env=None, drop=()):
        run = Run(name, args, env, drop)
        self.addCleanup(run.close)
        return run

    def urls(self, run):
        return [a for call in run.calls for a in call if a.startswith("http")]


class Perplexity(WrapperCase):
    def test_posts_the_body_to_the_pinned_host(self):
        run = self.run_wrapper("perplexity-api", ['{"model":"sonar"}'])
        self.assertEqual(run.result.returncode, 0)
        self.assertEqual(self.urls(run), ["https://api.perplexity.ai/chat/completions"])
        call = run.calls[0]
        self.assertEqual(call[call.index("--data-raw") + 1], '{"model":"sonar"}')
        self.assertIn("Content-Type: application/json", call)
        self.assertEqual(call[call.index("--max-time") + 1], "45")

    def test_the_key_is_a_bearer_header_in_the_curl_config(self):
        run = self.run_wrapper("perplexity-api", ["{}"])
        self.assertEqual(run.stdin[0], ['header = "Authorization: Bearer k-pplx"'])

    def test_no_body_is_a_usage_error_and_curl_is_not_run(self):
        run = self.run_wrapper("perplexity-api", [])
        self.assertEqual(run.result.returncode, 2)
        self.assertIn("usage: perplexity-api", run.result.stderr)
        self.assertEqual(run.calls, [])

    def test_a_missing_key_is_exit_2_and_names_the_variable(self):
        run = self.run_wrapper("perplexity-api", ["{}"], drop=("PERPLEXITY_API_KEY",))
        self.assertEqual(run.result.returncode, 2)
        self.assertIn("PERPLEXITY_API_KEY not set", run.result.stderr)
        self.assertEqual(run.calls, [])


class Gemini(WrapperCase):
    def test_default_model_on_the_pinned_host(self):
        run = self.run_wrapper("gemini-image", ['{"contents":[]}'])
        self.assertEqual(run.result.returncode, 0)
        self.assertEqual(self.urls(run), ["https://generativelanguage.googleapis.com/v1beta/models/gemini-3-pro-image:generateContent"])
        call = run.calls[0]
        self.assertEqual(call[call.index("--data-raw") + 1], '{"contents":[]}')
        self.assertEqual(call[call.index("--max-time") + 1], "120")

    def test_a_second_argument_picks_the_model(self):
        run = self.run_wrapper("gemini-image", ["{}", "gemini-2.5-flash-image.v1_x"])
        self.assertEqual(self.urls(run), ["https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash-image.v1_x:generateContent"])

    def test_a_model_id_that_could_escape_the_url_is_refused_before_curl_runs(self):
        for bad in ("a/b", "a b", "x;y", "m?key=1", "m#frag", "../x", "m:other"):
            with self.subTest(model=bad):
                run = self.run_wrapper("gemini-image", ["{}", bad])
                self.assertEqual(run.result.returncode, 2)
                self.assertIn("invalid model id", run.result.stderr)
                self.assertEqual(run.calls, [])

    def test_the_key_is_an_api_key_header_in_the_curl_config(self):
        run = self.run_wrapper("gemini-image", ["{}"])
        self.assertEqual(run.stdin[0], ['header = "x-goog-api-key: k-gemini"'])

    def test_no_body_and_no_key_are_exit_2(self):
        self.assertEqual(self.run_wrapper("gemini-image", []).result.returncode, 2)
        run = self.run_wrapper("gemini-image", ["{}"], drop=("GEMINI_API_KEY",))
        self.assertEqual(run.result.returncode, 2)
        self.assertIn("GEMINI_API_KEY not set", run.result.stderr)
        self.assertEqual(run.calls, [])


class Tailscale(WrapperCase):
    def test_exchanges_the_oauth_client_then_calls_the_pinned_tailnet_path(self):
        run = self.run_wrapper("tailscale-api", ["GET", "acl"])
        self.assertEqual(run.result.returncode, 0)
        self.assertEqual(self.urls(run), ["https://api.tailscale.com/api/v2/oauth/token", "https://api.tailscale.com/api/v2/tailnet/-/acl"])
        self.assertIn('data-urlencode = "client_id=id-ts"', run.stdin[0])
        self.assertIn('data-urlencode = "client_secret=secret-ts"', run.stdin[0])
        self.assertEqual(run.stdin[1], ['header = "Authorization: Bearer tok-ACCESS"'])

    def test_a_leading_slash_on_the_path_is_dropped(self):
        run = self.run_wrapper("tailscale-api", ["GET", "/acl"])
        self.assertEqual(self.urls(run)[-1], "https://api.tailscale.com/api/v2/tailnet/-/acl")

    def test_get_reports_the_status_line_and_the_etag_on_stderr(self):
        run = self.run_wrapper("tailscale-api", ["GET", "acl"])
        self.assertIn(">> HTTP/2 200", run.result.stderr)
        self.assertIn(">> ETag: etag-1", run.result.stderr)

    def test_post_sends_the_body_as_binary_with_the_if_match_etag(self):
        run = self.run_wrapper("tailscale-api", ["POST", "acl", "--data", "// keep me\n{}", "--if-match", "etag-1"])
        call = run.calls[1]
        self.assertEqual(call[call.index("-X") + 1], "POST")
        self.assertEqual(call[call.index("--data-binary") + 1], "// keep me")
        self.assertIn('If-Match: "etag-1"', call)
        self.assertIn("Content-Type: application/hujson", call)
        self.assertNotIn("ETag", run.result.stderr)

    def test_dash_d_and_content_type_work(self):
        run = self.run_wrapper("tailscale-api", ["POST", "acl", "-d", "{}", "--content-type", "application/json"])
        call = run.calls[1]
        self.assertEqual(call[call.index("--data-binary") + 1], "{}")
        self.assertIn("Content-Type: application/json", call)

    def test_a_bad_method_is_refused_before_curl_runs(self):
        for method in ("get", "TRACE", "HEAD", "../x"):
            with self.subTest(method=method):
                run = self.run_wrapper("tailscale-api", [method, "acl"])
                self.assertEqual(run.result.returncode, 2)
                self.assertIn("bad method", run.result.stderr)
                self.assertEqual(run.calls, [])

    def test_a_path_that_could_leave_the_pinned_host_or_prefix_is_refused(self):
        for bad in ("http://evil.example/x", "https://evil.example/x", "../acl", "a/../b", "..", "/"):
            with self.subTest(path=bad):
                run = self.run_wrapper("tailscale-api", ["GET", bad])
                self.assertEqual(run.result.returncode, 2)
                self.assertIn("invalid path", run.result.stderr)
                self.assertEqual(run.calls, [])

    def test_an_empty_path_is_refused_before_curl_runs(self):
        run = self.run_wrapper("tailscale-api", ["GET", ""])
        self.assertNotEqual(run.result.returncode, 0)
        self.assertIn("missing path", run.result.stderr)
        self.assertEqual(run.calls, [])

    def test_an_unknown_option_is_refused_before_curl_runs(self):
        for bad in ("--dat", "-x", "--header"):
            with self.subTest(option=bad):
                run = self.run_wrapper("tailscale-api", ["GET", "acl", bad, "v"])
                self.assertEqual(run.result.returncode, 2)
                self.assertIn("unknown arg", run.result.stderr)
                self.assertEqual(run.calls, [])

    def test_a_failed_token_exchange_stops_before_the_api_call(self):
        run = self.run_wrapper("tailscale-api", ["GET", "acl"], env={"FAKE_NO_TOKEN": "1"})
        self.assertEqual(run.result.returncode, 1)
        self.assertIn("OAuth token exchange failed", run.result.stderr)
        self.assertEqual(len(run.calls), 1)

    def test_missing_credentials_stop_before_curl_runs(self):
        for key in KEYS["tailscale-api"]:
            with self.subTest(missing=key):
                run = self.run_wrapper("tailscale-api", ["GET", "acl"], drop=(key,))
                self.assertNotEqual(run.result.returncode, 0)
                self.assertIn(key, run.result.stderr)
                self.assertEqual(run.calls, [])

    def test_no_arguments_is_a_usage_error(self):
        run = self.run_wrapper("tailscale-api", [])
        self.assertNotEqual(run.result.returncode, 0)
        self.assertIn("usage: tailscale-api", run.result.stderr)
        self.assertEqual(run.calls, [])


if __name__ == "__main__":
    unittest.main(verbosity=0)
