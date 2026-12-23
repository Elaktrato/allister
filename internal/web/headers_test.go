package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSecurityHeadersOnEveryResponse: every answer, a page, a refused
// cross-origin POST and a 404 alike, forbids framing and MIME sniffing and
// sends a same-origin referrer policy (threat model T11).
func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	cases := []struct{ name, method, path string }{
		{"home", "GET", "/"},
		{"health", "GET", "/healthz"},
		{"settings", "GET", "/settings"},
		{"unknown", "GET", "/no-such-page"},
		{"refused post", "POST", titleLangURL},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, _, _ := newTestServer(t)
			req := httptest.NewRequest(c.method, "http://allister.test"+c.path, nil)
			req.Header.Set("Accept", "text/html")
			if c.method == "POST" {
				req.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			hd := rec.Header()
			if got := hd.Get("X-Frame-Options"); got != "DENY" {
				t.Errorf("X-Frame-Options = %q", got)
			}
			if got := hd.Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
				t.Errorf("Content-Security-Policy = %q", got)
			}
			if got := hd.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q", got)
			}
			if got := hd.Get("Referrer-Policy"); got != "same-origin" {
				t.Errorf("Referrer-Policy = %q", got)
			}
		})
	}
}

// TestHealthzBodyUnchangedByHeaders: the headers leave /healthz answering
// exactly "ok".
func TestHealthzBodyUnchangedByHeaders(t *testing.T) {
	h, _, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://allister.test/healthz", nil))
	if rec.Body.String() != "ok" {
		t.Fatalf("body %q", rec.Body.String())
	}
}
