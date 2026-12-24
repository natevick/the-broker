package config

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func mapLookup(m map[string]string) Lookup {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func load(t *testing.T, env map[string]string) *Config {
	t.Helper()
	if _, ok := env["BROKER_SITE_CONFIG"]; !ok {
		env["BROKER_SITE_CONFIG"] = "/nonexistent/site.json"
	}
	cfg, err := Load(mapLookup(env), "/work/broker", "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestDefaults(t *testing.T) {
	c := load(t, map[string]string{})
	strings := map[string][2]string{
		"Socket":         {c.Socket, "/run/the-broker/exec.sock"},
		"ApproveSocket":  {c.ApproveSocket, "/run/the-broker/approve.sock"},
		"PinnedCwd":      {c.PinnedCwd, "/run/the-broker/empty-cwd"},
		"PolicyPath":     {c.PolicyPath, "/work/broker/policy.yaml"},
		"AuditPath":      {c.AuditPath, "/work/broker/run/audit.jsonl"},
		"QueuePath":      {c.QueuePath, "/work/broker/run/queue.jsonl"},
		"AsksPath":       {c.AsksPath, "/work/broker/run/asks.jsonl"},
		"GrantsPath":     {c.GrantsPath, "/work/broker/grants.json"},
		"AlertsPath":     {c.AlertsPath, "/work/broker/run/alerts.jsonl"},
		"EnvFile":        {c.EnvFile, "/work/broker/.env"},
		"SiteConfig":     {c.SiteConfig, "/nonexistent/site.json"},
		"SudoWrapper":    {c.SudoWrapper, "/usr/local/sbin/broker-sudo-exec"},
		"RunnerUser":     {c.RunnerUser, "agentrun"},
		"RunnerHome":     {c.RunnerHome, "/home/agentrun"},
		"RunnerPy":       {c.RunnerPy, "/usr/local/lib/the-broker/runner.py"},
		"UmaskWrapper":   {c.UmaskWrapper, "/usr/local/bin/broker-umask-exec"},
		"HostEtc":        {c.HostEtc, "/etc/the-broker"},
		"EnvBin":         {c.EnvBin, "/usr/bin/env"},
		"BasePath":       {c.Base.Path, "/usr/local/bin:/usr/bin:/bin"},
		"BaseHome":       {c.Base.Home, "/tmp"},
		"OpPath":         {c.OpPath, "op"},
		"ReadStatePath":  {c.ReadStatePath, "/work/broker/run/op-reads.json"},
		"AwsHome":        {c.AwsHome, "/home/me/.aws"},
		"AwsConfigFile":  {c.AwsConfigFile, "/home/me/.aws/config"},
		"AwsSSOCacheDir": {c.AwsSSOCacheDir, "/home/me/.aws/sso/cache"},
		"AwsBin":         {c.AwsBin, "aws"},
	}
	for name, pair := range strings {
		if pair[0] != pair[1] {
			t.Errorf("%s = %q, want %q", name, pair[0], pair[1])
		}
	}
	numbers := map[string][2]float64{
		"QueueTTLMs":          {c.QueueTTLMs, 86400000},
		"AskTTLMs":            {c.AskTTLMs, 86400000},
		"ApprovalTimeoutMs":   {c.ApprovalTimeoutMs, 180000},
		"HostOwnerUID":        {c.HostOwnerUID, 0},
		"OpTimeoutMs":         {c.OpTimeoutMs, 15000},
		"ReadHoldTTLMs":       {c.ReadHoldTTLMs, 300000},
		"SecretHoldTTLMs":     {c.SecretHoldTTLMs, 600000},
		"ReadBudget":          {c.ReadBudget, 60},
		"ReadBudgetWindowMs":  {c.ReadBudgetWindowMs, 600000},
		"DailyBudget":         {c.DailyBudget, 800},
		"RateLimitCooldownMs": {c.RateLimitCooldownMs, 900000},
		"AwsTimeoutMs":        {c.AwsTimeoutMs, 15000},
		"AwsLoginTimeout":     {c.AwsLoginTimeout, 660000},
		"DailyReads":          {c.DailyReads("work"), 800},
	}
	for name, pair := range numbers {
		if pair[0] != pair[1] {
			t.Errorf("%s = %v, want %v", name, pair[0], pair[1])
		}
	}
	if len(c.AskFilerUnits) != 1 || c.AskFilerUnits[0] != "/system.slice/agent-webhooks.service" {
		t.Errorf("AskFilerUnits = %v", c.AskFilerUnits)
	}
	if c.CallerUIDs != nil || c.WriteAllowRoots != "" || c.Site.Source != nil {
		t.Errorf("unset values should stay unset: %v %q %v", c.CallerUIDs, c.WriteAllowRoots, c.Site)
	}
}

func TestDerivedDefaultsFollowTheirParents(t *testing.T) {
	c := load(t, map[string]string{
		"BROKER_SOCKET": "/srv/b/exec.sock", "POLICY_PATH": "/etc/b/policy.yaml", "QUEUE_PATH": "/q/queue.jsonl",
		"AUDIT_PATH": "/a/audit.jsonl", "BROKER_RUNNER_USER": "runner", "AWS_HOME": "/aws",
	})
	want := map[string]string{
		c.ApproveSocket: "/srv/b/approve.sock", c.PinnedCwd: "/srv/b/empty-cwd", c.GrantsPath: "/etc/b/grants.json",
		c.AlertsPath: "/q/alerts.jsonl", c.ReadStatePath: "/a/op-reads.json", c.RunnerHome: "/home/runner",
		c.AwsConfigFile: "/aws/config", c.AwsSSOCacheDir: "/aws/sso/cache",
	}
	for got, expected := range want {
		if got != expected {
			t.Errorf("got %q, want %q", got, expected)
		}
	}
}

func TestEmptyStringMeansDefaultForOrVariablesButNotForNullishOnes(t *testing.T) {
	c := load(t, map[string]string{"BROKER_SOCKET": "", "POLICY_PATH": "", "AWS_TIMEOUT_MS": "", "BROKER_HOST_OWNER_UID": ""})
	if c.Socket != "/run/the-broker/exec.sock" || c.PolicyPath != "/work/broker/policy.yaml" {
		t.Errorf("empty path should fall back: %q %q", c.Socket, c.PolicyPath)
	}
	if c.AwsTimeoutMs != 0 || c.HostOwnerUID != 0 {
		t.Errorf("empty should read as Number(\"\") = 0: %v %v", c.AwsTimeoutMs, c.HostOwnerUID)
	}
}

func TestNumericRules(t *testing.T) {
	c := load(t, map[string]string{
		"QUEUE_TTL_MS": "-5", "ASK_TTL_MS": "1500", "APPROVAL_TIMEOUT_MS": "9000ms", "OP_TIMEOUT_MS": "x",
		"OP_READ_BUDGET": "0", "OP_READ_HOLD_TTL_MS": "1.5", "OP_SECRET_HOLD_TTL_MS": " 7 ", "OP_READ_DAILY_BUDGET": "5",
		"OP_ACCOUNT_WORK_DAILY_READS": "9", "AWS_TIMEOUT_MS": "oops", "BROKER_HOST_OWNER_UID": "501",
	})
	if c.QueueTTLMs != 86400000 || c.AskTTLMs != 1500 {
		t.Errorf("Number(x) > 0 rule: %v %v", c.QueueTTLMs, c.AskTTLMs)
	}
	if c.ApprovalTimeoutMs != 9000 || !math.IsNaN(c.OpTimeoutMs) {
		t.Errorf("parseInt rule: %v %v", c.ApprovalTimeoutMs, c.OpTimeoutMs)
	}
	if c.ReadBudget != 0 || c.ReadHoldTTLMs != 300000 || c.SecretHoldTTLMs != 7 {
		t.Errorf("integer rule: %v %v %v", c.ReadBudget, c.ReadHoldTTLMs, c.SecretHoldTTLMs)
	}
	if c.DailyReads("work") != 9 || c.DailyReads("other") != 5 {
		t.Errorf("per-account daily reads: %v %v", c.DailyReads("work"), c.DailyReads("other"))
	}
	if !math.IsNaN(c.AwsTimeoutMs) || c.HostOwnerUID != 501 {
		t.Errorf("Number(x ?? d) rule: %v %v", c.AwsTimeoutMs, c.HostOwnerUID)
	}
}

func TestAskFilerUnits(t *testing.T) {
	if got := AskFilerUnits(" a , ,b ", true); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("got %v", got)
	}
	if got := AskFilerUnits("", true); len(got) != 0 {
		t.Errorf("set but empty is an empty list, got %v", got)
	}
}

func TestRawValuesKeptForLaterTasks(t *testing.T) {
	c := load(t, map[string]string{"BROKER_CALLER_UIDS": "", "WRITE_ALLOW_ROOTS": "/a:/b", "OP_PROFILE_X_ENV": "e"})
	if c.CallerUIDs == nil || *c.CallerUIDs != "" || c.WriteAllowRoots != "/a:/b" {
		t.Errorf("raw values lost: %v %q", c.CallerUIDs, c.WriteAllowRoots)
	}
	if v, ok := c.Lookup("OP_PROFILE_X_ENV"); !ok || v != "e" {
		t.Errorf("lookup lost: %q %v", v, ok)
	}
}

func TestWriteRootsAreParsedFromTheRawValue(t *testing.T) {
	c := load(t, map[string]string{"WRITE_ALLOW_ROOTS": " : rel :/a/b/../c:/d"})
	if len(c.WriteRoots) != 2 || c.WriteRoots[0] != "/a/c" || c.WriteRoots[1] != "/d" || c.WriteAllowRoots != " : rel :/a/b/../c:/d" {
		t.Errorf("got %q and raw %q", c.WriteRoots, c.WriteAllowRoots)
	}
	if got := load(t, map[string]string{}).WriteRoots; len(got) != 0 {
		t.Errorf("unset means no roots, got %q", got)
	}
}

func TestSiteLoadFailureStopsStartup(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "site.json")
	if err := os.WriteFile(bad, []byte(`{"workProfile":"W","flyApps":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(mapLookup(map[string]string{"BROKER_SITE_CONFIG": bad}), "/", "/")
	want := bad + ": workProfile must be a lowercase name"
	if err == nil || err.Error() != want {
		t.Errorf("got %v, want %q", err, want)
	}
}

func TestDirname(t *testing.T) {
	cases := map[string]string{
		"": ".", "a": ".", "/": "/", "/a": "/", "/a/b": "/a", "/a/b/": "/a", "a/b": "a", "/a//b": "/a/", "//a": "//", "/a/b/c.sock": "/a/b",
	}
	for in, want := range cases {
		if got := Dirname(in); got != want {
			t.Errorf("Dirname(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEnvFileRealEnvironmentWinsAndSummaryCountsOnlySetVariables(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "x.env")
	if err := os.WriteFile(file, []byte("A=file\nB=file\nA=again\nconstructor=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"BROKER_ENV_FILE": file, "A": "real"}
	var log bytes.Buffer
	LoadEnvFile(mapLookup(env), func(k, v string) error { env[k] = v; return nil }, dir, &log)
	if env["A"] != "real" || env["B"] != "file" || len(env) != 3 {
		t.Errorf("env = %v", env)
	}
	if want := "[env] loaded 1 vars from " + file + "\n"; log.String() != want {
		t.Errorf("log = %q, want %q", log.String(), want)
	}
}

func TestEnvFileMissingIsSilentAndDefaultsToCwdDotEnv(t *testing.T) {
	dir := t.TempDir()
	var log bytes.Buffer
	LoadEnvFile(mapLookup(map[string]string{}), func(k, v string) error { return nil }, dir, &log)
	if log.Len() != 0 {
		t.Errorf("missing file should be silent, got %q", log.String())
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	LoadEnvFile(mapLookup(map[string]string{}), func(k, v string) error { return nil }, dir, &log)
	if want := "[env] loaded 1 vars from " + filepath.Join(dir, ".env") + "\n"; log.String() != want {
		t.Errorf("log = %q, want %q", log.String(), want)
	}
}

func TestSiteSummary(t *testing.T) {
	if got := SiteSummary(Site{}, "/x/site.json"); got != "site: no /x/site.json; no work profile or Fly app is trusted for auto-reads" {
		t.Errorf("got %q", got)
	}
	profile, file := "w", "/x/site.json"
	if got := SiteSummary(Site{WorkProfile: &profile, FlyApps: []string{}, Source: &file}, file); got != "site: /x/site.json (work profile w, Fly apps none)" {
		t.Errorf("got %q", got)
	}
}

func TestGcpDefaultsAndOverrides(t *testing.T) {
	c := load(t, map[string]string{})
	if c.GcpBin != "gcloud" || c.GcpConfigDir != "/home/me/.config/gcloud" || c.GcpIAMURL != "" || c.GcpTokenBase != "" ||
		c.GcpTimeoutMs != 15000 || c.GcpLoginTimeout != 660000 || c.GcpExecTimeout != 3600000 {
		t.Errorf("%+v", c)
	}
	c = load(t, map[string]string{"GCP_BIN": "/opt/gcloud", "GCP_CONFIG_DIR": "/c", "GCP_IAM_CREDENTIALS_URL": "http://127.0.0.1:1", "GCP_TOKEN_DIR": "/t",
		"GCP_TIMEOUT_MS": "100", "GCP_LOGIN_TIMEOUT_MS": "200", "GCP_EXEC_TIMEOUT_MS": "300"})
	if c.GcpBin != "/opt/gcloud" || c.GcpConfigDir != "/c" || c.GcpIAMURL != "http://127.0.0.1:1" || c.GcpTokenBase != "/t" ||
		c.GcpTimeoutMs != 100 || c.GcpLoginTimeout != 200 || c.GcpExecTimeout != 300 {
		t.Errorf("%+v", c)
	}
	c = load(t, map[string]string{"GCP_TIMEOUT_MS": "0", "GCP_LOGIN_TIMEOUT_MS": "-5", "GCP_EXEC_TIMEOUT_MS": "abc"})
	if c.GcpTimeoutMs != 15000 || c.GcpLoginTimeout != 660000 || c.GcpExecTimeout != 3600000 {
		t.Errorf("a zero, negative or non-numeric limit falls back: %+v", c)
	}
}

func TestTheSiteConfigDefaultsToTheWorkingFolder(t *testing.T) {
	cwd := t.TempDir()
	c, err := Load(mapLookup(map[string]string{}), cwd, "/home/me")
	if err != nil || c.SiteConfig != cwd+"/config/site.json" {
		t.Errorf("SiteConfig = %q %v", c.SiteConfig, err)
	}
}
