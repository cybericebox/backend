// Package clientip decides which client addresses the platform may keep.
package clientip

import (
	"net/netip"
	"strings"
)

// Public is the client address in canonical form when it is a public unicast address, else "". A private
// (10/8, 172.16/12, 192.168/16, fc00::/7), CGNAT (100.64/10), loopback, link-local, unspecified or multicast
// address is the ingress, a pod or a NAT, not the client: it is never stored nor sent. The caller passes
// clientaddr.FromRequest (the connection's peer, or CF-Connecting-IP only on a verified-certificate connection);
// anything that does not parse as a bare address is dropped too.
func Public(addr string) string {
	ip, err := netip.ParseAddr(strings.TrimSpace(addr))
	if err != nil || ip.Zone() != "" {
		return ""
	}
	ip = ip.Unmap()
	// 100.64.0.0/10 is the shared address space of carrier-grade NAT (RFC 6598); netip does not count it as private.
	const cgnatBits = 10
	cgnat := netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, 0}), cgnatBits)
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || cgnat.Contains(ip) {
		return ""
	}
	return ip.String()
}
