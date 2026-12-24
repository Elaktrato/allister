package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestStaticHasNoDirectoryListing: /static/ serves files, never a listing of
// a directory (found by the ZAP scan); files are still served.
func TestStaticHasNoDirectoryListing(t *testing.T) {
	h, _, _ := newTestServer(t)
	for path, want := range map[string]int{
		"/static/":       http.StatusNotFound,
		"/static/fonts/": http.StatusNotFound,
		"/static/fonts":  http.StatusNotFound,
		"/static/app.js": http.StatusOK,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("GET %s: %d, want %d", path, rec.Code, want)
		}
	}
}
