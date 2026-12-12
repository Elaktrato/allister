package web

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// storedCover is a stored cover file name (sha256 hex plus extension)
// made from c.
func storedCover(c byte) string { return strings.Repeat(string(c), 64) + ".jpg" }

// coverHeaders asserts the headers of a cover served through a profile
// link: the link's headers, nosniff and the image type, no cookie.
func coverHeaders(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	h := rec.Header()
	if h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(h.Get("X-Robots-Tag"), "noindex") ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Type") != "image/jpeg" {
		t.Errorf("%s: headers %v", what, h)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Errorf("%s sets a cookie", what)
	}
}

func TestProfileCoversOnlyForVisibleRows(t *testing.T) {
	ctx := context.Background()
	e, _, c2 := profileEnv(t, flaggedTV)
	a, b, c, s, p, ban, k, gone, missing := storedCover('a'), storedCover('b'), storedCover('c'), storedCover('5'),
		storedCover('9'), storedCover('d'), storedCover('e'), storedCover('f'), storedCover('0')
	setCover := func(lib *library.Library, id int64, name string) {
		t.Helper()
		if err := lib.SetCoverPath(ctx, id, name); err != nil {
			t.Fatal(err)
		}
	}
	ida := e.addFixture(t, "tv", "show", ratedShow("ca", "Cover A", "no"), library.Entry{Status: library.Active})
	setCover(e.lib, ida, a)
	setCover(e.lib, e.addFixture(t, "tv", "show", ratedShow("cb", "Cover B", "yes"), library.Entry{Status: library.Active}), b)
	setCover(e.libStore.For(2), e.addFixtureFor(t, 2, "tv", "show", tvShow("cc", "Cover C"), library.Entry{Status: library.Active}), c)
	setCover(e.lib, e.addFixture(t, "book", "book", bookItem("ck", "Cover K"), library.Entry{Status: library.Active}), k)
	// a shown row whose file is not on disk
	setCover(e.lib, e.addFixture(t, "tv", "show", ratedShow("cg", "Cover Gone", "no"), library.Entry{Status: library.Paused}), gone)
	remote := "https://img.example/remote.jpg"
	setCover(e.lib, e.addFixture(t, "tv", "show", ratedShow("cr", "Cover Remote", "no"), library.Entry{Status: library.Active}), remote)
	if _, err := e.lib.CreateSeries(ctx, ida, "Saga"); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SaveCredits(ctx, ida, []plugin.Credit{{Role: "cast", Person: plugin.PersonRef{ID: "px", Name: "Actor"}}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE series SET cover_path = '` + s + `' WHERE user_id = 1`,
		`UPDATE people SET image_path = '` + p + `'`,
		`UPDATE items SET banner_path = '` + ban + `' WHERE id = ` + strconv.FormatInt(ida, 10),
	} {
		if _, err := e.d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(e.covers, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{a, b, c, s, p, ban, k} {
		if err := os.WriteFile(filepath.Join(e.covers, n), []byte("img-"+n[:1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tok := e.profileLink(t, auth.OwnerID)
	base := "/p/" + tok + "/covers/"
	unknown := e.as(nil, "GET", "/p/x", nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("/p/x: %d", unknown.Code)
	}
	shown := func(what, name string) {
		t.Helper()
		rec := e.as(nil, "GET", base+name, nil)
		if rec.Code != http.StatusOK || rec.Body.String() != "img-"+name[:1] {
			t.Fatalf("%s: %d %q", what, rec.Code, rec.Body.String())
		}
		coverHeaders(t, what, rec)
		if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; sandbox" {
			t.Errorf("%s: Content-Security-Policy %q", what, got)
		}
	}
	refused := func(what, target string) {
		t.Helper()
		sameAnswer(t, what, e.as(nil, "GET", target, nil), unknown)
	}
	shown("a visible row's cover", a)
	shown("an adult row's cover while the owner does not hide", b)
	shown("another plugin's cover", k)
	// a logged-in viewer gets the same answer for a row the link shows them
	rec := e.as(c2, "GET", base+a, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("with user 2's cookie: %d", rec.Code)
	}
	coverHeaders(t, "with a cookie", rec)
	// HEAD and a Range request: the whole answer with the same headers
	head := httptest.NewRequest(http.MethodHead, base+a, nil)
	if rec := e.serve(head); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("HEAD: %d %q", rec.Code, rec.Body.String())
	} else {
		coverHeaders(t, "HEAD", rec)
	}
	for _, rg := range []string{"bytes=0-1", "bytes=999-1000"} {
		r := httptest.NewRequest(http.MethodGet, base+a, nil)
		r.Header.Set("Range", rg)
		r.Header.Set("If-None-Match", "*")
		rec := e.serve(r)
		if rec.Code != http.StatusOK || rec.Body.String() != "img-a" {
			t.Errorf("Range %s: %d %q", rg, rec.Code, rec.Body.String())
		}
		coverHeaders(t, "Range "+rg, rec)
	}

	for what, name := range map[string]string{
		"another user's cover": c, "a series cover": s, "a person image": p, "a banner": ban,
		"a shown row without its file": gone, "an unknown file": missing,
		"a name that is not a stored name": "a.jpg", "upper-case hex": strings.ToUpper(a[:64]) + ".jpg",
		"another extension": a[:64] + ".svg", "a remote url": pathSeg(remote),
		"an encoded dot-dot slash": "..%2f" + a, "encoded dot-dot": "%2e%2e", "an encoded slash": a + "%2f",
	} {
		refused(what, base+name)
	}
	// the owner hides adult items: b goes
	if err := e.set.SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	refused("an adult row's cover while the owner hides", base+b)
	shown("a visible row's cover while the owner hides adult items", a)
	// a logged-in viewer's hiding hides more on the link they see (as on
	// their pages), never for anyone else: user 2 hides, b is gone for user
	// 2 only, a stays
	if err := e.set.SetHideAdult(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	if err := e.setStore.For(2).SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	sameAnswer(t, "an adult row's cover while the logged-in viewer hides", e.as(c2, "GET", base+b, nil), e.as(c2, "GET", base+missing, nil))
	if rec := e.as(c2, "GET", base+b, nil); rec.Code != http.StatusNotFound {
		t.Errorf("user 2 hides, the adult cover: %d", rec.Code)
	}
	if rec := e.as(c2, "GET", base+a, nil); rec.Code != http.StatusOK {
		t.Errorf("user 2 hides, a visible cover: %d", rec.Code)
	}
	shown("an adult row's cover for anyone else while user 2 hides", b)
	// a plugin the owner switched off
	if err := e.reg.For(auth.OwnerID).SetEnabled(ctx, "book", false); err != nil {
		t.Fatal(err)
	}
	refused("a switched-off plugin's cover", base+k)

	// the pages point at the link's covers, never at /covers/; a remote
	// cover stays as it is
	for _, page := range []string{"/p/" + tok, "/p/" + tok + "/tv"} {
		body := mainOf(t, e.as(nil, "GET", page, nil).Body.String())
		mustContain(t, body, `src="`+base+a+`"`, `src="`+remote+`"`)
		mustNotContain(t, body, `src="/covers/`)
	}
	// /u/ viewers are logged in: their pages use /covers/, which serves any
	// logged-in user
	e.profileAccounts(t, auth.OwnerID, true)
	for _, page := range []string{"/u/Owner", "/u/Owner/tv"} {
		body := mainOf(t, e.as(c2, "GET", page, nil).Body.String())
		mustContain(t, body, `src="/covers/`+a+`"`)
		mustNotContain(t, body, "/p/")
	}
	if rec := e.as(c2, "GET", "/covers/"+a, nil); rec.Code != http.StatusOK {
		t.Errorf("/covers/ as user 2: %d", rec.Code)
	}
	// the anonymous /covers/ stays refused in Accounts mode
	if rec := e.as(nil, "GET", "/covers/"+a, nil); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "img-a") {
		t.Errorf("anonymous /covers/: %d", rec.Code)
	}

	// the link switched off, and an old link after New link
	if err := e.acc.DisableProfileLink(ctx, auth.OwnerID); err != nil {
		t.Fatal(err)
	}
	refused("a cover after the link is off", base+a)
	cur := e.profileLink(t, auth.OwnerID)
	refused("a cover through an old link", base+a)
	if rec := e.as(nil, "GET", "/p/"+cur+"/covers/"+a, nil); rec.Code != http.StatusOK {
		t.Errorf("the new link's cover: %d", rec.Code)
	}
}

