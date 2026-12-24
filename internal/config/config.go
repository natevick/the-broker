package config

import (
	"math"
	"strings"

	"broker/internal/jscompat"
	"broker/internal/writeguard"
)

const (
	dayMs                 = 24 * 60 * 60 * 1000
	DefaultAskFilerUnits  = "/system.slice/agent-webhooks.service"
	defaultSocket         = "/run/the-broker/exec.sock"
	defaultBasePath       = "/usr/local/bin:/usr/bin:/bin"
	defaultBaseHome       = "/tmp"
	defaultSudoWrapper    = "/usr/local/sbin/broker-sudo-exec"
	defaultRunnerUser     = "agentrun"
	defaultRunnerPy       = "/usr/local/lib/the-broker/runner.py"
	defaultUmaskWrapper   = "/usr/local/bin/broker-umask-exec"
	defaultHostEtc        = "/etc/the-broker"
	defaultEnvBin         = "/usr/bin/env"
	defaultApprovalWaitMs = "180000"
)

type Lookup func(key string) (string, bool)

type BaseEnv struct {
	Path string
	Home string
}

type Config struct {
	Cwd  string
	Home string

	EnvFile       string
	Socket        string
	ApproveSocket string
	SocketDir     string
	PinnedCwd     string
	PolicyPath    string
	AuditPath     string
	QueuePath     string
	AsksPath      string
	GrantsPath    string
	AlertsPath    string
	SiteConfig    string

	QueueTTLMs        float64
	AskTTLMs          float64
	ApprovalTimeoutMs float64
	AskFilerUnits     []string

	WriteAllowRoots string
	WriteRoots      []string
	CallerUIDs      *string

	SudoWrapper  string
	RunnerUser   string
	RunnerHome   string
	RunnerPy     string
	HostOwnerUID float64
	UmaskWrapper string
	HostEtc      string
	EnvBin       string
	Base         BaseEnv

	OpPath              string
	OpTimeoutMs         float64
	ReadHoldTTLMs       float64
	SecretHoldTTLMs     float64
	ReadBudget          float64
	ReadBudgetWindowMs  float64
	DailyBudget         float64
	RateLimitCooldownMs float64
	ReadStatePath       string

	AwsHome         string
	AwsConfigFile   string
	AwsSSOCacheDir  string
	AwsBin          string
	AwsPortalURL    string
	AwsTimeoutMs    float64
	AwsLoginTimeout float64

	GcpBin          string
	GcpConfigDir    string
	GcpIAMURL       string
	GcpTokenBase    string
	GcpTimeoutMs    float64
	GcpLoginTimeout float64
	GcpExecTimeout  float64

	Site   Site
	lookup Lookup
}

func orDefault(lookup Lookup, key, fallback string) string {
	if v, ok := lookup(key); ok && v != "" {
		return v
	}
	return fallback
}

func positiveOrDefault(lookup Lookup, key string, fallback float64) float64 {
	if v, ok := lookup(key); ok {
		if n := jscompat.ToNumber(v); n > 0 {
			return n
		}
	}
	return fallback
}

func numberOrDefault(lookup Lookup, key string, fallback float64) float64 {
	if v, ok := lookup(key); ok {
		return jscompat.ToNumber(v)
	}
	return fallback
}

func parseIntOrDefault(lookup Lookup, key, fallback string) float64 {
	return jscompat.ParseInt10(orDefault(lookup, key, fallback))
}

func intEnv(lookup Lookup, key string, fallback float64) float64 {
	v, ok := lookup(key)
	if !ok || v == "" {
		return fallback
	}
	n := jscompat.ToNumber(v)
	if n >= 0 && n == math.Trunc(n) && !math.IsInf(n, 0) {
		return n
	}
	return fallback
}

func IntEnv(lookup Lookup, key string, fallback float64) float64 {
	return intEnv(lookup, key, fallback)
}

