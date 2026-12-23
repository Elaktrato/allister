package web

import (
	"net/http"
	"net/url"
	"testing"
)

// TestSessionCookieHostPrefixOverTLS: over https the session cookie is
// __Host-allister_session (Secure, Path=/, no Domain), so a sibling
// subdomain cannot plant or overwrite it, and a plain-named cookie is not
// accepted there (threat model T5); plain http keeps allister_session.
func TestSessionCookieHostPrefixOverTLS(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	r := formReq("POST", "https://allister.test/login", url.Values{"password": {testPassword}})
	rec := e.serve(r)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: %d", rec.Code)
	}
	var c *http.Cookie
	for _, k := range rec.Result().Cookies() {
		if k.Name == secureSessionCookieName && k.MaxAge > 0 {
			c = k
		}
	}
	if c == nil {
		t.Fatalf("no %s cookie: %v", secureSessionCookieName, rec.Header()["Set-Cookie"])
	}
	if !c.Secure || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie %+v breaks the __Host- rules", c)
	}
	page := func(name string) int {
		r := htmlReq("https://allister.test/settings")
		r.AddCookie(&http.Cookie{Name: name, Value: c.Value})
		return e.serve(r).Code
	}
	if code := page(secureSessionCookieName); code != http.StatusOK {
		t.Errorf("__Host- cookie over https: %d", code)
	}
	if code := page(sessionCookieName); code == http.StatusOK {
		t.Error("a plain-named cookie is accepted over https")
	}
	// plain http: the old name
	plain := e.login(t)
	if plain.Name != sessionCookieName {
		t.Errorf("http login cookie %q", plain.Name)
	}
}
