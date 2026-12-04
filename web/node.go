package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"

	"tailscale.com/client/local"
	"tailscale.com/tsnet"
)

type Node interface {
	WhoIser
	Domain(ctx context.Context) (string, error)
	SelfAddrs() []netip.Addr
	ListenTLS() (net.Listener, error)
	Close() error
}

type tsnetNode struct {
	srv *tsnet.Server
	who WhoIser
}

func takeAuthKey(getenv func(string) string, unsetenv func(string) error) string {
	key := getenv("TS_AUTHKEY")
	if key == "" {
		key = getenv("TS_AUTH_KEY")
	}
	_ = unsetenv("TS_AUTHKEY")
	_ = unsetenv("TS_AUTH_KEY")
	return key
}

func disableLogUpload(getenv func(string) string, setenv func(string, string) error) {
	if getenv("TS_NO_LOGS_NO_SUPPORT") == "" {
		_ = setenv("TS_NO_LOGS_NO_SUPPORT", "true")
	}
}

func newTsnetNode(cfg Config) *tsnetNode {
	disableLogUpload(os.Getenv, os.Setenv)
	return &tsnetNode{srv: &tsnet.Server{Hostname: cfg.Hostname, Dir: cfg.StateDir, AuthKey: takeAuthKey(os.Getenv, os.Unsetenv)}}
}

func (n *tsnetNode) Domain(ctx context.Context) (string, error) {
	if _, err := n.srv.Up(ctx); err != nil {
		return "", err
	}
	lc, err := n.srv.LocalClient()
	if err != nil {
		return "", err
	}
	n.who = tailscaleWhoIs{lc: lc}
	domains := n.srv.CertDomains()
	if len(domains) == 0 {
		return "", errors.New("the tailnet has no HTTPS certificate domain for this node; enable HTTPS certificates in the admin console")
	}
	return strings.TrimSuffix(domains[0], "."), nil
}

func (n *tsnetNode) WhoIs(ctx context.Context, remoteAddr string) (Identity, error) {
	if n.who == nil {
		return Identity{}, errors.New("node is not up")
	}
	return n.who.WhoIs(ctx, remoteAddr)
}

func (n *tsnetNode) SelfAddrs() []netip.Addr {
	var out []netip.Addr
	ip4, ip6 := n.srv.TailscaleIPs()
	for _, a := range []netip.Addr{ip4, ip6} {
		if a.IsValid() {
			out = append(out, a)
		}
	}
	return out
}

func (n *tsnetNode) ListenTLS() (net.Listener, error) { return n.srv.ListenTLS("tcp", ":443") }

func (n *tsnetNode) Close() error { return n.srv.Close() }

func systemHostSource() HostIdentitySource { return systemTailscale{lc: &local.Client{}} }
