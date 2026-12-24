package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/client/tailscale/apitype"
)

type Identity struct {
	StableID  string
	Name      string // first label of the MagicDNS name
	LoginName string
	Tagged    bool
	Addrs     []netip.Addr
}

type WhoIser interface {
	WhoIs(ctx context.Context, remoteAddr string) (Identity, error)
}

type HostIdentity struct {
	StableID string
	Addrs    []netip.Addr
}

type HostIdentitySource interface {
	HostIdentity(ctx context.Context) (HostIdentity, error)
}

type tailscaleWhoIs struct{ lc *local.Client }

func (t tailscaleWhoIs) WhoIs(ctx context.Context, remoteAddr string) (Identity, error) {
	resp, err := t.lc.WhoIs(ctx, remoteAddr)
	if err != nil {
		return Identity{}, err
	}
	return identityFromWhoIs(resp)
}

var nodeLabelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func nodeLabel(name string) string {
	label, _, _ := strings.Cut(strings.ToLower(name), ".")
	if !nodeLabelRE.MatchString(label) {
		return ""
	}
	return label
}

func identityFromWhoIs(resp *apitype.WhoIsResponse) (Identity, error) {
	if resp == nil || resp.Node == nil || resp.UserProfile == nil {
		return Identity{}, errors.New("whois response has no node or user")
	}
	id := Identity{
		StableID:  string(resp.Node.StableID),
		Name:      nodeLabel(resp.Node.Name),
		LoginName: resp.UserProfile.LoginName,
		Tagged:    resp.Node.IsTagged(),
	}
	for _, p := range resp.Node.Addresses {
		id.Addrs = append(id.Addrs, p.Addr())
	}
	return id, nil
}

type systemTailscale struct{ lc *local.Client }

func (s systemTailscale) HostIdentity(ctx context.Context) (HostIdentity, error) {
	st, err := s.lc.Status(ctx)
	if err != nil {
		return HostIdentity{}, err
	}
	if st.Self == nil || st.Self.ID == "" {
		return HostIdentity{}, errors.New("system tailscaled reports no self node")
	}
	return HostIdentity{StableID: string(st.Self.ID), Addrs: st.Self.TailscaleIPs}, nil
}

const (
	hostRefreshInterval = 60 * time.Second
	hostRefreshTimeout  = 5 * time.Second
)

type Gate struct {
	who   WhoIser
	owner string
	log   *slog.Logger

	mu          sync.RWMutex
	deniedIDs   map[string]string
	deniedAddrs map[netip.Addr]string
	known       map[string]bool
	hosts       HostIdentitySource
	healthy     bool
	refreshSem  chan struct{}
	refreshWait time.Duration
}

func newGate(who WhoIser, owner string, host HostIdentity, selfAddrs []netip.Addr, refuse []string, log *slog.Logger) (*Gate, error) {
	if owner == "" {
		return nil, errors.New("owner is required")
	}
	if host.StableID == "" || len(host.Addrs) == 0 {
		return nil, errors.New("host tailnet identity is empty")
	}
	g := &Gate{who: who, owner: owner, log: log, healthy: true, refreshSem: make(chan struct{}, 1), refreshWait: hostRefreshTimeout,
		deniedIDs: map[string]string{}, deniedAddrs: map[netip.Addr]string{}, known: map[string]bool{}}
	g.denyHost(host)
	for _, a := range selfAddrs {
		g.deniedAddrs[a] = "broker-web node"
	}
	for _, id := range refuse {
		if id = strings.TrimSpace(id); id != "" {
			g.deniedIDs[id] = "refused node"
		}
	}
	return g, nil
}

func (g *Gate) denyHost(host HostIdentity) {
	g.deniedIDs[host.StableID] = "host box"
	for _, a := range host.Addrs {
		g.deniedAddrs[a.Unmap()] = "host box"
	}
}

func (g *Gate) SetHostSource(src HostIdentitySource) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hosts = src
}

