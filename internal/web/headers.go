package web

import "net/http"

// securityHeaders sets the browser protections every answer carries, before
// the handler runs: no framing (clickjacking, threat model T11), no MIME
// sniffing, and no full URL in the Referer to other sites. A handler may
// replace a header with a stricter value of its own (the profile, invite and
// share pages set their own Content-Security-Policy and Referrer-Policy).
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Content-Security-Policy", "frame-ancestors 'none'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		h.ServeHTTP(w, r)
	})
}