func AskFilerUnits(raw string, set bool) []string {
	if !set {
		raw = DefaultAskFilerUnits
	}
	out := []string{}
	for _, u := range strings.Split(raw, ",") {
		if u = jscompat.Trim(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}

func Load(lookup Lookup, cwd, home string) (*Config, error) {
	c := &Config{Cwd: cwd, Home: home, lookup: lookup}
	c.EnvFile = EnvFilePath(lookup, cwd)
	c.Socket = orDefault(lookup, "BROKER_SOCKET", defaultSocket)
	c.SocketDir = Dirname(c.Socket)
	c.PinnedCwd = joinPath(c.SocketDir, "empty-cwd")
	c.ApproveSocket = orDefault(lookup, "APPROVE_SOCKET", joinPath(c.SocketDir, "approve.sock"))
	c.PolicyPath = orDefault(lookup, "POLICY_PATH", joinPath(cwd, "policy.yaml"))
	c.AuditPath = orDefault(lookup, "AUDIT_PATH", joinPath(cwd, "run", "audit.jsonl"))
	c.QueuePath = orDefault(lookup, "QUEUE_PATH", joinPath(cwd, "run", "queue.jsonl"))
	c.AsksPath = orDefault(lookup, "ASKS_PATH", joinPath(cwd, "run", "asks.jsonl"))
	c.GrantsPath = orDefault(lookup, "GRANTS_PATH", joinPath(Dirname(c.PolicyPath), "grants.json"))
	c.AlertsPath = orDefault(lookup, "ALERTS_PATH", joinPath(Dirname(c.QueuePath), "alerts.jsonl"))
	c.SiteConfig = orDefault(lookup, "BROKER_SITE_CONFIG", joinPath(cwd, "config", "site.json"))

	c.QueueTTLMs = positiveOrDefault(lookup, "QUEUE_TTL_MS", dayMs)
	c.AskTTLMs = positiveOrDefault(lookup, "ASK_TTL_MS", dayMs)
	c.ApprovalTimeoutMs = parseIntOrDefault(lookup, "APPROVAL_TIMEOUT_MS", defaultApprovalWaitMs)
	unitsRaw, unitsSet := lookup("ASK_FILER_UNITS")
	c.AskFilerUnits = AskFilerUnits(unitsRaw, unitsSet)

	c.WriteAllowRoots, _ = lookup("WRITE_ALLOW_ROOTS")
	c.WriteRoots = writeguard.ParseAllowRoots(c.WriteAllowRoots)
	if v, ok := lookup("BROKER_CALLER_UIDS"); ok {
		c.CallerUIDs = &v
	}

	c.SudoWrapper = orDefault(lookup, "BROKER_SUDO_WRAPPER", defaultSudoWrapper)
	c.RunnerUser = orDefault(lookup, "BROKER_RUNNER_USER", defaultRunnerUser)
	c.RunnerHome = orDefault(lookup, "BROKER_RUNNER_HOME", "/home/"+c.RunnerUser)
	c.RunnerPy = orDefault(lookup, "BROKER_RUNNER_PY", defaultRunnerPy)
	c.HostOwnerUID = numberOrDefault(lookup, "BROKER_HOST_OWNER_UID", 0)
	c.UmaskWrapper = orDefault(lookup, "BROKER_UMASK_WRAPPER", defaultUmaskWrapper)
	c.HostEtc = orDefault(lookup, "BROKER_HOST_ETC", defaultHostEtc)
	c.EnvBin = orDefault(lookup, "BROKER_ENV_BIN", defaultEnvBin)
	c.Base = BaseEnv{
		Path: orDefault(lookup, "PATH", defaultBasePath),
		Home: orDefault(lookup, "HOME", defaultBaseHome),
	}

	c.OpPath = orDefault(lookup, "OP_PATH", "op")
	c.OpTimeoutMs = parseIntOrDefault(lookup, "OP_TIMEOUT_MS", "15000")
	c.ReadHoldTTLMs = intEnv(lookup, "OP_READ_HOLD_TTL_MS", 300000)
	c.SecretHoldTTLMs = intEnv(lookup, "OP_SECRET_HOLD_TTL_MS", 600000)
	c.ReadBudget = intEnv(lookup, "OP_READ_BUDGET", 60)
	c.ReadBudgetWindowMs = intEnv(lookup, "OP_READ_BUDGET_WINDOW_MS", 600000)
	c.DailyBudget = intEnv(lookup, "OP_READ_DAILY_BUDGET", 800)
	c.RateLimitCooldownMs = intEnv(lookup, "OP_RATE_LIMIT_COOLDOWN_MS", 900000)
	c.ReadStatePath = orDefault(lookup, "OP_READ_STATE_PATH", joinPath(Dirname(c.AuditPath), "op-reads.json"))

	c.AwsHome = orDefault(lookup, "AWS_HOME", joinPath(home, ".aws"))
	c.AwsConfigFile = orDefault(lookup, "AWS_CONFIG_FILE", joinPath(c.AwsHome, "config"))
	c.AwsSSOCacheDir = orDefault(lookup, "AWS_SSO_CACHE_DIR", joinPath(c.AwsHome, "sso", "cache"))
	c.AwsBin = orDefault(lookup, "AWS_BIN", "aws")
	c.AwsPortalURL = orDefault(lookup, "AWS_SSO_PORTAL_URL", "")
	c.AwsTimeoutMs = numberOrDefault(lookup, "AWS_TIMEOUT_MS", 15000)
	c.AwsLoginTimeout = numberOrDefault(lookup, "AWS_LOGIN_TIMEOUT_MS", 660000)

	c.GcpBin = orDefault(lookup, "GCP_BIN", "gcloud")
	c.GcpConfigDir = orDefault(lookup, "GCP_CONFIG_DIR", joinPath(home, ".config", "gcloud"))
	c.GcpIAMURL = orDefault(lookup, "GCP_IAM_CREDENTIALS_URL", "")
	c.GcpTokenBase = orDefault(lookup, "GCP_TOKEN_DIR", "")
	c.GcpTimeoutMs = positiveOrDefault(lookup, "GCP_TIMEOUT_MS", 15000)
	c.GcpLoginTimeout = positiveOrDefault(lookup, "GCP_LOGIN_TIMEOUT_MS", 660000)
	c.GcpExecTimeout = positiveOrDefault(lookup, "GCP_EXEC_TIMEOUT_MS", 3600000)

	site, err := LoadSite(c.SiteConfig)
	if err != nil {
		return nil, err
	}
	c.Site = site
	return c, nil
}

func (c *Config) DailyReads(account string) float64 {
	return intEnv(c.lookup, "OP_ACCOUNT_"+jscompat.ToUpper(account)+"_DAILY_READS", c.DailyBudget)
}

func (c *Config) Lookup(key string) (string, bool) { return c.lookup(key) }
