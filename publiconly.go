package main

// Public-only mode, for a fogping run as a service for other people (a SaaS):
// anyone who may add a target can make this machine connect to it, so without a
// limit a target such as 169.254.169.254 (the cloud metadata service, which hands
// out the instance's credentials) or an address inside the host's own network would
// turn the service into a way to reach those. With --public-only (or
// FOGPING_PUBLIC_ONLY=1) fogping refuses to probe anything that is not a public
// internet address.
//
// The check is made on the address actually connected to, not on the name in the
// target: a name that resolves to a private address, a name that resolves to a
// different address a second later (DNS rebinding) and an HTTP redirect to a
// private address are all caught the same way.

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"syscall"
)

// publicOnly is set once at start-up, before any probe runs. It is atomic
// because tests toggle it while probe goroutines from other tests may read it.
var publicOnly atomic.Bool

// errNotPublic marks a target refused by public-only mode. A refused target is a probe
// error (it could not even be tried), not packet loss.
var errNotPublic = errors.New("this server only probes public internet addresses")

// notPublic lists what is not the public internet, beyond what netip can tell.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT (also Tailscale, some clouds' internal ranges)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, includes the broadcast address
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64: embeds an IPv4 address that is not checked
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("::/96"),           // deprecated IPv4-compatible IPv6
	netip.MustParsePrefix("::ffff:0:0:0/96"), // SIIT IPv4-translated addresses
	netip.MustParsePrefix("100::/64"),        // discard-only (RFC 6666)
	netip.MustParsePrefix("2001::/32"),       // Teredo: embeds an IPv4 address that is not checked
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4: embeds an IPv4 address that is not checked
	netip.MustParsePrefix("fec0::/10"),       // deprecated IPv6 site-local
}

// checkPublic returns nil when ip is a public internet address (or public-only mode is off).
func checkPublic(ip net.IP) error {
	if !publicOnly.Load() {
		return nil
	}
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return fmt.Errorf("%w: %q is not an address", errNotPublic, ip.String())
	}
	a = a.Unmap() // ::ffff:10.0.0.1 is 10.0.0.1
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() || !a.IsGlobalUnicast() {
		return fmt.Errorf("%w: %s", errNotPublic, a)
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return fmt.Errorf("%w: %s", errNotPublic, a)
		}
	}
	return nil
}

// guardConnect is a net.Dialer Control function: it runs after the name was resolved,
// with the exact address about to be connected to, for every connection (redirects too).
func guardConnect(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", errNotPublic, address)
	}
	return checkPublic(net.ParseIP(host))
}
