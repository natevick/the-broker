import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import * as crypto from "node:crypto";

const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "broker-awslogin-test-"));
const awsHome = path.join(tmp, "aws");
const cacheDir = path.join(awsHome, "sso", "cache");
fs.mkdirSync(cacheDir, { recursive: true });
const callLog = path.join(tmp, "aws-calls.log");
const stdinLog = path.join(tmp, "aws-stdin.log");
const modeFile = path.join(tmp, "aws-mode");
const fakeAws = path.join(tmp, "aws-bin");
const tokenFile = path.join(cacheDir, crypto.createHash("sha1").update("ops").digest("hex") + ".json");

fs.writeFileSync(
  fakeAws,
  `#!/bin/sh
echo "$@" >> "${callLog}"
if read -r _line; then echo "STDIN-DATA" >> "${stdinLog}"; else echo "STDIN-EOF" >> "${stdinLog}"; fi
printf 'Attempting to automatically open the SSO authorization page in your default browser.\\n'
printf 'If the browser does not open, open the following URL:\\n\\nhttps://device.sso.us-east-1.amazonaws.com/\\n\\nThen enter the code:\\n\\nWXYZ-ABCD\\n'
mode=$(cat "${modeFile}")
write_token() {
  printf '{"accessToken":"fresh-token","expiresAt":"%s","region":"us-east-1","startUrl":"https://example.awsapps.com/start","sessionName":"ops"}\\n' "$1" > "${tokenFile}"
}
nap() { sleep "$1" >/dev/null 2>&1; }
case "$mode" in
  ok)      nap 0.2; write_token "$(date -u -d '+8 hours' +%Y-%m-%dT%H:%M:%SZ)"; exit 0 ;;
  slow)    nap 5;   write_token "$(date -u -d '+8 hours' +%Y-%m-%dT%H:%M:%SZ)"; exit 0 ;;
  empty)   nap 0.2; exit 0 ;;
  expired) nap 0.2; write_token "$(date -u -d '-1 hours' +%Y-%m-%dT%H:%M:%SZ)"; exit 0 ;;
  *)       nap 0.2; echo "An error occurred (InvalidGrantException) at https://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD" >&2; exit 1 ;;
esac
`,
  { mode: 0o755 },
);

fs.writeFileSync(
  path.join(awsHome, "config"),
  `[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile corp-prd-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringReadOnly
region = us-east-1
`,
);

process.env.AWS_HOME = awsHome;
process.env.AWS_CONFIG_FILE = path.join(awsHome, "config");
process.env.AWS_SSO_CACHE_DIR = cacheDir;
process.env.AWS_BIN = fakeAws;

const aws = await import("../src/aws.js");

let n = 0;
let failed = 0;
const ok = (name: string, cond: boolean, detail = "") => {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
};
const lines = (f: string) => (fs.existsSync(f) ? fs.readFileSync(f, "utf8").trim().split("\n").filter(Boolean) : []);
const setMode = (m: string) => fs.writeFileSync(modeFile, m);
const clearToken = () => {
  try { fs.unlinkSync(tokenFile); } catch {}
};

const AWS_V2_OUTPUT = `Attempting to automatically open the SSO authorization page in your default browser.
If the browser does not open or you wish to use a different device to authorize this request, open the following URL:

https://device.sso.us-east-1.amazonaws.com/

Then enter the code:

WXYZ-ABCD
`;

