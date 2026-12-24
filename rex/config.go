package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const maxConfigBytes = 64 << 10

type machineConfig struct {
	SSH string `json:"ssh"`
	Bin string `json:"bin"`
}

type config struct {
	Machines      map[string]machineConfig `json:"machines"`
	AgentCommands map[string]string        `json:"agent_commands"`
	Shell         string                   `json:"shell"`
}

func configPath() string {
	if p := os.Getenv("BROKER_REX_CONFIG"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "broker-rex", "config.json")
}

func loadConfig() (*config, error) {
	path := configPath()
	cfg := &config{}
	if path == "" {
		return cfg, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return nil, failf("config_unreadable", "cannot read the config file: %v", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, failf("config_unsafe", "the config file is not a regular file")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, failf("config_unsafe", "the config file is group- or world-writable; run chmod go-w on it")
	}
	if !ownedByMeOrRoot(info) {
		return nil, failf("config_unsafe", "the config file is owned by another user")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil || len(raw) > maxConfigBytes {
		return nil, failf("config_unreadable", "the config file is unreadable or too large")
	}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, failf("config_invalid", "the config file is not valid JSON: %v", err)
	}
	return cfg, nil
}

func (c *config) machine(name string) (machineConfig, error) {
	m, ok := c.Machines[name]
	switch {
	case !validMachine(name) || !ok:
		return machineConfig{}, failf("unknown_machine", "no machine named %q in the broker-rex config", cleanText(name))
	case !validSSHTarget(m.SSH):
		return machineConfig{}, failf("config_invalid", "machine %q has an invalid ssh target", name)
	case !validBinPath(m.Bin):
		return machineConfig{}, failf("config_invalid", "machine %q has an invalid bin path", name)
	}
	return m, nil
}

func (c *config) machineNames() []string {
	var names []string
	for name := range c.Machines {
		if _, err := c.machine(name); err == nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (c *config) agentCommand(kind string) (string, bool) {
	if cmd, ok := c.AgentCommands[kind]; ok {
		return cmd, cmd != "" && !strings.ContainsAny(cmd, "\r\n\x00")
	}
	for _, k := range agentKinds {
		if k == kind {
			return kind, true
		}
	}
	return "", false
}

func socketPath() string {
	if p := os.Getenv("BROKER_REX_SOCKET"); p != "" {
		return unixPath(p)
	}
	if s := os.Getenv("REX_SERVER"); strings.HasPrefix(s, "unix://") {
		return unixPath(s)
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "rex", "server.sock")
	}
	return fmt.Sprintf("/run/user/%s/rex/server.sock", strconv.Itoa(os.Getuid()))
}

func unixPath(address string) string {
	escaped, isURL := strings.CutPrefix(address, "unix://")
	if path, err := url.PathUnescape(escaped); isURL && err == nil {
		return path
	}
	return escaped
}

func ownedByMeOrRoot(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && (int(st.Uid) == os.Getuid() || st.Uid == 0)
}
