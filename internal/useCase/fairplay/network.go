// Package fairplay looks at the client addresses the platform already keeps and records findings when they do not match or are
// shared in a way that deserves a human look (platform/specs/fair-play-address-signals.md). A finding is a prompt, never a
// verdict. Event staff never see an address, a network or a hash: the staff part of a finding carries counts, teams and a
// strength only; the addresses live in the evidence table that only the platform admin (platform.addresses.read) and the
// person themselves can read.
package fairplay

import "net/netip"

// Network is the address cut to its site: IPv4 /24, IPv6 /48 (it survives DHCP and carrier-grade NAT rotation inside one site).
// It returns false for text that is not an address. The form is the one PostgreSQL gives to network(set_masklen(...)), so the
// scan SQL and this function agree.
func Network(address string) (string, bool) {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return "", false
	}
	a = a.Unmap().WithZone("")
	bits := 48
	if a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return "", false
	}
	return p.String(), true
}
