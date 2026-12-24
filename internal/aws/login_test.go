package aws

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"broker/internal/jscompat"
)

const loginScript = `#!/bin/sh
echo "$@" >> "@CALLS@"
if read -r _line; then echo "STDIN-DATA" >> "@STDIN@"; else echo "STDIN-EOF" >> "@STDIN@"; fi
printf 'Attempting to automatically open the SSO authorization page in your default browser.\n'
printf 'If the browser does not open, open the following URL:\n\nhttps://device.sso.us-east-1.amazonaws.com/\n\nThen enter the code:\n\nWXYZ-ABCD\n'
mode=$(cat "@MODE@")
write_token() {
  printf '{"accessToken":"fresh-token","expiresAt":"%s","region":"us-east-1","startUrl":"https://example.awsapps.com/start","sessionName":"ops"}\n' "$1" > "@TOKEN@"
}
nap() { sleep "$1" >/dev/null 2>&1; }
utc_in() { perl -MPOSIX -e 'print strftime("%Y-%m-%dT%H:%M:%SZ", gmtime(time + $ARGV[0]))' "$1"; }
case "$mode" in
  ok)      nap 0.2; write_token "$(utc_in 28800)"; exit 0 ;;
  slow)    nap 5;   write_token "$(utc_in 28800)"; exit 0 ;;
  empty)   nap 0.2; exit 0 ;;
  expired) nap 0.2; write_token "$(utc_in -3600)"; exit 0 ;;
  *)       nap 0.2; echo "An error occurred (InvalidGrantException) at https://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD" >&2; exit 1 ;;
esac
`

const loginConfig = `[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile corp-prd-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringReadOnly
region = us-east-1
`

const awsV2Output = `Attempting to automatically open the SSO authorization page in your default browser.
If the browser does not open or you wish to use a different device to authorize this request, open the following URL:

https://device.sso.us-east-1.amazonaws.com/

Then enter the code:

WXYZ-ABCD
`

const aws234URL = "https://us-east-1.signin.aws/platform/authorize?request_uri=urn%3Aietf%3Aparams%3Aoauth%3Arequest_uri%3AFIXTUREfixture123&identitystore_id=d-0000000000"

func fixtureOutput(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../test/fixtures/aws-2.34-device-output.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func lineCount(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			n++
		}
	}
	return n
}

func firstLine(path string) string {
	data, _ := os.ReadFile(path)
	line, _, _ := strings.Cut(string(data), "\n")
	return line
}

type loginRig struct {
	*rig
	stdinLog string
	modeFile string
	session  *SSOSession
}

func newLoginRig(t *testing.T) *loginRig {
	t.Helper()
	r := newRig(t, "", nil)
	l := &loginRig{rig: r, stdinLog: r.root + "/aws-stdin.log", modeFile: r.root + "/aws-mode"}
	script := strings.NewReplacer("@STDIN@", l.stdinLog, "@MODE@", l.modeFile, "@TOKEN@", r.tokenPath("ops")).Replace(loginScript)
	r.writeBin(script)
	r.writeConfig(loginConfig)
	l.session = r.m.ResolveSSOSession("ops")
	return l
}

func (l *loginRig) mode(m string) {
	l.t.Helper()
	if err := os.WriteFile(l.modeFile, []byte(m), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

func (l *loginRig) clearToken() { _ = os.Remove(l.tokenPath("ops")) }

type delivered struct {
	mu   sync.Mutex
	list []DeviceCode
}

func (d *delivered) add(dc DeviceCode) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.list = append(d.list, dc)
	return nil
}

func (d *delivered) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.list)
}

