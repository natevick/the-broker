package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

type Config struct {
	Name             string
	Owner            string
	Hostname         string
	StateDir         string
	ApproveSocket    string
	RefuseNodes      []string
	VAPIDSubject     string
	Mux              string
	AttachRemoteBin  string
	HerdrBin         string
	RexBin           string
	HerdrBinIgnored  string
	HerdrMachines    []string
	ApprovalMachines []string
	AttachSSH        map[string]string
	SessionAgents    []string
	Ask              AskConfig
	TypeSafeKey      string
	ChatSSH          string
	ChatClaude       string
	APNs             APNsConfig
}

func loadConfig(getenv func(string) string, home string) (Config, error) {
	c := Config{
		Owner:         strings.TrimSpace(getenv("BROKER_WEB_OWNER")),
		Hostname:      strings.TrimSpace(getenv("BROKER_WEB_HOSTNAME")),
		StateDir:      strings.TrimSpace(getenv("BROKER_WEB_STATE")),
		ApproveSocket: strings.TrimSpace(getenv("BROKER_APPROVE_SOCKET")),
		VAPIDSubject:  strings.TrimSpace(getenv("BROKER_WEB_VAPID_SUBJECT")),
		TypeSafeKey:   strings.TrimSpace(getenv("BROKER_WEB_TYPESAFE_API_KEY")),
	}
	exe, _ := os.Executable()
	c.Name = loadBrandName(siteConfigPaths(getenv, exe, home))
	if c.Hostname == "" {
		c.Hostname = "broker"
	}
	if c.StateDir == "" {
		if home == "" {
			return c, errors.New("BROKER_WEB_STATE is unset and there is no home directory")
		}
		c.StateDir = filepath.Join(home, ".local", "state", "broker-web")
	}
	if c.ApproveSocket == "" {
		c.ApproveSocket = "/run/the-broker/approve.sock"
	}
	c.Mux = strings.TrimSpace(getenv("BROKER_WEB_MUX"))
	if c.Mux == "" {
		c.Mux = muxHerdr
	}
	if !slices.Contains(muxNames, c.Mux) {
		return c, fmt.Errorf("BROKER_WEB_MUX must be %s, got %q", strings.Join(muxNames, " or "), c.Mux)
	}
	c.AttachRemoteBin = strings.TrimSpace(getenv("BROKER_WEB_ATTACH_REMOTE_BIN"))
	if c.AttachRemoteBin != "" && !validRemoteBin(c.AttachRemoteBin) {
		return c, errors.New("BROKER_WEB_ATTACH_REMOTE_BIN must be 1-128 characters of letters, digits, . _ - and /, and cannot start with -")
	}
	c.HerdrBin = strings.TrimSpace(getenv("BROKER_WEB_HERDR_BIN"))
	if c.Mux == muxRex {
		c.HerdrBinIgnored = c.HerdrBin
		c.RexBin = cmp.Or(strings.TrimSpace(getenv("BROKER_WEB_REX_BIN")), defaultRexBin)
		if !filepath.IsAbs(c.RexBin) {
			return c, errors.New("BROKER_WEB_REX_BIN must be an absolute path")
		}
		c.HerdrBin = c.RexBin
		c.AttachRemoteBin = cmp.Or(c.AttachRemoteBin, rexAdapter)
	} else {
		if c.HerdrBin != "" && !filepath.IsAbs(c.HerdrBin) {
			return c, errors.New("BROKER_WEB_HERDR_BIN must be an absolute path")
		}
		if c.HerdrBin == "" {
			c.HerdrBin = defaultHerdrBin(home)
		}
		c.AttachRemoteBin = cmp.Or(c.AttachRemoteBin, muxHerdr)
	}
	for _, label := range strings.Split(getenv("BROKER_WEB_HERDR_MACHINES"), ",") {
		if label = strings.TrimSpace(label); label == "" {
			continue
		}
		if label == localMachine {
			return c, fmt.Errorf("BROKER_WEB_HERDR_MACHINES cannot use %q, which always means this box", localMachine)
		}
		if !validHerdrID(label) {
			return c, fmt.Errorf("BROKER_WEB_HERDR_MACHINES holds an invalid machine label %q", label)
		}
		if !slices.Contains(c.HerdrMachines, label) {
			c.HerdrMachines = append(c.HerdrMachines, label)
		}
	}
	// Only machines named here may show approval cards above their panes. Unset
	// means none: adding a herdr machine (say, your own laptop) must never by
	// itself let a requester's claimed pane put a card over it.
	approval := strings.TrimSpace(getenv("BROKER_WEB_APPROVAL_MACHINES"))
	switch approval {
	case "", "none":
	default:
		for _, label := range strings.Split(approval, ",") {
			if label = strings.TrimSpace(label); label == "" || slices.Contains(c.ApprovalMachines, label) {
				continue
			}
			if !slices.Contains(c.HerdrMachines, label) {
				return c, fmt.Errorf("BROKER_WEB_APPROVAL_MACHINES names %q, which is not in BROKER_WEB_HERDR_MACHINES", label)
			}
			c.ApprovalMachines = append(c.ApprovalMachines, label)
		}
	}
	// label=ssh-target pairs for attaching to a remote machine's panes.
	c.AttachSSH = map[string]string{}
	for _, pair := range strings.Split(getenv("BROKER_WEB_HERDR_ATTACH_SSH"), ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		label, target, ok := strings.Cut(pair, "=")
		label, target = strings.TrimSpace(label), strings.TrimSpace(target)
		if !ok || !slices.Contains(c.HerdrMachines, label) || !validSSHTarget(target) {
			return c, fmt.Errorf("BROKER_WEB_HERDR_ATTACH_SSH entry %q must be <herdr machine>=<ssh target>", pair)
		}
		c.AttachSSH[label] = target
	}
	for _, kind := range strings.Split(getenv("BROKER_WEB_SESSION_AGENTS"), ",") {
		if kind = strings.TrimSpace(kind); kind == "" || slices.Contains(c.SessionAgents, kind) {
			continue
		}
		if !slices.Contains(herdrAgentKinds, kind) {
			return c, fmt.Errorf("BROKER_WEB_SESSION_AGENTS names %q, which is not an agent kind herdr supports", kind)
		}
		c.SessionAgents = append(c.SessionAgents, kind)
	}
	if err := loadChatConfig(getenv, &c); err != nil {
		return c, err
	}
	apns, err := loadAPNsConfig(getenv)
	if err != nil {
		return c, err
	}
	c.APNs = apns
	ask, err := loadAskConfig(getenv, c.HerdrMachines)
	if err != nil {
		return c, err
	}
	c.Ask = ask
	for _, id := range strings.Split(getenv("BROKER_WEB_REFUSE_NODES"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			c.RefuseNodes = append(c.RefuseNodes, id)
		}
	}
	return c, nil
}