// pathSeg is s path-escaped as one URL segment.
func pathSeg(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "/", "%2F"), ":", "%3A")
}

// TestProfileCoversWithoutCoversDir: without a covers directory every link
// cover is the link's 404.
func TestProfileCoversWithoutCoversDir(t *testing.T) {
	e, _, _ := profileEnv(t)
	id := e.addFixture(t, "tv", "show", tvShow("ca", "Cover A"), library.Entry{Status: library.Active})
	if err := e.lib.SetCoverPath(context.Background(), id, storedCover('a')); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.covers, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.covers, storedCover('a')), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.srv.deps.CoversDir = ""
	tok := e.profileLink(t, auth.OwnerID)
	sameAnswer(t, "no covers dir", e.as(nil, "GET", "/p/"+tok+"/covers/"+storedCover('a'), nil), e.as(nil, "GET", "/p/x", nil))
}

// TestProfileCoverErrorsDoNotLogTheToken: a failing check is a 500 with the
// link's headers and nothing of the path in the log.
func TestProfileCoverErrorsDoNotLogTheToken(t *testing.T) {
	e, _, _ := profileEnv(t)
	tok := e.profileLink(t, auth.OwnerID)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	closed, err := db.Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	e.srv.deps.Library = library.New(closed, e.reg)
	rec := e.as(nil, "GET", "/p/"+tok+"/covers/"+storedCover('a'), nil)
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%d %v", rec.Code, rec.Header())
	}
	if strings.Contains(logs.String(), tok) || strings.Contains(logs.String(), storedCover('a')) {
		t.Errorf("logged: %s", logs.String())
	}
}