func TestParseDeviceCodeAndRedaction(t *testing.T) {
	c := &checks{t: t}
	url := func(dc *DeviceCode) string {
		if dc == nil {
			return "<nil>"
		}
		return dc.VerificationURL
	}
	code := func(dc *DeviceCode) string {
		if dc == nil {
			return "<nil>"
		}
		return dc.UserCode
	}
	{
		dc := ParseDeviceCode(awsV2Output)
		c.ok("P1a: the AWS CLI v2 device prompt yields the verification URL", url(dc) == "https://device.sso.us-east-1.amazonaws.com/", url(dc))
		c.ok("P1b: the AWS CLI v2 device prompt yields the user code", code(dc) == "WXYZ-ABCD", code(dc))
	}
	{
		dc := ParseDeviceCode("open the following URL:\n\nhttps://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD\n")
		c.ok("P2: the ?user_code= form yields the code from the URL", code(dc) == "WXYZ-ABCD" && strings.HasSuffix(url(dc), "?user_code=WXYZ-ABCD"), dc)
	}
	{
		dc := ParseDeviceCode("visit (https://device.sso.us-east-1.amazonaws.com/), code WXYZ-ABCD.")
		c.ok("P3: trailing punctuation is not part of the URL", url(dc) == "https://device.sso.us-east-1.amazonaws.com/", url(dc))
	}
	{
		noise := "Signing in to https://example.awsapps.com/start\nopen the following URL:\n\nhttps://device.sso.us-east-1.amazonaws.com/\n\nThen enter the code:\n\nWXYZ-ABCD\n"
		dc := ParseDeviceCode(noise)
		c.ok("P4: the device URL wins over the SSO start URL", url(dc) == "https://device.sso.us-east-1.amazonaws.com/", url(dc))
	}
	c.ok("P5: output with no URL parses to null, never a bare code", ParseDeviceCode("Then enter the code:\n\nWXYZ-ABCD\n") == nil)
	c.ok("P6: a device URL with no code parses to null", ParseDeviceCode("open https://device.sso.us-east-1.amazonaws.com/\n") == nil)
	c.ok("P7: unrelated chatter parses to null", ParseDeviceCode("Successfully logged into Start URL: https://example.awsapps.com/start\n") == nil)
	{
		red := RedactDeviceCode("go to https://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD and enter WXYZ-ABCD")
		c.ok("D1: redaction removes the device URL", !strings.Contains(red, "device.sso"), red)
		c.ok("D2: redaction removes the user code", !strings.Contains(red, "WXYZ-ABCD"), red)
	}

	output := fixtureOutput(t)
	{
		dc := ParseDeviceCode(output)
		c.ok("P8a: the aws-cli 2.34 output yields the signin.aws URL once", url(dc) == aws234URL, url(dc))
		c.ok("P8b: the aws-cli 2.34 output yields the standalone code", code(dc) == "WXYZ-QRST", code(dc))
	}
	{
		dc := ParseDeviceCode("Signing in to https://example.awsapps.com/start\n" + output)
		c.ok("P9: the signin.aws URL wins over a start URL", url(dc) == aws234URL, url(dc))
	}
	{
		dc := ParseDeviceCode("https://us-east-1.signin.aws/platform/authorize?request_uri=ABCD-EFGH\n\nWXYZ-QRST\n")
		c.ok("P10: a code-shaped string inside the URL is not taken for the code", code(dc) == "WXYZ-QRST", code(dc))
	}
	c.ok("P11: a lookalike signin host with two URLs parses to null", ParseDeviceCode("https://a.signin.aws.evil.com/x\nhttps://b.evil-signin.aws/y\n\nWXYZ-QRST\n") == nil)
	{
		red := RedactDeviceCode(output)
		c.ok("D3: redaction removes the signin.aws URL and its one-time request_uri", !strings.Contains(red, "signin.aws") && !strings.Contains(red, "request_uri") && !strings.Contains(red, "FIXTUREfixture123"), red)
		c.ok("D4: redaction removes the aws-cli 2.34 user code", !strings.Contains(red, "WXYZ-QRST"), red)
	}
	c.done(17)
}

func TestSessions(t *testing.T) {
	l := newLoginRig(t)
	c := &checks{t: t}
	session := l.m.ResolveSSOSession("ops")
	c.ok("S1: an [sso-session] block resolves", session != nil && session.Name == "ops" && session.StartURL != nil && *session.StartURL == "https://example.awsapps.com/start", session)
	for _, miss := range []string{"ops ", "OPS", "corp-prd-ro", "../../etc/passwd", ""} {
		c.ok("S2: near-miss "+jscompat.JSONStringify(miss)+" resolves to null, never a neighbour", l.m.ResolveSSOSession(miss) == nil)
	}
	c.ok("S3: the session list is what an error message can offer", strings.Join(l.m.ListSSOSessions(), ",") == "ops", l.m.ListSSOSessions())
	c.done(7)
}