func loadChatConfig(getenv func(string) string, c *Config) error {
	c.ChatSSH = strings.TrimSpace(getenv("BROKER_WEB_CHAT_SSH"))
	if c.ChatSSH != "" && !validChatTarget(c.ChatSSH) {
		return errors.New("BROKER_WEB_CHAT_SSH must be an ssh host alias, optionally user@alias, of letters, digits, . - and _")
	}
	c.ChatClaude = strings.TrimSpace(getenv("BROKER_WEB_CHAT_CLAUDE"))
	if c.ChatClaude == "" {
		c.ChatClaude = defaultChatClaude
	}
	if !validChatClaude(c.ChatClaude) {
		return errors.New("BROKER_WEB_CHAT_CLAUDE must be an absolute path of letters, digits, . - _ and /")
	}
	return nil
}

func loadAPNsConfig(getenv func(string) string) (APNsConfig, error) {
	get := func(name string) string { return strings.TrimSpace(getenv("BROKER_WEB_APNS_" + name)) }
	c := APNsConfig{KeyPath: get("KEY"), KeyID: get("KEY_ID"), TeamID: get("TEAM_ID"), Topic: get("TOPIC")}
	switch {
	case c == APNsConfig{}:
		return c, nil
	case !filepath.IsAbs(c.KeyPath):
		return c, errors.New("BROKER_WEB_APNS_KEY must be the absolute path of the .p8 file")
	case !appleIDRE.MatchString(c.KeyID), !appleIDRE.MatchString(c.TeamID):
		return c, errors.New("BROKER_WEB_APNS_KEY_ID and BROKER_WEB_APNS_TEAM_ID must be 10 capital letters or digits")
	case !apnsTopicRE.MatchString(c.Topic):
		return c, errors.New("BROKER_WEB_APNS_TOPIC must be the app's bundle id")
	}
	return c, nil
}

