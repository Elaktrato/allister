package auth

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ParseTrustedProxies parses a comma separated list of IPs and CIDRs. A bare
// IP becomes a /32 or /128. Empty entries are skipped.
func ParseTrustedProxies(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			p, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q: %w", part, err)
			}
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			if p.Bits() == 0 {
				return nil, fmt.Errorf("trusted proxy %q: trusting every address is not allowed", part)
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: %w", part, err)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// parseHop parses one address that may carry a port ("1.2.3.4:80",
// "[::1]:80", "[::1]") or an IPv6 zone. The result is unmapped and zone free.
func parseHop(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	if ap, err := netip.ParseAddrPort(raw); err == nil {
		return ap.Addr().WithZone("").Unmap(), true
	}
	raw = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
	a, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}, false
	}
	return a.WithZone("").Unmap(), true
}

func connAddr(r *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return parseHop(host)
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientAddr returns the address used for throttling and logs. It starts at the
// connection address; while that address is a trusted proxy it walks the
// X-Forwarded-For entries (all header lines) from right to left and returns the
// first address that is not trusted. Entries further left are client controlled
// and are only used when every hop is trusted (then the leftmost). An
// unparsable entry stops the walk at the last address checked.
func ClientAddr(r *http.Request, trusted []netip.Prefix) string {
	conn, ok := connAddr(r)
	if !ok {
		return r.RemoteAddr
	}
	cur := conn
	if !isTrusted(cur, trusted) {
		return cur.String()
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	if len(hops) == 1 && strings.TrimSpace(hops[0]) == "" {
		return cur.String()
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseHop(hops[i])
		if !ok {
			return cur.String()
		}
		cur = a
		if !isTrusted(cur, trusted) {
			break
		}
	}
	return cur.String()
}

// ForwardedUntrusted reports whether the request carries proxy headers although
// its connection is not a trusted proxy (a likely TRUSTED_PROXIES
// misconfiguration).
func ForwardedUntrusted(r *http.Request, trusted []netip.Prefix) bool {
	if r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("X-Forwarded-Proto") == "" &&
		r.Header.Get("Forwarded") == "" {
		return false
	}
	conn, ok := connAddr(r)
	return !ok || !isTrusted(conn, trusted)
}
