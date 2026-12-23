package web

import (
	"net/http"
	"strings"
	"time"
)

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

// bodyTimeout bounds how long a request may take to send its body, and
// restoreBodyTimeout the same for a backup restore upload (up to 512 MiB).
// The server's ReadHeaderTimeout covers the headers only, so without these a
// client could hold a connection open by trickling a body (threat model
// T15). Variables so a test can shorten them.
var (
	bodyTimeout        = 5 * time.Minute
	restoreBodyTimeout = time.Hour
)

// bodyDeadline sets the read deadline of a request that carries a body. It
// limits reading only: a handler that has read its body may run past it
// (TestBodyDeadlineClearedAfterBody). Writers that cannot set one (test
// recorders) are left as they are.
func bodyDeadline(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			d := bodyTimeout
			if strings.HasPrefix(r.URL.Path, "/settings/backup/restore") {
				d = restoreBodyTimeout
			}
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(d))
		}
		h.ServeHTTP(w, r)
	})
}
