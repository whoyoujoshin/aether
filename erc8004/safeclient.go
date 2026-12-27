package erc8004

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// ErrPrivateAddress is returned when a registration URI resolves only to
// loopback, private or link-local addresses.
var ErrPrivateAddress = errors.New("the registration URI points at a private address")

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func internalAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() || cgnat.Contains(ip)
}

// registrationClient fetches registration files, whose URLs anyone can
// write into the registry: it dials only public addresses (checked on
// the address dialed), ignores proxy settings and follows no redirect.
// It mirrors directory.SafeHTTPClient; this package keeps no Aether
// dependencies.
func registrationClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
				if err != nil {
					return nil, err
				}
				for _, ip := range ips {
					if internalAddr(ip) {
						continue
					}
					return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				}
				return nil, ErrPrivateAddress
			},
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          8,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
