package x402gateway

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/whoyoujoshin/aether/directory"
)

// CheckUpstreamURL refuses schemes other than http(s) and, unless
// allowPrivate, hosts that resolve to a loopback, private, link-local,
// CGNAT, metadata or otherwise internal address. The dial itself is
// checked again by directory.SafeHTTPClient, so DNS can't swap the
// address after this.
func CheckUpstreamURL(raw string, allowPrivate bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("upstream URL must be http or https")
	}
	if u.User != nil {
		return nil, fmt.Errorf("upstream URL must not carry credentials")
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("upstream URL has no host")
	}
	if !allowPrivate {
		if ip := net.ParseIP(host); ip != nil {
			if isBlockedIP(ip) {
				return nil, fmt.Errorf("upstream host is a private or loopback address")
			}
		} else {
			switch strings.ToLower(host) {
			case "localhost", "localhost.localdomain", "ip6-localhost", "ip6-loopback":
				return nil, fmt.Errorf("upstream host is a private or loopback address")
			}
		}
	}
	return u, nil
}

func isBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() || addr.IsInterfaceLocalMulticast() ||
		cgnat.Contains(addr) || addr == metadataV4
}

var (
	cgnat      = netip.MustParsePrefix("100.64.0.0/10")
	metadataV4 = netip.MustParseAddr("169.254.169.254")
)

func upstreamTransport(allowPrivate bool) http.RoundTripper {
	return directory.SafeHTTPClient(allowPrivate, maxTimeout).Transport
}

func upstreamOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}
