package aws

import (
	"context"
	"net"
	"net/http"
	"time"
)

const dialTimeout = 10 * time.Second

type resolver func(ctx context.Context, host string) ([]net.IPAddr, error)

func ipv4First(addrs []net.IPAddr) []net.IPAddr {
	ordered := make([]net.IPAddr, 0, len(addrs))
	for _, a := range addrs {
		if a.IP.To4() != nil {
			ordered = append(ordered, a)
		}
	}
	for _, a := range addrs {
		if a.IP.To4() == nil {
			ordered = append(ordered, a)
		}
	}
	return ordered
}

func ipv4FirstDialer(lookup resolver) func(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: dialTimeout}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if net.ParseIP(host) != nil {
			return dialer.DialContext(ctx, network, address)
		}
		addrs, err := lookup(ctx, host)
		if err != nil {
			return nil, err
		}
		var last error
		for _, a := range ipv4First(addrs) {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			last = dialErr
		}
		if last == nil {
			last = &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return nil, last
	}
}

func newHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:       nil,
		DialContext: ipv4FirstDialer(net.DefaultResolver.LookupIPAddr),
	}}
}