func loadAskConfig(getenv func(string) string, machines []string) (AskConfig, error) {
	ask := AskConfig{Machine: strings.TrimSpace(getenv("BROKER_WEB_ASK_MACHINE")), Cwd: strings.TrimSpace(getenv("BROKER_WEB_ASK_CWD")), Agent: strings.TrimSpace(getenv("BROKER_WEB_ASK_AGENT"))}
	explicit := ask.Machine != ""
	if !explicit {
		ask.Machine = defaultAskMachine
	}
	if ask.Cwd == "" {
		ask.Cwd = defaultAskCwd
	}
	if ask.Agent == "" {
		ask.Agent = defaultAskAgent
	}
	if err := validCwd(ask.Cwd); err != nil {
		return ask, fmt.Errorf("BROKER_WEB_ASK_CWD: %w", err)
	}
	if !slices.Contains(herdrAgentKinds, ask.Agent) {
		return ask, fmt.Errorf("BROKER_WEB_ASK_AGENT names %q, which is not an agent kind herdr supports", ask.Agent)
	}
	switch {
	case ask.Machine == localMachine:
		ask.Machine = ""
	case !slices.Contains(machines, ask.Machine) && explicit:
		return ask, fmt.Errorf("BROKER_WEB_ASK_MACHINE names %q, which is not in BROKER_WEB_HERDR_MACHINES", ask.Machine)
	case !slices.Contains(machines, ask.Machine):
		ask.Off = fmt.Sprintf("Approve is off: %s is not in BROKER_WEB_HERDR_MACHINES and BROKER_WEB_ASK_MACHINE is unset", ask.Machine)
	}
	return ask, nil
}

func defaultHerdrBin(home string) string {
	if home != "" {
		path := filepath.Join(home, ".local", "share", "mise", "shims", "herdr")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path
		}
	}
	return "herdr"
}

func (c Config) requireOwner() error {
	if c.Owner == "" {
		return errors.New("BROKER_WEB_OWNER is required: the Tailscale login name allowed to use broker-web")
	}
	return nil
}

func (c Config) adminSocket() string     { return filepath.Join(c.StateDir, "admin.sock") }
func (c Config) credentialsPath() string { return filepath.Join(c.StateDir, "credentials.json") }
func (c Config) vapidPath() string       { return filepath.Join(c.StateDir, "vapid.json") }
func (c Config) pushPath() string        { return filepath.Join(c.StateDir, "push.json") }
func (c Config) devicesPath() string     { return filepath.Join(c.StateDir, "devices.json") }
func (c Config) nativeAlertMarkPath() string {
	return filepath.Join(c.StateDir, "alerts-pushed-native")
}
func (c Config) alertMarkPath() string { return filepath.Join(c.StateDir, "alerts-pushed") }
func (c Config) chatDir() string       { return filepath.Join(c.StateDir, "chat") }
func (c Config) terminalAuditPath() string {
	return filepath.Join(c.StateDir, "terminal-audit.jsonl")
}

func ensureStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not owned by the current user", dir)
	}
	if info.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}
