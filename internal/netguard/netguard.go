// Package netguard keeps outbound connections that a user can aim (a cover
// URL, a notification or backup target) off loopback, the local network and
// other special-purpose addresses. The check runs in the dialer, after name
// resolution and for every redirect, so a name that resolves (or rebinds)
// to a private address is refused too.
package netguard

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrNotPublic is the error of a connection to an address that is not a
// public unicast address.
var ErrNotPublic = errors.New("address is not public")

// special are the ranges netip does not count as private or non-unicast but
// that are no public internet host either, or that carry an IPv4 address
// which may be a private one.
var special = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT (RFC 6598)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and the broadcast address
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64, well-known prefix
	netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64, local use
	netip.MustParsePrefix("2001::/32"),       // Teredo
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4
}

// Public reports whether ip is a public unicast address. An IPv4-mapped IPv6
// address is judged as the IPv4 address it carries.
func Public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range special {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Control is a net.Dialer Control hook that refuses every address Public
// does not accept, with ErrNotPublic.
func Control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrNotPublic, address)
	}
	if !Public(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrNotPublic, ap.Addr())
	}
	return nil
}

// Dialer returns a dialer with the given connect timeout and keep-alive that
// connects to public addresses only.
func Dialer(timeout, keepAlive time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, KeepAlive: keepAlive, Control: Control}
}

// PublicOnly returns a copy of hc (http.DefaultClient's settings when nil)
// whose connections reach public addresses only. The copy keeps hc's
// timeout, redirect policy and, when hc uses an *http.Transport, its
// transport settings; any other transport is replaced by a clone of the
// default one. No proxy is used: a proxy would hide the target address from
// the check. hc itself is not changed.
func PublicOnly(hc *http.Client) *http.Client {
	var c http.Client
	if hc != nil {
		c = *hc
	}
	tr, ok := c.Transport.(*http.Transport)
	if ok {
		tr = tr.Clone()
	} else {
		tr = http.DefaultTransport.(*http.Transport).Clone()
	}
	tr.Proxy = nil
	tr.DialContext = Dialer(10*time.Second, 30*time.Second).DialContext
	c.Transport = tr
	return &c
}
