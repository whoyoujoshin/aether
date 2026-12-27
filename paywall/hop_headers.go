package paywall

import (
	"net/http"
	"net/textproto"
	"strings"
)

// DropConnectionHeaders removes from a client's request headers the ones
// its Connection header lists, and Connection itself, so that nothing set
// on the request afterwards can be removed by the client.
//
// A reverse proxy must not forward the headers a client's Connection
// header names (RFC 9110, 7.6.1), and httputil.ReverseProxy removes them
// when it forwards: after its Director has run, and after every handler
// in front of it. A header the paywall or the gateway sets on the way
// (who paid and with which transaction, whose mandate was checked, the
// seller's upstream credential) was therefore removed too, if the buyer
// named it. Call this on the request before anything is set: the listed
// headers are the buyer's own at that point, and with Connection gone
// the proxy has no list left to apply later.
//
// Proxy-Connection's list is treated the same (the proxy doesn't apply
// it, but something behind it might), and Keep-Alive, which is hop-by-hop
// and whose value is the client's to write, is dropped. The one thing
// kept is a protocol upgrade: a request that lists Upgrade and has an
// Upgrade header leaves with exactly "Connection: Upgrade", which is what
// the proxy needs to pass it on, and which names nothing else. An Upgrade
// header that wasn't listed is hop-by-hop with nobody asking: dropped.
func DropConnectionHeaders(h http.Header) {
	upgrade := false
	for _, list := range []string{"Connection", "Proxy-Connection"} {
		for _, line := range h.Values(list) {
			for _, name := range strings.Split(line, ",") {
				name = textproto.TrimString(name)
				switch {
				case name == "":
				case list == "Connection" && strings.EqualFold(name, "Upgrade"):
					upgrade = true
				case strings.EqualFold(name, "Connection") || strings.EqualFold(name, "Proxy-Connection"):
					// removed below, once both lists are read
				default:
					h.Del(name)
				}
			}
		}
	}
	h.Del("Connection")
	h.Del("Proxy-Connection")
	h.Del("Keep-Alive")
	if upgrade && h.Get("Upgrade") != "" {
		h.Set("Connection", "Upgrade")
	} else {
		h.Del("Upgrade")
	}
}
