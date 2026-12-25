// Package clientnetwork says which addresses count as one client. Every limit per client
// address uses it: IP rate limits, the login lockout and the connection limits of sockets.
package clientnetwork

import "net/netip"

// IPv6Bits is the network that one IPv6 subscriber usually controls. A limit per full
// address would give the same subscriber a fresh allowance with every address in it.
const IPv6Bits = 64

// Of returns the address that stands for a client in a limit: an IPv4 address itself, or
// the /64 network of an IPv6 address. IPv4 inside IPv6 counts as IPv4 and a zone is
// dropped. The zero address stays zero.
func Of(ip netip.Addr) netip.Addr {
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		ip = netip.PrefixFrom(ip, IPv6Bits).Masked().Addr()
	}
	return ip
}
