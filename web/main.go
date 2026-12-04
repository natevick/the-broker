package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const usage = `usage: broker-web [serve]
       broker-web enroll
       broker-web credentials list
       broker-web credentials revoke <id>
       broker-web devices list
       broker-web devices revoke <id>
       broker-web devices nodes
       broker-web devices approve <id> <node> [--replace <node>]`

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	home, _ := os.UserHomeDir()
	cfg, err := loadConfig(getenv, home)
	if err != nil {
		fmt.Fprintln(stderr, "broker-web:", err)
		return 2
	}
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return runServe(cfg, stderr)
	case "enroll":
		return runEnroll(cfg, stdout, stderr)
	case "devices":
		return runDevices(cfg, args[1:], stdout, stderr)
	case "credentials":
		return runCredentials(cfg, args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
}

func runServe(cfg Config, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	node := newTsnetNode(cfg)
	defer node.Close()
	if err := serve(ctx, cfg, node, systemHostSource(), log); err != nil {
		fmt.Fprintln(stderr, "broker-web:", err)
		return 1
	}
	return 0
}

func runEnroll(cfg Config, stdout, stderr io.Writer) int {
	var out struct {
		Code    string    `json:"code"`
		Expires time.Time `json:"expires"`
		URL     string    `json:"url"`
	}
	if err := adminCall(cfg.adminSocket(), "POST", "/enroll", nil, &out); err != nil {
		fmt.Fprintln(stderr, "broker-web:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Enrollment code: %s\nOpen:            %s\nExpires:         %s (single use)\n",
		cleanLine(out.Code), cleanLine(out.URL), out.Expires.Local().Format("15:04:05"))
	return 0
}

func runDevices(cfg Config, args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "list":
		var rows []deviceRow
		if err := adminCall(cfg.adminSocket(), "GET", "/devices", nil, &rows); err != nil {
			fmt.Fprintln(stderr, "broker-web:", err)
			return 1
		}
		for _, r := range rows {
			fmt.Fprintf(stdout, "%s  %s  nodes %s  created %s  push %t\n", cleanLine(r.ID), cleanLine(r.Label), cleanLine(strings.Join(r.Nodes, ",")), r.Created.Local().Format("2006-01-02"), r.Push)
		}
		if len(rows) == 0 {
			fmt.Fprintln(stdout, "no devices enrolled")
		}
		return 0
	case len(args) == 2 && args[0] == "revoke":
		var out struct {
			Revoked string `json:"revoked"`
		}
		if err := adminCall(cfg.adminSocket(), "POST", "/devices/revoke", map[string]string{"id": args[1]}, &out); err != nil {
			fmt.Fprintln(stderr, "broker-web:", err)
			return 1
		}
		fmt.Fprintf(stdout, "revoked %s; its keys, sessions and push token are gone\nIf the phone also has a passkey, revoke that too: broker-web credentials list\n", cleanLine(out.Revoked))
		return 0
	case len(args) == 1 && args[0] == "nodes":
		var rows []nodeRequest
		if err := adminCall(cfg.adminSocket(), "GET", "/devices/nodes", nil, &rows); err != nil {
			fmt.Fprintln(stderr, "broker-web:", err)
			return 1
		}
		for _, r := range rows {
			fmt.Fprintf(stdout, "%s  %s  asks for node %s (%s) at %s\n  approve: broker-web devices approve %s %s\n",
				cleanLine(r.Device), cleanLine(r.Label), cleanLine(r.Node), cleanLine(r.Name), r.Asked.Local().Format("15:04:05"), cleanLine(r.Device), cleanLine(r.Node))
		}
		if len(rows) == 0 {
			fmt.Fprintln(stdout, "no device asks for another node")
		}
		return 0
	case (len(args) == 3 || len(args) == 5 && args[3] == "--replace") && args[0] == "approve":
		body := approveNodeBody{ID: args[1], Node: args[2]}
		if len(args) == 5 {
			body.Replace = args[4]
		}
		var out struct {
			ID    string   `json:"id"`
			Nodes []string `json:"nodes"`
		}
		if err := adminCall(cfg.adminSocket(), "POST", "/devices/nodes/approve", body, &out); err != nil {
			fmt.Fprintln(stderr, "broker-web:", err)
			if strings.Contains(err.Error(), "name the one to replace") {
				fmt.Fprintln(stderr, "add --replace <node>; broker-web devices list shows its nodes")
			}
			return 1
		}
		fmt.Fprintf(stdout, "%s may now sign from %s\n", cleanLine(out.ID), cleanLine(strings.Join(out.Nodes, " and ")))
		return 0
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
}

func runCredentials(cfg Config, args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "list":
		var rows []struct {
			ID       string    `json:"id"`
			Label    string    `json:"label"`
			Created  time.Time `json:"created"`
			LastUsed time.Time `json:"lastUsed"`
		}
		if err := adminCall(cfg.adminSocket(), "GET", "/credentials", nil, &rows); err != nil {
			fmt.Fprintln(stderr, "broker-web:", err)
			return 1
		}
		for _, r := range rows {
			used := "never"
			if !r.LastUsed.IsZero() {
				used = r.LastUsed.Local().Format("2006-01-02 15:04")
			}
			fmt.Fprintf(stdout, "%s  %s  created %s  last used %s\n", cleanLine(r.ID), cleanLine(r.Label), r.Created.Local().Format("2006-01-02"), used)
		}
		if len(rows) == 0 {
			fmt.Fprintln(stdout, "no credentials enrolled")
		}
		return 0
	case len(args) == 2 && args[0] == "revoke":
		var out struct {
			Revoked string `json:"revoked"`
		}
		if err := adminCall(cfg.adminSocket(), "POST", "/credentials/revoke", map[string]string{"id": args[1]}, &out); err != nil {
			fmt.Fprintln(stderr, "broker-web:", err)
			return 1
		}
		fmt.Fprintf(stdout, "revoked %s; its sessions are locked and its push subscriptions are removed\nIf the phone also runs the native app, revoke that too: broker-web devices list\n", cleanLine(out.Revoked))
		return 0
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
}