func TestLogin(t *testing.T) {
	l := newLoginRig(t)
	c := &checks{t: t}

	{
		l.mode("ok")
		l.clearToken()
		var seen delivered
		res := l.m.SSOLogin(l.session, seen.add)
		calls := l.callLines()
		c.ok("FP1: the CLI-call counter is live", len(calls) == 1, len(calls))
		c.ok("L1: the CLI is invoked with the device-code, no-browser flags", len(calls) > 0 && calls[0] == "sso login --sso-session ops --use-device-code --no-browser", calls)
		c.ok("L2: the child gets a closed stdin", firstLine(l.stdinLog) == "STDIN-EOF", firstLine(l.stdinLog))
		c.ok("L3: the device code is delivered exactly once", seen.count() == 1, seen.count())
		c.ok("L4: the delivered URL and code are the ones the CLI printed", seen.count() == 1 && seen.list[0].VerificationURL == "https://device.sso.us-east-1.amazonaws.com/" && seen.list[0].UserCode == "WXYZ-ABCD", seen.list)
		c.ok("L5: exit 0 with a fresh token reports refreshed", res.Refreshed && res.ExitCode == 0, res)
		cached, ok := parseTokenFile(l.tokenPath("ops"))
		cachedAt := jscompat.ParseDate(stringOf(field(cached, "expiresAt")))
		var reported float64
		if res.ExpiresAt != nil {
			reported = jscompat.ParseDate(*res.ExpiresAt)
		}
		c.ok("L6: the reported expiry is the one now in the SSO cache", ok && res.ExpiresAt != nil && reported == cachedAt, res.ExpiresAt, cachedAt)
		c.ok("L7: the client line names the session and the expiry", res.ExpiresAt != nil && res.Message == "AWS SSO 'ops' refreshed, expires "+*res.ExpiresAt, res.Message)
	}

	{
		l.mode("ok")
		l.clearToken()
		before := len(l.callLines())
		var a, b LoginResult
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); a = l.m.SSOLogin(l.session, func(DeviceCode) error { return nil }) }()
		go func() { defer wg.Done(); b = l.m.SSOLogin(l.session, func(DeviceCode) error { return nil }) }()
		wg.Wait()
		c.ok("L8: concurrent logins for one session spawn the CLI once, never two device codes", len(l.callLines()) == before+1, before, len(l.callLines()))
		c.ok("L9: both concurrent callers get the same answer", a.Refreshed && a.Message == b.Message, a.Message, b.Message)
	}

	{
		l.mode("fail")
		l.clearToken()
		var seen delivered
		res := l.m.SSOLogin(l.session, seen.add)
		c.ok("N1: a non-zero exit reports NOT refreshed", !res.Refreshed && res.ExitCode == 1, res)
		c.ok("N2: the client line says not refreshed", strings.Contains(res.Message, "not refreshed"), res.Message)
		c.ok("N3: the client line carries the CLI's stderr tail", strings.Contains(res.Message, "InvalidGrantException"), res.Message)
		c.ok("N4: the returned failure never carries the verification URL", !strings.Contains(res.Message, "device.sso"), res.Message)
		c.ok("N5: the returned failure never carries the user code", !strings.Contains(res.Message, "WXYZ-ABCD"), res.Message)
		c.ok("N6: the device code still reached the operator before the CLI gave up", seen.count() == 1, seen.count())
	}

	{
		l.mode("empty")
		l.clearToken()
		res := l.m.SSOLogin(l.session, func(DeviceCode) error { return nil })
		c.ok("N7: exit 0 with no token in the cache is NOT reported as refreshed", !res.Refreshed && strings.Contains(res.Message, "no unexpired token"), res.Message)
	}

	{
		l.mode("expired")
		l.clearToken()
		res := l.m.SSOLogin(l.session, func(DeviceCode) error { return nil })
		c.ok("N8: exit 0 with an already-expired token is NOT reported as refreshed", !res.Refreshed, res.Message)
		c.ok("N9: no expiry is reported when nothing usable landed", res.ExpiresAt == nil, res.ExpiresAt)
	}

	{
		l.mode("slow")
		l.clearToken()
		started := time.Now()
		res := l.m.SSOLogin(l.session, func(DeviceCode) error { return errors.New("the pane is gone") })
		elapsed := time.Since(started)
		c.ok("N10: a failed device-code delivery reports NOT refreshed", !res.Refreshed, res)
		c.ok("N11: it names the delivery failure rather than blaming the CLI", strings.Contains(res.Message, "could not be delivered") && strings.Contains(res.Message, "the pane is gone"), res.Message)
		c.ok("N12: the child is killed instead of polling AWS for ten minutes", elapsed < 4*time.Second, elapsed)
		_, statErr := os.Stat(l.tokenPath("ops"))
		c.ok("N13: nothing was written to the token cache", os.IsNotExist(statErr), statErr)
	}

	c.done(23)
}
