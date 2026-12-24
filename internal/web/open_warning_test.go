package web

import (
	"net/http"
	"strings"
	"testing"
)

// TestOpenModeWarning: in Open mode a page reached from a public address,
// or through a proxy, warns that anyone can use Allister (threat model T3);
// a page from loopback or the local network does not, and neither does a
// locked instance.
func TestOpenModeWarning(t *testing.T) {
	const mark = "data-open-warning"
	e := newEnv(t)
	page := func(addr string, hdr map[string]string) string {
		r := htmlReq("/settings")
		r.RemoteAddr = addr
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		rec := e.serve(r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", addr, rec.Code)
		}
		return rec.Body.String()
	}
	for _, c := range []struct {
		addr string
		hdr  map[string]string
		want bool
	}{
		{"93.184.216.34:5000", nil, true},
		{"[2606:4700::1111]:5000", nil, true},
		{"127.0.0.1:5000", nil, false},
		{"[::1]:5000", nil, false},
		{"192.168.1.20:5000", nil, false},
		{"10.0.0.5:5000", nil, false},
		{"172.18.0.2:5000", map[string]string{"X-Forwarded-For": "198.51.100.7"}, true},
		{"172.18.0.2:5000", map[string]string{"Forwarded": "for=198.51.100.7"}, true},
	} {
		if got := strings.Contains(page(c.addr, c.hdr), mark); got != c.want {
			t.Errorf("%s %v: warning %v, want %v", c.addr, c.hdr, got, c.want)
		}
	}
	e.lock(t)
	c := e.login(t)
	r := htmlReq("/settings")
	r.RemoteAddr = "93.184.216.34:5000"
	r.AddCookie(c)
	if strings.Contains(e.serve(r).Body.String(), mark) {
		t.Error("a locked instance shows the Open warning")
	}
}