func (g *Gate) Refresh(ctx context.Context) error {
	select {
	case g.refreshSem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("waiting for a host identity refresh: %w", ctx.Err())
	}
	g.mu.RLock()
	src := g.hosts
	g.mu.RUnlock()
	if src == nil {
		<-g.refreshSem
		return nil
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.refreshWait)
	done := make(chan error, 1)
	go func() {
		defer func() { <-g.refreshSem }()
		defer cancel()
		host, err := src.HostIdentity(callCtx)
		done <- g.applyHost(host, err)
	}()
	select {
	case err := <-done:
		return err
	case <-callCtx.Done():
		select {
		case err := <-done:
			return err
		default:
		}
		err := fmt.Errorf("host identity refresh timed out after %s", g.refreshWait)
		g.markUnhealthy(err)
		return err
	case <-ctx.Done():
		return fmt.Errorf("host identity refresh abandoned: %w", ctx.Err())
	}
}

func (g *Gate) markUnhealthy(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.healthy {
		g.log.Warn("host identity refresh failed; refusing requests until it succeeds", "err", err.Error())
	}
	g.healthy = false
}

func (g *Gate) applyHost(host HostIdentity, err error) error {
	if err == nil && (host.StableID == "" || len(host.Addrs) == 0) {
		err = errors.New("system tailscaled reported an empty host identity")
	}
	if err != nil {
		g.markUnhealthy(err)
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.denyHost(host)
	if !g.healthy {
		g.log.Info("host identity refresh recovered")
	}
	g.healthy = true
	return nil
}

func (g *Gate) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = g.Refresh(ctx)
		}
	}
}

func (g *Gate) isHealthy() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.healthy
}

func (g *Gate) isKnown(stableID string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.known[stableID]
}

func (g *Gate) markKnown(stableID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.known[stableID] = true
}

func (g *Gate) addrDenial(a netip.Addr) (string, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	why, bad := g.deniedAddrs[a.Unmap()]
	return why, bad
}

func (g *Gate) idDenial(id string) (string, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	why, bad := g.deniedIDs[id]
	return why, bad
}

func (g *Gate) Admit(ctx context.Context, remoteAddr string) (Identity, error) {
	if !g.isHealthy() {
		return Identity{}, errors.New("host identity refresh is failing")
	}
	peer, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return Identity{}, fmt.Errorf("unparseable remote address")
	}
	if why, bad := g.addrDenial(peer.Addr()); bad {
		return Identity{}, fmt.Errorf("peer address is the %s", why)
	}
	id, err := g.who.WhoIs(ctx, remoteAddr)
	if err != nil {
		return Identity{}, fmt.Errorf("whois failed: %w", err)
	}
	if id.StableID == "" {
		return Identity{}, errors.New("node has no stable id")
	}
	if id.Tagged {
		return Identity{}, errors.New("node is tagged")
	}
	if id.LoginName != g.owner {
		return Identity{}, errors.New("node owner is not the configured owner")
	}
	if !g.isKnown(id.StableID) {
		if err := g.Refresh(ctx); err != nil {
			return Identity{}, fmt.Errorf("host identity refresh failed: %w", err)
		}
	}
	if why, bad := g.addrDenial(peer.Addr()); bad {
		return Identity{}, fmt.Errorf("peer address is the %s", why)
	}
	if why, bad := g.idDenial(id.StableID); bad {
		return Identity{}, fmt.Errorf("node is the %s", why)
	}
	for _, a := range id.Addrs {
		if why, bad := g.addrDenial(a); bad {
			return Identity{}, fmt.Errorf("node address is the %s", why)
		}
	}
	g.markKnown(id.StableID)
	return id, nil
}

type ctxKey int

const identityKey ctxKey = iota

func identityFrom(r *http.Request) Identity {
	id, _ := r.Context().Value(identityKey).(Identity)
	return id
}

func (g *Gate) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := g.Admit(r.Context(), r.RemoteAddr)
		if err != nil {
			g.log.Warn("request rejected", "remote", r.RemoteAddr, "reason", err.Error(), "path", r.URL.Path)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityKey, id)))
	})
}