{
  const dc = aws.parseDeviceCode(AWS_V2_OUTPUT);
  ok("P1a: the AWS CLI v2 device prompt yields the verification URL", dc?.verificationUrl === "https://device.sso.us-east-1.amazonaws.com/", dc?.verificationUrl);
  ok("P1b: the AWS CLI v2 device prompt yields the user code", dc?.userCode === "WXYZ-ABCD", dc?.userCode);
}
{
  const dc = aws.parseDeviceCode("open the following URL:\n\nhttps://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD\n");
  ok("P2: the ?user_code= form yields the code from the URL", dc?.userCode === "WXYZ-ABCD" && dc?.verificationUrl.endsWith("?user_code=WXYZ-ABCD"), JSON.stringify(dc));
}
{
  const dc = aws.parseDeviceCode("visit (https://device.sso.us-east-1.amazonaws.com/), code WXYZ-ABCD.");
  ok("P3: trailing punctuation is not part of the URL", dc?.verificationUrl === "https://device.sso.us-east-1.amazonaws.com/", dc?.verificationUrl);
}
{
  const noise = `Signing in to https://example.awsapps.com/start
open the following URL:

https://device.sso.us-east-1.amazonaws.com/

Then enter the code:

WXYZ-ABCD
`;
  const dc = aws.parseDeviceCode(noise);
  ok("P4: the device URL wins over the SSO start URL", dc?.verificationUrl === "https://device.sso.us-east-1.amazonaws.com/", dc?.verificationUrl);
}
ok("P5: output with no URL parses to null, never a bare code", aws.parseDeviceCode("Then enter the code:\n\nWXYZ-ABCD\n") === null);
ok("P6: a device URL with no code parses to null", aws.parseDeviceCode("open https://device.sso.us-east-1.amazonaws.com/\n") === null);
ok("P7: unrelated chatter parses to null", aws.parseDeviceCode("Successfully logged into Start URL: https://example.awsapps.com/start\n") === null);

{
  const red = aws.redactDeviceCode("go to https://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD and enter WXYZ-ABCD");
  ok("D1: redaction removes the device URL", !red.includes("device.sso"), red);
  ok("D2: redaction removes the user code", !red.includes("WXYZ-ABCD"), red);
}

const AWS_234_OUTPUT = fs.readFileSync(new URL("./fixtures/aws-2.34-device-output.txt", import.meta.url), "utf8");
const AWS_234_URL = "https://us-east-1.signin.aws/platform/authorize?request_uri=urn%3Aietf%3Aparams%3Aoauth%3Arequest_uri%3AFIXTUREfixture123&identitystore_id=d-0000000000";
{
  const dc = aws.parseDeviceCode(AWS_234_OUTPUT);
  ok("P8a: the aws-cli 2.34 output yields the signin.aws URL once", dc?.verificationUrl === AWS_234_URL, dc?.verificationUrl);
  ok("P8b: the aws-cli 2.34 output yields the standalone code", dc?.userCode === "WXYZ-QRST", dc?.userCode);
}
{
  const dc = aws.parseDeviceCode(`Signing in to https://example.awsapps.com/start\n${AWS_234_OUTPUT}`);
  ok("P9: the signin.aws URL wins over a start URL", dc?.verificationUrl === AWS_234_URL, dc?.verificationUrl);
}
{
  const dc = aws.parseDeviceCode("https://us-east-1.signin.aws/platform/authorize?request_uri=ABCD-EFGH\n\nWXYZ-QRST\n");
  ok("P10: a code-shaped string inside the URL is not taken for the code", dc?.userCode === "WXYZ-QRST", dc?.userCode);
}
ok("P11: a lookalike signin host with two URLs parses to null", aws.parseDeviceCode("https://a.signin.aws.evil.com/x\nhttps://b.evil-signin.aws/y\n\nWXYZ-QRST\n") === null);
{
  const red = aws.redactDeviceCode(AWS_234_OUTPUT);
  ok("D3: redaction removes the signin.aws URL and its one-time request_uri", !red.includes("signin.aws") && !red.includes("request_uri") && !red.includes("FIXTUREfixture123"), red);
  ok("D4: redaction removes the aws-cli 2.34 user code", !red.includes("WXYZ-QRST"), red);
}

const session = aws.resolveSsoSession("ops");
ok("S1: an [sso-session] block resolves", session?.name === "ops" && session?.startUrl === "https://example.awsapps.com/start", JSON.stringify(session));
for (const miss of ["ops ", "OPS", "corp-prd-ro", "../../etc/passwd", ""]) {
  ok(`S2: near-miss ${JSON.stringify(miss)} resolves to null, never a neighbour`, aws.resolveSsoSession(miss) === null);
}
ok("S3: the session list is what an error message can offer", aws.listSsoSessions().join(",") === "ops", aws.listSsoSessions().join(","));

