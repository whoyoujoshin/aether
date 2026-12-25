package jobcheck

import (
	"fmt"
	"net"
	"os"
	"strings"
)

// SharedHosts are machines that already run Aether consensus, public
// RPC, or the hosted Arbiter. The isolated runner must never share a
// host with them: a container escape or a Docker root equivalent would
// sit next to keys, the chain, or the paywall.
//
// Tokyo (aether-tokyo), London (the aether-1 validator) and sync4 are
// named here. The runner belongs on its own dedicated server.
var SharedHosts = []string{
	"aether-tokyo",
	"tokyo",
	"aether-1-validator",
	"london",
	"sync4",
	"aether-sync4",
}

// tokyoPublicIP is Tokyo's public address (docs, chain registry peers).
// London's address is kept out of the repo on purpose.
const tokyoPublicIP = "104.105.139.18"

// RefuseSharedHost returns an error if this machine is Tokyo, London,
// or sync4 (by hostname or, for Tokyo, by a local address). hostname
// and addrs may be passed in tests; empty hostname reads os.Hostname.
func RefuseSharedHost(hostname string, addrs []string) error {
	if hostname == "" {
		hostname, _ = os.Hostname()
	}
	h := strings.ToLower(strings.TrimSpace(hostname))
	short, _, _ := strings.Cut(h, ".")
	for _, bad := range SharedHosts {
		if h == bad || short == bad {
			return fmt.Errorf("jobcheckd must run on its own dedicated server, never on Tokyo, London, or sync4 (this host is %q)", hostname)
		}
	}
	if addrs == nil {
		addrs = localIPv4s()
	}
	for _, a := range addrs {
		if a == tokyoPublicIP {
			return fmt.Errorf("jobcheckd must run on its own dedicated server, never on Tokyo, London, or sync4 (this host has Tokyo's address %s)", tokyoPublicIP)
		}
	}
	return nil
}

func localIPv4s() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil {
				ip = net.ParseIP(a.String())
			}
			if ip == nil || ip.To4() == nil {
				continue
			}
			out = append(out, ip.String())
		}
	}
	return out
}
