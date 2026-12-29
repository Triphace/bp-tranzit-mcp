// Package netaddr finds the network address that a request comes from, and names
// the caller by it.
package netaddr

import (
	"net/http"
	"net/netip"
	"strings"
)

// Caller returns the network address of the caller. Behind a proxy that is the
// last entry of X-Forwarded-For: earlier entries come from the caller, so they
// aren't trusted.
func Caller(r *http.Request, behindProxy bool) (netip.Addr, bool) {
	if behindProxy {
		all := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if ip, ok := parse(strings.TrimSpace(all[len(all)-1])); ok {
			return ip, true
		}
	}
	return parse(r.RemoteAddr)
}

// Name returns the address, cut to the /64 network for IPv6, where one caller
// usually has all addresses of a network.
func Name(ip netip.Addr) string {
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.String()
		}
	}
	return ip.String()
}

// ParseNetwork reads a network such as 203.0.113.0/24, or a single address.
func ParseNetwork(v string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(v); err == nil {
		return netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()), nil
	}
	p, err := netip.ParsePrefix(v)
	return p.Masked(), err
}

// parse reads an address with or without a port.
func parse(v string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(v)
	if err != nil {
		withPort, err := netip.ParseAddrPort(v)
		if err != nil {
			return netip.Addr{}, false
		}
		ip = withPort.Addr()
	}
	return ip.Unmap().WithZone(""), true
}