{
  setMode("ok");
  clearToken();
  const seen: { verificationUrl: string; userCode: string }[] = [];
  const res = await aws.ssoLogin(session!, async (dc) => {
    seen.push(dc);
  });
  ok("FP1: the CLI-call counter is live", lines(callLog).length === 1, `calls=${lines(callLog).length}`);
  ok("L1: the CLI is invoked with the device-code, no-browser flags", lines(callLog)[0] === "sso login --sso-session ops --use-device-code --no-browser", lines(callLog)[0]);
  ok("L2: the child gets a closed stdin", lines(stdinLog)[0] === "STDIN-EOF", lines(stdinLog)[0]);
  ok("L3: the device code is delivered exactly once", seen.length === 1, `deliveries=${seen.length}`);
  ok("L4: the delivered URL and code are the ones the CLI printed", seen[0]?.verificationUrl === "https://device.sso.us-east-1.amazonaws.com/" && seen[0]?.userCode === "WXYZ-ABCD", JSON.stringify(seen[0]));
  ok("L5: exit 0 with a fresh token reports refreshed", res.refreshed && res.exitCode === 0, JSON.stringify(res));
  const cached = JSON.parse(fs.readFileSync(tokenFile, "utf8")) as { expiresAt: string };
  ok("L6: the reported expiry is the one now in the SSO cache", !!res.expiresAt && new Date(res.expiresAt).getTime() === new Date(cached.expiresAt).getTime(), `${res.expiresAt} vs ${cached.expiresAt}`);
  ok("L7: the client line names the session and the expiry", res.message === `AWS SSO 'ops' refreshed, expires ${res.expiresAt}`, res.message);
}

{
  setMode("ok");
  clearToken();
  const before = lines(callLog).length;
  const [a, b] = await Promise.all([aws.ssoLogin(session!, async () => {}), aws.ssoLogin(session!, async () => {})]);
  ok("L8: concurrent logins for one session spawn the CLI once, never two device codes", lines(callLog).length === before + 1, `calls ${before}->${lines(callLog).length}`);
  ok("L9: both concurrent callers get the same answer", a.refreshed && a.message === b.message, `${a.message} / ${b.message}`);
}

{
  setMode("fail");
  clearToken();
  const seen: unknown[] = [];
  const res = await aws.ssoLogin(session!, async (dc) => {
    seen.push(dc);
  });
  ok("N1: a non-zero exit reports NOT refreshed", res.refreshed === false && res.exitCode === 1, JSON.stringify(res));
  ok("N2: the client line says not refreshed", res.message.includes("not refreshed"), res.message);
  ok("N3: the client line carries the CLI's stderr tail", res.message.includes("InvalidGrantException"), res.message);
  ok("N4: the returned failure never carries the verification URL", !res.message.includes("device.sso"), res.message);
  ok("N5: the returned failure never carries the user code", !res.message.includes("WXYZ-ABCD"), res.message);
  ok("N6: the device code still reached the operator before the CLI gave up", seen.length === 1, `deliveries=${seen.length}`);
}

{
  setMode("empty");
  clearToken();
  const res = await aws.ssoLogin(session!, async () => {});
  ok("N7: exit 0 with no token in the cache is NOT reported as refreshed", res.refreshed === false && res.message.includes("no unexpired token"), res.message);
}

{
  setMode("expired");
  clearToken();
  const res = await aws.ssoLogin(session!, async () => {});
  ok("N8: exit 0 with an already-expired token is NOT reported as refreshed", res.refreshed === false, res.message);
  ok("N9: no expiry is reported when nothing usable landed", res.expiresAt === undefined, String(res.expiresAt));
}

{
  setMode("slow");
  clearToken();
  const started = Date.now();
  const res = await aws.ssoLogin(session!, async () => {
    throw new Error("the pane is gone");
  });
  const elapsed = Date.now() - started;
  ok("N10: a failed device-code delivery reports NOT refreshed", res.refreshed === false, JSON.stringify(res));
  ok("N11: it names the delivery failure rather than blaming the CLI", res.message.includes("could not be delivered") && res.message.includes("the pane is gone"), res.message);
  ok("N12: the child is killed instead of polling AWS for ten minutes", elapsed < 4000, `elapsed=${elapsed}ms`);
  ok("N13: nothing was written to the token cache", !fs.existsSync(tokenFile), tokenFile);
}

const EXPECTED = 47;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
fs.rmSync(tmp, { recursive: true, force: true });
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
