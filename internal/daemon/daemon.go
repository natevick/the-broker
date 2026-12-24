package daemon

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"broker/internal/config"
	"broker/internal/hostexec"
	"broker/internal/platform"
	"broker/internal/writeguard"
)

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

func Main(stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "cannot read the working directory:", err)
		return 1
	}
	config.LoadEnvFile(os.LookupEnv, os.Setenv, cwd, stdout)
	cfg, err := config.Load(os.LookupEnv, cwd, homeDir())
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
		return 1
	}
	return serve(cfg, stdout, stderr)
}

func pinnedCwdFatal(cfg *config.Config) string {
	resolvedSocketDir, err := filepath.EvalSymlinks(cfg.SocketDir)
	if err != nil {
		return fmt.Sprintf("[cwd] FATAL: cannot resolve the socket directory %s, so the pinned cwd %s cannot be checked against the broker's guarded tree.", cfg.SocketDir, cfg.PinnedCwd)
	}
	resolvedPinnedCwd := filepath.Join(resolvedSocketDir, "empty-cwd")
	brokerDir := config.Dirname(cfg.PolicyPath)
	_, direct := writeguard.CommandTouchesBoundary(nil, cfg.PinnedCwd, brokerDir)
	_, resolved := writeguard.CommandTouchesBoundary(nil, resolvedPinnedCwd, brokerDir)
	if direct || resolved {
		return fmt.Sprintf("[cwd] FATAL: the pinned cwd %s (resolves to %s, derived from BROKER_SOCKET's directory) is inside the broker's guarded tree (%s, the directory of POLICY_PATH), so the boundary guard would refuse every command. Set BROKER_SOCKET to a directory outside it, e.g. BROKER_SOCKET=/run/the-broker/exec.sock.", cfg.PinnedCwd, resolvedPinnedCwd, brokerDir)
	}
	return ""
}

func profileList(names []string) string {
	if len(names) == 0 {
		return "(none configured)"
	}
	return strings.Join(names, ", ")
}

func serve(cfg *config.Config, stdout, stderr io.Writer) int {
	server := NewServer(cfg)
	server.attach(stdout, stderr)
	server.pane.start()
	server.stores.Start(cfg)
	server.sweepGcp()

	_ = os.MkdirAll(cfg.SocketDir, 0o777)
	_ = os.Remove(cfg.Socket)
	if message := pinnedCwdFatal(cfg); message != "" {
		fmt.Fprintln(stderr, message)
		return 1
	}
	if err := hostexec.EnsureEmptyCwd(cfg.PinnedCwd); err != nil {
		fmt.Fprintf(stderr, "[cwd] cannot create pinned cwd %s: %v\n", cfg.PinnedCwd, err)
	}

	ln, err := listenUnix(cfg.Socket)
	if err != nil {
		fmt.Fprintln(stderr, "listen failed:", err)
		return 1
	}
	if err := os.Chmod(cfg.Socket, execSocketMode); err != nil {
		fmt.Fprintln(stderr, "[socket] chmod failed:", err)
	}
	fmt.Fprintf(stdout, "the-broker listening on %s (mode 0660)\n", cfg.Socket)
	fmt.Fprintf(stdout, "mode=%s  profiles=%s\n", server.modes.Current(), profileList(server.ops.ListProfiles()))
	fmt.Fprintln(stdout, config.SiteSummary(cfg.Site, cfg.SiteConfig))

	srv := execHTTPServer(server, nodeTimeouts)
	srv.ConnContext = connContext(platform.Current())
	if err := srv.Serve(ln); err != nil {
		fmt.Fprintln(stderr, "serve failed:", err)
		return 1
	}
	return 0
}
