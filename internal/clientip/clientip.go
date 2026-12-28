// Package clientip determines the address of the client behind trusted proxies.
package clientip

import (
	"net/netip"
	"strings"

	"github.com/valyala/fasthttp"
)

// FromRequest returns the client address. X-Forwarded-For is only considered
// when the connection comes from a trusted proxy. It is read from the right:
// each trusted hop vouches for the entry to its left, so the first untrusted
// address is the client and anything further left may be forged.
func FromRequest(ctx *fasthttp.RequestCtx, trusted []netip.Prefix) netip.Addr {
	client, _ := netip.AddrFromSlice(ctx.RemoteIP())
	client = client.Unmap()
	if !contains(trusted, client) {
		return client
	}

	var hops []string
	for _, header := range ctx.Request.Header.PeekAll("X-Forwarded-For") {
		hops = append(hops, strings.Split(string(header), ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop, ok := parse(strings.TrimSpace(hops[i]))
		if !ok {
			return client // unreadable entry: stop at the last hop we could verify
		}
		client = hop
		if !contains(trusted, hop) {
			return hop
		}
	}
	return client
}

func parse(s string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(s); err == nil { // some proxies add the port
		return ap.Addr().Unmap(), true
	}
	ip, err := netip.ParseAddr(strings.Trim(s, "[]"))
	return ip.Unmap().WithZone(""), err == nil
}

func contains(prefixes []netip.Prefix, ip netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