// TestLinkPathsNeverAskForLogin: every path under /p/ that is not one of the
// link's three routes, in any case and however mangled, gets the link's
// 404 with its headers, in every mode: never a login redirect carrying the
// token, never a redirect at all.
func TestLinkPathsNeverAskForLogin(t *testing.T) {
	e, c1, _ := profileEnv(t)
	tok := e.profileLink(t, auth.OwnerID)
	unknown := e.as(nil, "GET", "/p/x", nil)
	paths := []string{
		"/p", "/p/", "/P", "/P/", "/P/" + tok, "/P/" + tok + "/tv", "/p/" + tok + "/", "/p/" + tok + "/tv/",
		"/p/" + tok + "/tv/x", "/p/" + tok + "/covers/", "/p/" + tok + "/covers", "/p/" + tok + "/covers/" + storedCover('a') + "/",
		"/p/" + tok + "/covers/a/b", "/p/" + tok + "/covers/../tv", "/p/" + tok + "/./tv", "/p//" + tok, "//p/" + tok,
		"/p/" + tok + "/tv/../tv", "/p/" + tok + "%2Ftv", "/%70/" + tok + "/", "/p/" + tok + "/x/edit",
		"/p/" + tok + "/../../x", "/p/" + tok + "/%2e%2e/%2e%2e/x", "/P/" + tok + "/../../x",
	}
	for _, p := range paths {
		for who, c := range map[string]*http.Cookie{"anonymous": nil, "owner": c1} {
			rec := e.as(c, "GET", p, nil)
			if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" {
				t.Errorf("%s %s: %d %q", who, p, rec.Code, rec.Header().Get("Location"))
				continue
			}
			sameAnswer(t, who+" "+p, rec, unknown)
		}
	}
	// a write is the same 404, never a login answer
	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		for _, p := range []string{"/p/" + tok, "/p/" + tok + "/tv", "/p/" + tok + "/covers/" + storedCover('a'), "/p/" + tok + "/"} {
			rec := e.as(nil, method, p, nil)
			if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" || rec.Header().Get("Cache-Control") != "no-store" ||
				rec.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("%s %s: %d %v", method, p, rec.Code, rec.Header())
			}
		}
	}
	// open mode: the same 404
	fe := newFixtureEnv(t)
	tok = fe.profileLink(t, auth.OwnerID)
	sameAnswer(t, "open mode", fe.serve(htmlReq("/p/"+tok+"/")), fe.serve(htmlReq("/p/x")))
}
