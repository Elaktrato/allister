package netguard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.216.34":        true,
		"2606:4700::1111":      true,
		"127.0.0.1":            false,
		"::1":                  false,
		"10.1.2.3":             false,
		"172.16.0.1":           false,
		"192.168.178.1":        false,
		"169.254.169.254":      false,
		"100.64.0.1":           false,
		"0.0.0.0":              false,
		"0.1.2.3":              false,
		"::":                   false,
		"fd00::1":              false,
		"fe80::1":              false,
		"224.0.0.1":            false,
		"255.255.255.255":      false,
		"240.0.0.1":            false,
		"192.0.0.8":            false,
		"198.18.0.1":           false,
		"::ffff:127.0.0.1":     false,
		"::ffff:93.184.216.34": true,
		// NAT64 and 6to4 carry an IPv4 address that may be private
		"64:ff9b::a00:1":    false,
		"64:ff9b:1::a00:1":  false,
		"2002:c0a8:101::1":  false,
		"2002:5db8:d822::1": false,
		"2001:db8::1":       false,
	} {
		ip, err := netip.ParseAddr(addr)
		if err != nil {
			t.Fatal(err)
		}
		if got := Public(ip); got != want {
			t.Errorf("Public(%s) = %v, want %v", addr, got, want)
		}
	}
}

// TestClientRefusesLoopback: a public-only client cannot reach a server on
// loopback, and says so with ErrNotPublic.
func TestClientRefusesLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the request reached the loopback server")
	}))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	resp, err := PublicOnly(nil).Do(req)
	if err == nil {
		resp.Body.Close()
	}
	if !errors.Is(err, ErrNotPublic) {
		t.Fatalf("err = %v, want ErrNotPublic", err)
	}
}

// TestPublicOnlyKeepsClientSettings: the copy keeps the timeout and
// redirect policy and never changes the client it was made from.
func TestPublicOnlyKeepsClientSettings(t *testing.T) {
	base := &http.Client{Timeout: 7, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c := PublicOnly(base)
	if c == base || c.Timeout != 7 || c.CheckRedirect == nil {
		t.Fatalf("copy lost settings: %+v", c)
	}
	if base.Transport != nil {
		t.Fatal("the base client was changed")
	}
	if tr, ok := c.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatalf("transport %T must be an *http.Transport without a proxy", c.Transport)
	}
}
