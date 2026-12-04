package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

func gateFor(t *testing.T, who *fakeWho, logs *syncBuffer) *Gate {
	t.Helper()
	g, err := newGate(who, testOwner, HostIdentity{StableID: "nHOST", Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("fd7a:115c:a1e0::2")}},
		[]netip.Addr{netip.MustParseAddr("100.64.0.9")}, []string{"nREFUSED", " nOTHER "}, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestGateAdmitsOnlyTheOwnersUntaggedDevices(t *testing.T) {
	phoneIPs := []netip.Addr{netip.MustParseAddr("100.64.0.7")}
	cases := []struct {
		name   string
		remote string
		id     Identity
		err    error
		admit  bool
	}{
		{"owner untagged", "100.64.0.7:1", Identity{StableID: "nPHONE", LoginName: testOwner, Addrs: phoneIPs}, nil, true},
		{"wrong owner", "100.64.0.7:1", Identity{StableID: "nPHONE", LoginName: "mallory@example.com", Addrs: phoneIPs}, nil, false},
		{"owner login with different case", "100.64.0.7:1", Identity{StableID: "nPHONE", LoginName: strings.ToUpper(testOwner), Addrs: phoneIPs}, nil, false},
		{"tagged node", "100.64.0.7:1", Identity{StableID: "nTAGGED", LoginName: testOwner, Tagged: true, Addrs: phoneIPs}, nil, false},
		{"host box by stable id", "100.64.0.50:1", Identity{StableID: "nHOST", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.50")}}, nil, false},
		{"host box by peer ip", "100.64.0.2:1", Identity{StableID: "nSOMEONE", LoginName: testOwner}, nil, false},
		{"host box by ipv6 peer ip", "[fd7a:115c:a1e0::2]:1", Identity{StableID: "nSOMEONE", LoginName: testOwner}, nil, false},
		{"host box ip in node addresses", "100.64.0.51:1", Identity{StableID: "nSOMEONE", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}}, nil, false},
		{"tsnet self ip", "100.64.0.9:1", Identity{StableID: "nSELF", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.9")}}, nil, false},
		{"refused node", "100.64.0.7:1", Identity{StableID: "nREFUSED", LoginName: testOwner, Addrs: phoneIPs}, nil, false},
		{"refused node with padded config entry", "100.64.0.7:1", Identity{StableID: "nOTHER", LoginName: testOwner, Addrs: phoneIPs}, nil, false},
		{"whois error", "100.64.0.7:1", Identity{}, errors.New("tailscaled down"), false},
		{"node without a stable id", "100.64.0.7:1", Identity{LoginName: testOwner}, nil, false},
		{"unparseable remote address", "not-an-address", Identity{StableID: "nPHONE", LoginName: testOwner}, nil, false},
		{"empty owner login", "100.64.0.7:1", Identity{StableID: "nPHONE", LoginName: "", Addrs: phoneIPs}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			who := &fakeWho{ids: map[string]Identity{}, err: map[string]error{}}
			if tc.err != nil {
				who.err[hostOf(tc.remote)] = tc.err
			} else {
				who.ids[hostOf(tc.remote)] = tc.id
			}
			logs := &syncBuffer{}
			got, err := gateFor(t, who, logs).Admit(context.Background(), tc.remote)
			if tc.admit && (err != nil || got.StableID != tc.id.StableID) {
				t.Fatalf("expected admit, got %v", err)
			}
			if !tc.admit && err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}

func TestGateMiddlewareRejectsWithoutCallingTheHandlerAndLogsTheReason(t *testing.T) {
	who := newFakeWho()
	logs := &syncBuffer{}
	called := false
	h := gateFor(t, who, logs).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	for _, remote := range []string{hostAddr, "100.64.77.7:9", selfAddr} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/state", nil)
		req.RemoteAddr = remote
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || called {
			t.Fatalf("%s: status %d called %v", remote, rec.Code, called)
		}
		if strings.Contains(rec.Body.String(), "nHOST") || strings.Contains(rec.Body.String(), testOwner) {
			t.Fatalf("rejection body leaks identity: %q", rec.Body)
		}
	}
	containsAll(t, logs.String(), "request rejected", "host box", "broker-web node")
}

func TestGateMiddlewareAdmitsOwnerAndExposesIdentity(t *testing.T) {
	var seen Identity
	h := gateFor(t, newFakeWho(), &syncBuffer{}).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = identityFrom(r) }))
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = phoneAddr
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen.StableID != "nPHONE" {
		t.Fatalf("identity %+v", seen)
	}
}

func TestNewGateFailsClosedWithoutOwnerOrHostIdentity(t *testing.T) {
	log := slog.New(slog.NewTextHandler(&syncBuffer{}, nil))
	host := HostIdentity{StableID: "nHOST", Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}}
	if _, err := newGate(newFakeWho(), "", host, nil, nil, log); err == nil {
		t.Fatal("empty owner accepted")
	}
	if _, err := newGate(newFakeWho(), testOwner, HostIdentity{}, nil, nil, log); err == nil {
		t.Fatal("empty host identity accepted")
	}
	if _, err := newGate(newFakeWho(), testOwner, HostIdentity{StableID: "nHOST"}, nil, nil, log); err == nil {
		t.Fatal("host identity without addresses accepted")
	}
}

func TestIdentityFromWhoIsConvertsAndFailsClosed(t *testing.T) {
	good := &apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: "nABC", Name: "Nates-iPhone.tail1.ts.net.", Addresses: []netip.Prefix{netip.MustParsePrefix("100.64.0.7/32")}},
		UserProfile: &tailcfg.UserProfile{LoginName: testOwner},
	}
	id, err := identityFromWhoIs(good)
	if err != nil || id.StableID != "nABC" || id.Name != "nates-iphone" || id.LoginName != testOwner || id.Tagged || len(id.Addrs) != 1 || id.Addrs[0].String() != "100.64.0.7" {
		t.Fatalf("%+v %v", id, err)
	}
	tagged := &apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: "nTAG", Tags: []string{"tag:server"}},
		UserProfile: &tailcfg.UserProfile{LoginName: testOwner},
	}
	if id, err := identityFromWhoIs(tagged); err != nil || !id.Tagged {
		t.Fatalf("tag not detected: %+v %v", id, err)
	}
	for name, resp := range map[string]*apitype.WhoIsResponse{
		"nil":        nil,
		"no node":    {UserProfile: &tailcfg.UserProfile{LoginName: testOwner}},
		"no profile": {Node: &tailcfg.Node{StableID: "nABC"}},
	} {
		if _, err := identityFromWhoIs(resp); err == nil {
			t.Fatalf("%s: accepted an incomplete whois response", name)
		}
	}
}
