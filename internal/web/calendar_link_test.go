package web

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/allister/allister/internal/auth"
)

// The calendar page offers the feed link with a Copy button. Open mode has no
// token: the plain feed address is the link.
func TestCalendarPageLinkOpenMode(t *testing.T) {
	e := newEnv(t)
	b := e.get("/calendar").Body.String()
	mustContain(t, b, `value="http://example.com/calendar.ics"`, `data-copy="calendar-link"`)
	mustNotContain(t, b, "token=", "/settings/security#calendar")
}

// A locked instance shows the user's own private link, and the page that
// carries it is kept neither by the browser cache nor by htmx's history
// snapshots (they live in localStorage and survive a logout).
func TestCalendarPageLinkLocked(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	c := e.login(t)
	tok, err := e.acc.CalendarToken(context.Background(), auth.OwnerID)
	if err != nil || tok == "" {
		t.Fatalf("token %q, %v", tok, err)
	}
	rec := e.secDo("GET", "/calendar", nil, c)
	b := rec.Body.String()
	m := calendarLinkRE.FindStringSubmatch(b)
	if m == nil || m[1] != tok {
		t.Fatalf("link %v, want the user's token", m)
	}
	mustContain(t, b, `data-copy="calendar-link"`, `hx-history="false"`, `href="/settings/security#calendar"`)
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}

	// a new link on the Security page is the one shown from then on
	e.secDo("POST", "/settings/security/calendar", url.Values{}, c)
	m = calendarLinkRE.FindStringSubmatch(e.secDo("GET", "/calendar", nil, c).Body.String())
	if m == nil || m[1] == tok {
		t.Fatalf("link %v after New link, want a new token", m)
	}
	if got := e.get("/calendar.ics?token=" + m[1]); got.Code != http.StatusOK {
		t.Errorf("shown link: %d", got.Code)
	}
	mustContain(t, e.secDo("GET", "/settings/security", nil, c).Body.String(), `id="calendar"`)
}

// The month and week swaps replace the grid alone: they never carry the link.
func TestCalendarGridHasNoLink(t *testing.T) {
	e := newEnv(t)
	b := e.getWith("/calendar?view=week", map[string]string{"HX-Request": "true", "HX-Target": "calendar-grid"}).Body.String()
	mustContain(t, b, `id="calendar-grid"`)
	mustNotContain(t, b, "calendar.ics")
}

// Every user sees their own link, never another user's.
func TestCalendarPageLinkIsTheUsersOwn(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	e.addUser(t, 2)
	c2 := e.sessionOf(t, 2)
	tok1, err := e.acc.CalendarToken(context.Background(), auth.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	m := calendarLinkRE.FindStringSubmatch(e.secDo("GET", "/calendar", nil, c2).Body.String())
	if m == nil || m[1] == tok1 {
		t.Fatalf("user 2's page shows %v, user 1's token is %q", m, tok1)
	}
	if uid, ok := e.acc.CheckCalendarToken(context.Background(), m[1]); !ok || uid != 2 {
		t.Errorf("link belongs to user %d (%v), want 2", uid, ok)
	}
}
