package web

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/plugin"
)

// TestFailPages: a load error becomes the not-found page, the temporarily
// unavailable page (with the retry link and wording for rate limits), or a
// plain 500 that leaks nothing; the unavailable and internal cases are
// logged with the path quoted.
func TestFailPages(t *testing.T) {
	e := newEnv(t)
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	for _, tc := range []struct {
		err        error
		retry      string
		wantStatus int
		want       []string
		dontWant   []string
		logged     bool
	}{
		{fmt.Errorf("x: %w", plugin.ErrNotFound), "", http.StatusNotFound, []string{"Not found", "There is no such item."}, nil, false},
		{fmt.Errorf("x: %w", plugin.ErrRateLimited), "/retry-here", http.StatusServiceUnavailable,
			[]string{"Temporarily unavailable", "rate limiting", "/retry-here"}, nil, true},
		{fmt.Errorf("x: %w", plugin.ErrUnavailable), "", http.StatusServiceUnavailable,
			[]string{"Temporarily unavailable", "The source is unavailable right now"}, []string{"rate limiting"}, true},
		{errors.New("secret detail"), "", http.StatusInternalServerError, []string{"internal error"}, []string{"secret detail"}, true},
	} {
		buf.Reset()
		r := httptest.NewRequest(http.MethodGet, "/some/path", nil)
		r = r.WithContext(auth.WithUser(r.Context(), auth.OwnerID))
		w := httptest.NewRecorder()
		e.srv.fail(w, r, tc.err, tc.retry)
		body := w.Body.String()
		if w.Code != tc.wantStatus {
			t.Errorf("%v: status %d, want %d", tc.err, w.Code, tc.wantStatus)
		}
		for _, s := range tc.want {
			if !strings.Contains(body, s) {
				t.Errorf("%v: body lacks %q", tc.err, s)
			}
		}
		for _, s := range tc.dontWant {
			if strings.Contains(body, s) {
				t.Errorf("%v: body has %q", tc.err, s)
			}
		}
		if logged := strings.Contains(buf.String(), `"/some/path"`); logged != tc.logged {
			t.Errorf("%v: logged = %v (%q)", tc.err, logged, buf.String())
		}
	}
}
